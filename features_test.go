package main_test

// BDD 测试层：用 godog 把 features/*.feature 里的场景跑起来。
//
// 两条原则：
//
//  1. 不 fork 进程 —— 直接调 internal/cli.Run，命令行逻辑是真的。
//  2. 不打真网络 —— 平台 API 和网关都是本地假服务：
//     - 假 API 是 httptest，响应由场景指定。
//     - 假网关是真 TLS 服务，跑真的握手 —— 这样 SNI（<box>.tnthub.app）
//       和隧道字节流都是端到端验证过的，不是 mock 出来的。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockwriter"
	"gitea.com/tnthub/tnt/internal/cli"
	"gitea.com/tnthub/tnt/internal/gateway"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/project"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
	"gitea.com/tnthub/tnt/internal/testdb"
)

// ---------------------------------------------------------------- 假平台 API

// fakeAPI stands in for the platform API. It returns whatever status and
// body the scenario asked for, and records the request it got.
type fakeAPI struct {
	mu       sync.Mutex
	status   int
	body     string
	lastAuth string
	lastPath string
	// lastRawPath is the path as it came in, prefix and all.
	lastRawPath string
	// signClient issues the client certificate the tunnel scenarios ask
	// for. The tunnel needs one: the token is traded for it here, and the
	// gateway checks it during the handshake.
	signClient func() (certPEM, keyPEM, caPEM []byte, err error)
	// gateway is the address a publish answer carries. The client dials
	// it unless --gateway says otherwise.
	gateway string
}

func (f *fakeAPI) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	f.body = body
}

func (f *fakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = http.StatusOK
	f.body = "{}"
	f.lastAuth = ""
	f.lastPath = ""
	f.lastRawPath = ""
}

// lastRequestPath returns the path of the most recent request, without the
// API prefix.
func (f *fakeAPI) lastRequestPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastPath
}

// lastRequestRawPath returns the path of the most recent request as it came
// in: with the API prefix, if the client sent one.
func (f *fakeAPI) lastRequestRawPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastRawPath
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The platform API lives under a version prefix. The real server
	// accepts it or not; this stand-in strips it, so a scenario sees the
	// same routes either way.
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")

	f.mu.Lock()
	status, body, sign := f.status, f.body, f.signClient
	f.lastAuth = r.Header.Get("Authorization")
	f.lastPath = path
	f.lastRawPath = r.URL.Path
	f.mu.Unlock()

	// A project is made by handing over a public key. The fake answers
	// with a project of its own, unless the scenario asked for something
	// else.
	if path == "/projects" && r.Method == http.MethodPost {
		f.mu.Lock()
		canned := f.body
		f.mu.Unlock()
		if canned == "{}" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"prj_fake0000000000","name":"fake","system":true}`)
			return
		}
	}

	// The box list is what a client resolves a name against, so the
	// stand-in has a box in it: the scenarios that care about the list
	// say what the list is themselves.
	if path == "/boxes" && r.Method == http.MethodGet {
		f.mu.Lock()
		canned := f.body
		f.mu.Unlock()
		if canned == "{}" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `[{"id":"box_mybox","name":"mybox","state":"running"}]`)
			return
		}
	}

	// The block list is what a client resolves the default --from rootfs
	// against. Scenarios that set a canned answer for another call (like
	// creating a box) still need the fake to answer this lookup sensibly.
	if path == "/blocks" && r.Method == http.MethodGet && status < 400 {
		f.mu.Lock()
		canned := f.body
		f.mu.Unlock()
		trimmed := strings.TrimSpace(canned)
		if canned == "{}" || (!strings.HasPrefix(trimmed, "[") && !strings.Contains(canned, `"blocks"`)) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `[{"id":"blk_fake_rootfs","name":"rootfs","size":"10G","fs":"ext4","state":"detached","access":"public"}]`)
			return
		}
	}

	// A publish is the way into a port of a box, so it lives under the
	// box: /boxes/<id>/publishes. The platform answers with a name and
	// the gateway the machine published to.
	if strings.HasSuffix(path, "/publishes") && r.Method == http.MethodPost {
		f.mu.Lock()
		gateway := f.gateway
		f.mu.Unlock()
		// A scenario may say the publish fails — that is how the
		// client's error path is exercised.
		if status >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			return
		}
		box := "web"
		if i := strings.Index(path, "/boxes/"); i >= 0 {
			if name := strings.TrimSuffix(path[i+len("/boxes/"):], "/publishes"); name != "" {
				box = name
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":"pub-test","host":"pub-test.tnthub.app","box":%q,"port":22,"gateway":%q,"state":"ready"}`, box, gateway)
		return
	}
	if strings.Contains(path, "/publishes/") && r.Method == http.MethodDelete {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"deleted":true}`)
		return
	}

	// The certificate exchange is part of the tunnel contract: a client
	// trades its token for a certificate before it goes near a gateway.
	if strings.HasSuffix(path, "/certificates") && sign != nil {
		certPEM, keyPEM, caPEM, err := sign()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"certificate":%q,"private_key":%q,"ca":%q,"expires_at":%q}`,
			certPEM, keyPEM, caPEM, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

// ---------------------------------------------------------------- 假网关

// fakeGateway is a TLS server that stands in for the real gateway.
//
// It is also the authority in the test: the same self-signed certificate
// that serves TLS signs the client certificates the fake API hands out, so
// the mutual check has something real to check.
//
// It records the SNI it was presented, the account the client certificate
// named and the request frame that followed, then echoes everything it
// receives. The echo is what lets the tunnel scenarios prove that bytes
// actually make the round trip.
type fakeGateway struct {
	cert  tls.Certificate
	leaf  *x509.Certificate
	key   *ecdsa.PrivateKey
	caPEM []byte
	pool  *x509.CertPool
	addr  string

	mu        sync.Mutex
	sni       string
	request   string
	clientCN  string
	handshake error
}

func (g *fakeGateway) lastSNI() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sni
}

func (g *fakeGateway) lastRequest() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.request
}

// lastClientCN returns the common name of the certificate the client
// presented.
func (g *fakeGateway) lastClientCN() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.clientCN
}

// issueClient signs a client certificate with the gateway's authority.
//
// This is the fake platform's half of the exchange: the token is not what
// travels to the gateway, this is.
func (g *fakeGateway) issueClient(account string) (certPEM, keyPEM, caPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: account},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, g.leaf, &key.PublicKey, g.key)
	if err != nil {
		return nil, nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		g.caPEM,
		nil
}

// startFakeGateway starts the TLS listener and returns the gateway plus a
// TLS config that trusts it.
func startFakeGateway(t *testing.T) (*fakeGateway, *tls.Config) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "fake gateway"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		// No ExtKeyUsage: the same certificate serves TLS and signs the
		// client certificates, and an EKU on the authority would constrain
		// what its leaves may be used for.
		DNSNames:              []string{"*.tnthub.app", "tnthub.app"},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	g := &fakeGateway{
		cert:  cert,
		leaf:  leaf,
		key:   key,
		caPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pool:  pool,
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	g.addr = ln.Addr().String()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go g.handle(conn)
		}
	}()

	return g, &tls.Config{RootCAs: pool}
}

func (g *fakeGateway) handle(raw net.Conn) {
	defer raw.Close()

	conn := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{g.cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    g.pool,
	})
	if err := conn.Handshake(); err != nil {
		g.mu.Lock()
		g.handshake = err
		g.mu.Unlock()
		return
	}

	state := conn.ConnectionState()

	g.mu.Lock()
	g.sni = state.ServerName
	if len(state.PeerCertificates) > 0 {
		g.clientCN = state.PeerCertificates[0].Subject.CommonName
	}
	g.mu.Unlock()

	br := bufio.NewReader(conn)

	// The gateway answers first: the client says nothing of its own, so
	// the reply is what says the tunnel is up.
	if _, err := conn.Write([]byte("TNT/1 200 ok\n")); err != nil {
		return
	}

	// Then the application's own bytes come — whatever the remote port
	// speaks. The first of them is recorded, so a scenario can look at
	// what the gateway was given.
	buf := make([]byte, 32*1024)
	first := true
	for {
		n, err := br.Read(buf)
		if n > 0 {
			if first {
				first = false
				g.mu.Lock()
				g.request = string(buf[:n])
				g.mu.Unlock()
			}
			if _, werr := conn.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// ---------------------------------------------------------------- 场景状态

// The projects a scenario acts as.
//
// The main one is the account the scenario itself is; the other one is
// the second identity a scenario reaches for when it says "another
// project".
const (
	mainProject  = "main"
	otherProject = "other"
)

// The words a feature file uses to say "the thing the scenario wrote
// down".
const (
	notedKey = "记下的私钥"
	notedID  = "记下的 id"
)

// stateKey is the key the scenario state lives under.
type stateKey struct{}

// featureKey is the feature file a scenario came from.
type featureKey struct{}

// platformDB opens the platform's database.
//
// The scenarios are the system project: they put a machine into a fleet,
// take one out, open a fleet to everybody and appoint an system project.
// The database is where those things live now, and an system project edits
// it with SQL — the same way they would with any database.
//
// The platform reads the database fresh before every operation, so a
// change takes effect without anything being restarted.
func platformDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open the database: %v", err)
	}
	db.SetMaxOpenConns(1)
	// The scenarios edit the platform's tables by hand, the way an
	// operator would. The old SQLite test connection had foreign keys off;
	// TiDB enforces them unless the session turns the check off, so do
	// that here to keep those direct edits working.
	if _, err := db.Exec(`SET FOREIGN_KEY_CHECKS=0`); err != nil {
		db.Close()
		return nil, fmt.Errorf("open the database: %v", err)
	}
	return db, nil
}

// createProject makes a project the way a person makes one.
//
// The command line does the work: it makes the key, registers the public
// half with the platform and keeps the private half here. The output is
// thrown away — this is setup, not the thing being asserted on.
func createProject(ctx context.Context, st *scenarioState, t *testing.T, name string, gw *fakeGateway, gwTLS *tls.Config) error {
	st.mu.Lock()
	st.discard = true
	endpoint := st.endpoint
	st.mu.Unlock()
	runCLI(ctx, st, "tnt project create "+name, endpoint, gw, gwTLS)
	st.mu.Lock()
	st.discard = false
	st.mu.Unlock()
	return nil
}

// ensureLocalProject makes the local project, if this machine does not
// have it yet.
//
// The project has to exist on both sides: the local half holds the key,
// the platform holds the public half, and the two are the same project.
func ensureLocalProject(ctx context.Context, st *scenarioState, t *testing.T, name string, gw *fakeGateway, gwTLS *tls.Config) error {
	if _, err := scenarioStore(st).Entry(name); err == nil {
		return nil
	}
	return createProject(ctx, st, t, name, gw, gwTLS)
}

// currentProjectName is the local name of the current project.
func currentProjectName(st *scenarioState) string {
	name, err := scenarioStore(st).CurrentName()
	if err != nil {
		return ""
	}
	return name
}

// blockFeature says whether the scenario is from block.feature.
func (st *scenarioState) blockFeature() bool {
	return strings.HasSuffix(st.feature, "block.feature")
}

// projectSystem reports whether a project is marked as a system project.
func projectSystem(st *scenarioState, name string) bool {
	db, err := platformDB(st.statePath)
	if err != nil {
		return false
	}
	defer db.Close()
	var system int
	if err := db.QueryRow("SELECT `system` FROM projects WHERE name = ? ORDER BY created_at LIMIT 1", name).Scan(&system); err != nil {
		return false
	}
	return system != 0
}

// setProjectSystem changes a project's system flag.
func setProjectSystem(st *scenarioState, name string, system bool) error {
	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()
	value := 0
	if system {
		value = 1
	}
	_, err = db.Exec("UPDATE projects SET `system` = ? WHERE name = ?", value, name)
	return err
}

// seedRootfsBlock gives a project a public rootfs block with a published
// bootable head, so boxes created without --block have a root to fork.
func seedRootfsBlock(st *scenarioState, projectID string) error {
	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM blocks WHERE public = 1 AND name = 'rootfs'`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	id := "blk_000000000001"
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO blocks
		(id, name, project_id, size_bytes, fs, public, parent_id, box_id, state,
		 head_manifest_key, writer_id, ticket, lease_expires_at, created_at)
		VALUES (?, 'rootfs', ?, 10737418240, 'ext4', 1, NULL, NULL, 'detached', 'seed:rootfs', '', '', NULL, ?)`,
		id, projectID, now); err != nil {
		return fmt.Errorf("seed rootfs block: %v", err)
	}
	return nil
}

// ensureHelperSystem makes the helper system project block scenarios use
// to publish public blocks and run machines.
func ensureHelperSystem(ctx context.Context, st *scenarioState, t *testing.T, gw *fakeGateway, gwTLS *tls.Config) error {
	if err := ensureLocalProject(ctx, st, t, "system", gw, gwTLS); err != nil {
		return err
	}
	if err := scenarioStore(st).Use(mainProject); err != nil {
		return err
	}
	return makeSystem(st, "system")
}

// scenarioStore is the local project store of a scenario.
//
// It lives in the scenario's own directory, so a scenario never touches
// the real machine's projects.
func scenarioStore(st *scenarioState) *project.Store {
	return &project.Store{
		ConfigPath: filepath.Join(st.credDir, "config.json"),
		KeyDir:     filepath.Join(st.credDir, "keys"),
	}
}

// boxID is the id of the box with that name.
//
// An empty answer means there is no box of that name.
func boxID(db *sql.DB, name string) (string, error) {
	var id string
	err := db.QueryRow(`SELECT id FROM boxes WHERE name = ?`, name).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look at the boxes: %v", err)
	}
	return id, nil
}

// boxIDOf is the id of the box with that name.
//
// The machine knows a box by its id and not by its name, so a scenario
// that wants to ask the machine about a box has to look the id up
// first.
func boxIDOf(st *scenarioState, name string) (string, error) {
	db, err := platformDB(st.statePath)
	if err != nil {
		return "", err
	}
	defer db.Close()

	id, err := boxID(db, name)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("there is no box named %s", name)
	}
	return id, nil
}

// machineSandbox is the machine's own half of a box.
//
// The scenario holds on to the stand-in the node runs its boxes in, so
// that it can ask the machine what it knows.
func machineSandbox(st *scenarioState) (sandbox.Sandbox, error) {
	st.mu.Lock()
	defer st.mu.Unlock()

	if st.sandbox == nil {
		return nil, fmt.Errorf("there is no machine running")
	}
	return st.sandbox, nil
}

// forward is a forward the machine said it has.
type forward struct {
	// address is where the machine is listening.
	address string
	// network is the network the forward is on.
	network string
}

// forwardsOf is what the machine said about its forwards.
//
// The machine's own log is where a person would look for it too.
func forwardsOf(st *scenarioState) []forward {
	log := st.errOut()

	forwards := []forward{}
	for _, line := range strings.Split(log, "\n") {
		const marker = "has a forward on "
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		rest := line[i+len(marker):]

		address := rest
		if end := strings.IndexAny(rest, " \n"); end >= 0 {
			address = rest[:end]
			rest = rest[end:]
		} else {
			rest = ""
		}

		name := ""
		const on = "(network "
		if j := strings.Index(rest, on); j >= 0 {
			rest = rest[j+len(on):]
			if end := strings.Index(rest, ")"); end >= 0 {
				name = rest[:end]
			}
		}
		forwards = append(forwards, forward{address: address, network: name})
	}
	return forwards
}

// substituteNoted replaces the placeholders a scenario wrote down with
// the ids it noted.
//
// A scenario that wants to name a thing by its id cannot know the id
// beforehand, so it writes "记下的沙箱 id" and the step fills it in.
func substituteNoted(st *scenarioState, cmd string) string {
	st.mu.Lock()
	defer st.mu.Unlock()

	return strings.NewReplacer(
		"记下的沙箱 id", st.notedBoxID,
		"记下的机群 id", st.notedFleetID,
		"记下的 project id", st.notedProjectID,
		"记下的块 id", st.notedBlockID,
	).Replace(cmd)
}

// fleetID is the id of the fleet with that name.
//
// An empty answer means there is no fleet of that name.
func fleetID(db *sql.DB, name string) (string, error) {
	var id string
	err := db.QueryRow(`SELECT id FROM fleets WHERE name = ?`, name).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look at the fleets: %v", err)
	}
	return id, nil
}

// projectID is the id of the project with that name.
//
// An empty answer means there is no project of that name.
func projectID(db *sql.DB, name string) (string, error) {
	var id string
	err := db.QueryRow(`SELECT id FROM projects WHERE name = ?`, name).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("look at the projects: %v", err)
	}
	return id, nil
}

// ensureFleet gives an account a fleet to put boxes in and returns its
// name.
//
// A box needs a fleet to live in — the platform refuses to create one
// without — so a scenario that wants a box needs a fleet first.
//
// Creating a fleet is an system project's job, so the account acting here
// is appointed one: that is the setup a scenario needs, and the
// scenarios about the system project's rights say so themselves.
//
// When the account already has exactly one fleet, that one is used: the
// scenario may have set it up with a name it cares about, and the box
// belongs there. Otherwise a fleet of its own is created, the way a user
// would.
//
// The name is unique per call, because fleet names are unique across the
// platform and two accounts must not collide on one.
func ensureFleet(ctx context.Context, st *scenarioState, apiURL string, gw *fakeGateway, gwTLS *tls.Config, project, prefix string) (string, error) {
	// Which project is acting? The one the scenario named, or the
	// current one.
	acting := project
	if acting == "" {
		acting = currentProjectName(st)
	}
	wasSystem := projectSystem(st, acting)
	if err := makeSystem(st, acting); err != nil {
		return "", err
	}
	if st.blockFeature() && !wasSystem {
		defer setProjectSystem(st, acting, false)
	}

	// What does the account already have?
	runCLI(ctx, st, "tnt fleet list --json", apiURL, gw, gwTLS)
	st.mu.Lock()
	raw := st.stdout.String()
	st.stdout.Reset()
	st.stderr.Reset()
	st.mu.Unlock()

	var fleets []api.Fleet
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &fleets); err == nil && len(fleets) == 1 {
		name := fleets[0].Name
		if err := ensureMachine(st, name); err != nil {
			return "", err
		}
		// The account may put its own boxes on the machines of the
		// fleet: it is on the member list.
		if err := addMember(st, acting, name); err != nil {
			return "", err
		}
		return name, nil
	}

	st.mu.Lock()
	st.fleetSeq++
	name := fmt.Sprintf("%s-fleet-%d", prefix, st.fleetSeq)
	st.mu.Unlock()

	st.mu.Lock()
	st.discard = true
	st.mu.Unlock()
	runCLI(ctx, st, "tnt fleet create "+name, apiURL, gw, gwTLS)
	st.mu.Lock()
	st.discard = false
	st.mu.Unlock()

	if err := ensureMachine(st, name); err != nil {
		return "", err
	}

	// The account may put its own boxes on the machines of the fleet: it
	// is on the member list.
	if err := addMember(st, acting, name); err != nil {
		return "", err
	}
	return name, nil
}

// ensureNamedFleet makes a fleet with that name, if it is not there yet.
//
// A fleet that is already there is left alone — machines included: the
// scenario that made it may have said what it should look like.
func ensureNamedFleet(ctx context.Context, st *scenarioState, apiURL string, gw *fakeGateway, gwTLS *tls.Config, name string) error {
	// Creating a fleet is the system project's act, so the account
	// acting here is appointed one.
	acting := currentProjectName(st)
	wasSystem := projectSystem(st, acting)
	if err := makeSystem(st, acting); err != nil {
		return err
	}
	if st.blockFeature() && !wasSystem {
		defer setProjectSystem(st, acting, false)
	}

	// Does the fleet exist already?
	runCLI(ctx, st, "tnt fleet list --json", apiURL, gw, gwTLS)
	st.mu.Lock()
	raw := st.stdout.String()
	st.stdout.Reset()
	st.stderr.Reset()
	st.mu.Unlock()

	var fleets []api.Fleet
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &fleets); err == nil {
		for _, f := range fleets {
			if f.Name == name {
				return nil
			}
		}
	}

	st.mu.Lock()
	st.discard = true
	st.mu.Unlock()
	runCLI(ctx, st, "tnt fleet create "+name, apiURL, gw, gwTLS)
	st.mu.Lock()
	st.discard = false
	st.mu.Unlock()

	// A fleet is a pool of machines: put one in it, or it cannot take
	// any work.
	return ensureMachine(st, name)
}

// addMember puts a project on a fleet's member list.
//
// Membership is the right to place one's own boxes on the machines of a
// fleet. It is what the member list is for, and it is the only thing that
// grants it: creating the fleet does not.
func addMember(st *scenarioState, project, fleet string) error {
	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	id, err := projectID(db, project)
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("the database has no project named %q", project)
	}

	fleetID, err := fleetID(db, fleet)
	if err != nil {
		return err
	}
	if fleetID == "" {
		return fmt.Errorf("the database has no fleet named %q", fleet)
	}

	if _, err := db.Exec(
		`INSERT IGNORE INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`,
		fleetID, id,
	); err != nil {
		return fmt.Errorf("put the project on the member list: %v", err)
	}
	return nil
}

// ensureMachine puts a machine into the fleet.
//
// A fleet is a pool of machines and a box runs on one of them, so a
// scenario that wants a box needs a pool with a machine in it.
//
// The machine is written into the database the way an operator would:
// the platform owns that file, and the scenarios that are about the
// connection itself — node.feature — use the real thing.
func ensureMachine(st *scenarioState, fleet string) error {
	// The machine is this host: the platform knows a machine by the fleet
	// and the host name, so the scenarios that use the real connection
	// land on the same node.
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "machine-1"
	}

	st.mu.Lock()
	st.nodeSeq++
	seq := st.nodeSeq
	st.mu.Unlock()

	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	id, err := fleetID(db, fleet)
	if err != nil {
		return err
	}
	if id == "" {
		return nil
	}

	// The pool already has a machine.
	var machines int
	if err := db.QueryRow(`SELECT COUNT(*) FROM nodes WHERE fleet_id = ?`, id).Scan(&machines); err != nil {
		return fmt.Errorf("look at the machines: %v", err)
	}
	if machines > 0 {
		return nil
	}

	_, err = db.Exec(
		`INSERT INTO nodes (id, fleet_id, host, state, last_seen) VALUES (?, ?, ?, ?, ?)`,
		fmt.Sprintf("nod_test-%d", seq), id, host, "ready",
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("write the machine: %v", err)
	}
	return nil
}

// addMachine puts a machine with the given host into the fleet.
//
// It is the operator's move: a pool with two machines is written into the
// platform's file, the way an system project would do it.
func addMachine(st *scenarioState, fleet, host string) error {
	st.mu.Lock()
	st.nodeSeq++
	seq := st.nodeSeq
	st.mu.Unlock()

	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	id, err := fleetID(db, fleet)
	if err != nil {
		return err
	}
	if id == "" {
		return nil
	}

	// The pool already has this machine.
	var machines int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM nodes WHERE fleet_id = ? AND host = ?`, id, host,
	).Scan(&machines); err != nil {
		return fmt.Errorf("look at the machines: %v", err)
	}
	if machines > 0 {
		return nil
	}

	_, err = db.Exec(
		`INSERT INTO nodes (id, fleet_id, host, state, last_seen) VALUES (?, ?, ?, ?, ?)`,
		fmt.Sprintf("nod_test-%d", seq), id, host, "ready",
		time.Now().UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("write the machine: %v", err)
	}
	return nil
}

// markNodeLost takes a machine out of service.
//
// The connection is gone — the node keeps its identity, but the platform
// does not put new work on it.
func markNodeLost(st *scenarioState, fleet, host string) error {
	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	_, err = db.Exec(
		`UPDATE nodes SET state = 'lost'
		 WHERE fleet_id = (SELECT id FROM fleets WHERE name = ?) AND host = ?`,
		fleet, host,
	)
	if err != nil {
		return fmt.Errorf("take the machine out of service: %v", err)
	}
	return nil
}

// removeMachine takes the machine out of the fleet.
//
// It is the operator's move again: the pool is emptied by editing the
// platform's file.
func removeMachine(st *scenarioState, fleet string) error {
	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	_, err = db.Exec(
		`DELETE FROM nodes WHERE fleet_id = (SELECT id FROM fleets WHERE name = ?)`, fleet,
	)
	if err != nil {
		return fmt.Errorf("take the machines out of the fleet: %v", err)
	}
	return nil
}

// makeSystem appoints a project as an system project.
//
// This is the operator's move: the platform's data is a plain file, and
// an system project is appointed by editing it. The same edit will be a
// column in the database it will become.
func makeSystem(st *scenarioState, name string) error {
	if name == "" {
		return nil
	}

	// The project has to exist before it can be appointed.
	if _, err := store.NewStore(st.statePath).EnsureProject(name); err != nil {
		return err
	}

	db, err := platformDB(st.statePath)
	if err != nil {
		return err
	}
	defer db.Close()

	_, err = db.Exec("UPDATE projects SET `system` = 1 WHERE name = ?", name)
	if err != nil {
		return fmt.Errorf("appoint the system project: %v", err)
	}
	return nil
}

// scenarioState is the state of one scenario.
//
// It lives in the scenario's context so scenarios stay independent — godog
// v0.16 gives every scenario a fresh context.
type scenarioState struct {
	mu        sync.Mutex
	credDir   string
	statePath string
	// otherStateDSN is the optional second database used by the
	// scenario that starts a server with --state of its own.
	otherStateDSN string
	stdin         string
	stdout        bytes.Buffer
	stderr        bytes.Buffer
	exitCode      int
	done          bool
	stop          func()
	echoed        string
	// notedID and notedKey are what a scenario wrote down: the project
	// id and the private key it wants to compare later.
	notedID  string
	notedKey string
	// notedBoxID, notedFleetID and notedProjectID are the ids a
	// scenario wrote down, so that a command can name a thing by its
	// id.
	notedBoxID     string
	notedFleetID   string
	notedProjectID string
	notedBlockID   string
	// feature is the feature file the scenario came from. Block scenarios
	// treat the main project as an ordinary project unless the scenario
	// says otherwise, and publish public blocks from a helper system
	// project.
	feature string
	// endpoint is the platform API the CLI talks to. It is the real
	// platform server the scenario started, unless the scenario asked
	// for the fake one.
	endpoint string
	// fakeGateway makes the CLI open tunnels through the fake gateway,
	// so the SNI and the request frame can be looked at.
	fakeGateway bool
	// gatewayAddr is the address of the **real** gateway the scenario
	// started. When it is set the CLI talks to that one instead of
	// starting its own, so the whole path — the platform's certificate,
	// the mutual handshake, the tunnel — runs for real.
	gatewayAddr string
	// srv is the scenario's platform server. The gateway's address is
	// told to it, because it is what the machines publish to and what
	// the clients are told to dial.
	srv *platform.Server
	// sandbox is the machine's own half of a box: the stand-in the
	// node runs its boxes in. The scenario holds on to it, because a
	// box's network is the machine's own business and there is no other
	// way to look at it.
	//
	// It is an interface and not the stand-in itself: a nil stand-in
	// inside an interface is not a nil interface, and the machine would
	// take it for a machine that runs boxes.
	sandbox sandbox.Sandbox
	// boxRootfs is the rootfs a scenario asked about, if it asked for
	// one. How a box is asked to stop is its init's to understand, and
	// the init is read from the rootfs.
	boxRootfs string
	// agentSocket is the ssh agent the scenario made, if it asked for
	// one. It is closed when the scenario is over.
	agentSocket net.Listener
	// localService is the service the scenario opened on this machine,
	// if it asked for one. It is closed when the scenario is over.
	localService net.Listener
	// boxService is the service the scenario opened inside a box, if it
	// asked for one. It is closed when the scenario is over.
	boxService net.Listener
	// stopGateway stops the real gateway. It is separate from stop,
	// because a scenario may have both a gateway and a command running.
	stopGateway func()
	// running says whether the background command is still alive.
	running bool
	// discard sends the command output nowhere. Used by setup steps whose
	// output would otherwise pollute the assertions that follow.
	discard bool
	// fleetSeq numbers the fleets the harness creates, so every one of
	// them has its own name.
	fleetSeq int
	// nodeSeq numbers the machines the harness puts into a pool.
	nodeSeq int
	// certSerial is the certificate the last exchange bought, so a
	// scenario can ask what happened to it afterwards.
	certSerial string
	// publicElapsed is how long the last public connection took to be
	// answered or closed, and publicRefused says it never got in.
	publicElapsed time.Duration
	publicRefused bool
	// terminal is the terminal a scenario gave its command, if it asked
	// for one. A command at a keyboard behaves differently, and a
	// scenario can only see that with a terminal of its own.
	terminal *scenarioTerminal
}

// ensureState returns the scenario state, creating it on first use.
//
// Every scenario gets a real platform server over its own database, so
// the CLI talks HTTP for real — the same path it takes to the production
// platform. The server stops when the scenario's context is cancelled,
// which godog does at the end of the scenario.
func ensureState(ctx context.Context, t *testing.T) (context.Context, *scenarioState) {
	if st, ok := ctx.Value(stateKey{}).(*scenarioState); ok {
		return ctx, st
	}
	dir := t.TempDir()
	feature, _ := ctx.Value(featureKey{}).(string)
	st := &scenarioState{
		credDir:   dir,
		statePath: testdb.Reset(t),
		feature:   feature,
	}

	srv := platform.NewLocalServer(st.statePath)
	if strings.HasSuffix(feature, "block.feature") && featureBlockStoreRepo != "" {
		// Every scenario gets a fresh object store.
		if featureBlockStoreInstance != nil {
			featureBlockStoreInstance.reset()
		}
		if err := srv.SetBlockRepository(featureBlockStoreRepo); err != nil {
			t.Fatalf("configure the scenario's block store: %v", err)
		}
	}
	st.srv = srv
	ln, err := srv.Listen(platform.LoopbackAddr)
	if err != nil {
		t.Fatalf("listen for the scenario's platform server: %v", err)
	}
	go srv.Serve(ctx, ln)
	st.endpoint = "http://" + ln.Addr().String() + platform.APIPrefix

	// The platform tells the machines where to publish, and the clients
	// where to dial. The harness runs a real gateway for the scenarios
	// that want one; the rest say so with --gateway.
	srv.SetGatewayAddr(st.gatewayAddr)

	return context.WithValue(ctx, stateKey{}, st), st
}

func (st *scenarioState) out() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stdout.String()
}

func (st *scenarioState) errOut() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stderr.String()
}

func (st *scenarioState) code() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.exitCode
}

// clearOutput throws the collected output away.
//
// The buffers accumulate across the commands of a scenario, so a step that
// wants to assert on what one command printed — and only that command —
// clears them first.
func (st *scenarioState) clearOutput() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stdout.Reset()
	st.stderr.Reset()
}

// ---------------------------------------------------------------- 测试入口

// featureTags is the godog tag filter. @linux-root scenarios need a Linux
// machine with root and are excluded unless TNT_TAG names them.
func featureTags() string {
	if tag := strings.TrimSpace(os.Getenv("TNT_TAG")); tag != "" {
		return tag
	}
	return "~@linux-root"
}

func TestFeatures(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	gw, gwTLS := startFakeGateway(t)

	// Block scenarios use a small in-memory S3 stand-in: the platform signs
	// URLs for it and the block writer talks to it for real. Credentials
	// only live in this test process, and the range cache is per run.
	featureBlockStoreInstance = newFeatureBlockStore()
	storeSrv := httptest.NewServer(featureBlockStoreInstance)
	defer storeSrv.Close()
	featureBlockStoreRepo = storeSrv.URL + "/blocks"
	defer func() {
		featureBlockStoreRepo = ""
		featureBlockStoreInstance = nil
	}()
	t.Setenv("AWS_ACCESS_KEY_ID", "feature-access")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "feature-secret")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("TNT_BLOCK_CACHE_DIR", t.TempDir())

	// The fake platform issues client certificates with the same authority
	// the fake gateway checks against — the mutual check runs for real.
	api := &fakeAPI{}
	api.signClient = func() (certPEM, keyPEM, caPEM []byte, err error) {
		return gw.issueClient("prj_test")
	}
	api.gateway = gw.addr
	srv := httptest.NewServer(api)
	defer srv.Close()

	suite := godog.TestSuite{
		ScenarioInitializer: initializeScenario(t, srv.URL, api, gw, gwTLS),
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"features"},
			TestingT: t,
			// 有 undefined / pending 步骤就失败 —— 否则漏写步骤实现时测试照样全绿
			Strict: true,
			// 调试用：TNT_TAG 只跑带这个标签的场景。@linux-root 场景默认
			// 跳过：它们需要一台有 root 的 Linux 机器。
			Tags: featureTags(),
		},
	}

	if suite.Run() != 0 {
		t.Fatal("godog 套件返回非零状态")
	}
}

// ---------------------------------------------------------------- 步骤定义

func initializeScenario(t *testing.T, apiURL string, api *fakeAPI, gw *fakeGateway, gwTLS *tls.Config) func(*godog.ScenarioContext) {
	return func(sc *godog.ScenarioContext) {
		sc.Before(func(ctx context.Context, scenario *godog.Scenario) (context.Context, error) {
			return context.WithValue(ctx, featureKey{}, scenario.Uri), nil
		})
		// 场景之间不共享环境变量 —— 一个场景设的 TNT_TOKEN 不该漏到下一个。
		// 假 API 也一样：上个场景让它答 404，下个场景不该继承。
		sc.AfterScenario(func(*godog.Scenario, error) {
			os.Unsetenv("TNT_PROJECT")
			os.Unsetenv("TNT_PROJECT_KEY")
			os.Unsetenv("TNT_PROJECT_ID")
			api.reset()
		})

		// 服务器配置写在场景自己的目录里，命令用 `--config <dir>/server.yaml`
		// 读它。配置里的 <state> / <其他状态> 换成场景的数据库 DSN。
		sc.Step(`^服务器配置为:$`, func(ctx context.Context, body string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if strings.Contains(body, "<其他状态>") {
				dsn := testdb.Separate(t, "other")
				st.mu.Lock()
				st.otherStateDSN = dsn
				st.mu.Unlock()
			}
			body = strings.ReplaceAll(body, "<state>", st.statePath)
			st.mu.Lock()
			other := st.otherStateDSN
			st.mu.Unlock()
			body = strings.ReplaceAll(body, "<其他状态>", other)
			if err := os.WriteFile(filepath.Join(st.credDir, "server.yaml"), []byte(body), 0o600); err != nil {
				return ctx, fmt.Errorf("write the server configuration: %v", err)
			}
			return ctx, nil
		})

		sc.Step(`^平台 API 返回 (\d+) 和:$`, func(ctx context.Context, status int, body string) (context.Context, error) {
			api.set(status, body)
			return ctx, nil
		})

		sc.Step(`^我有一个 project$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The project is made the way a person makes one: the
			// command line makes the key, registers the public half and
			// keeps the private one here.
			if err := createProject(ctx, st, t, mainProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			id, err := projectID(db, mainProject)
			db.Close()
			if err != nil {
				return ctx, err
			}
			if st.blockFeature() {
				// The block scenarios treat main as an ordinary project
				// unless the scenario marks it as the system project.
				if err := setProjectSystem(st, mainProject, false); err != nil {
					return ctx, err
				}
			} else if err := seedRootfsBlock(st, id); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我有另一个 project$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			if err := createProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			// The other project is not the current one: the scenario
			// acts as it when it says so.
			if err := scenarioStore(st).Use(mainProject); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我准备好了没有 init 的 rootfs$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A rootfs without an init: the box's first process would
			// have nothing to be.
			root := filepath.Join(st.credDir, "fleet", "rootfs")
			if err := os.MkdirAll(filepath.Join(root, "sbin"), 0o755); err != nil {
				return ctx, err
			}
			if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
				return ctx, err
			}
			if err := os.WriteFile(filepath.Join(root, "bin", "busybox"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我准备好了有 init 的 rootfs$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A rootfs with an init in it: the box's first process is
			// the rootfs's own /sbin/init, and it is a link into the
			// guest, the way a real one is.
			root := filepath.Join(st.credDir, "fleet", "rootfs")
			if err := os.MkdirAll(filepath.Join(root, "sbin"), 0o755); err != nil {
				return ctx, err
			}
			if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
				return ctx, err
			}
			if err := os.WriteFile(filepath.Join(root, "bin", "busybox"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				return ctx, err
			}
			if err := os.Symlink("/bin/busybox", filepath.Join(root, "sbin", "init")); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		// 停箱子的信号发到箱子的 PID 1，所以得是箱子的 init 认的那个：
		// systemd 收到 SIGTERM 只会 reexec，它的关机是 SIGRTMIN+4；别的
		// init 用 SIGTERM。哪一个是哪一个，看的是 rootfs 里的 /sbin/init。
		sc.Step(`^机器要停一个 init 是 (\w+) 的箱子$`, func(ctx context.Context, init string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			target := "/bin/" + init
			if init == "systemd" {
				target = "/lib/systemd/systemd"
			}
			root := filepath.Join(st.credDir, "rootfs-"+init)
			if err := os.MkdirAll(filepath.Join(root, "sbin"), 0o755); err != nil {
				return ctx, err
			}
			// The file behind the link only has to be there: what is
			// read is the name of the init, not what it does.
			binary := filepath.Join(root, filepath.FromSlash(target))
			if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
				return ctx, err
			}
			if err := os.WriteFile(binary, []byte{0x7f, 'E', 'L', 'F'}, 0o755); err != nil {
				return ctx, err
			}
			if err := os.Symlink(target, filepath.Join(root, "sbin", "init")); err != nil {
				return ctx, err
			}

			st.mu.Lock()
			st.boxRootfs = root
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^它用的信号是 (\S+)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			st.mu.Lock()
			root := st.boxRootfs
			st.mu.Unlock()

			if got := sandbox.StopSignal(root); got != want {
				return ctx, fmt.Errorf("the machine stops the box with %s, want %s", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^机群节点只在 Linux 上跑$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A fleet node runs its boxes in containers, and that needs
			// Linux. On Linux the node starts; elsewhere it says why it
			// cannot, and that is what is checked here.
			if runtime.GOOS == "linux" {
				return ctx, nil
			}

			runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			code := runCLI(runCtx, st, "tnt fleet node --sandbox podman --fleet-dir "+filepath.Join(st.credDir, "fleet"), apiURL, gw, gwTLS)
			st.mu.Lock()
			st.exitCode = code
			st.done = true
			st.mu.Unlock()

			if code == 0 {
				return ctx, fmt.Errorf("the node started on %s, but a fleet node needs Linux", runtime.GOOS)
			}
			if !strings.Contains(st.errOut(), "Linux") {
				return ctx, fmt.Errorf("the error does not say what is wrong: %q", st.errOut())
			}
			return ctx, nil
		})

		sc.Step(`^错误输出最终应该包含 "(.*)"$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// 后台跑的命令（节点）说的话不会正好赶上断言：这个步骤
			// 等它一会儿。
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if strings.Contains(st.errOut(), want) {
					return ctx, nil
				}
				time.Sleep(20 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the error output does not say %q: %q", want, st.errOut())
		})

		sc.Step(`^我执行 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			cmd = substituteNoted(st, cmd)
			code := runCLI(ctx, st, cmd, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.exitCode = code
			st.done = true
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我启动 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if strings.Contains(cmd, "<其他状态>") && st.otherStateDSN == "" {
				dsn := testdb.Separate(t, "other")
				st.mu.Lock()
				st.otherStateDSN = dsn
				st.mu.Unlock()
			}
			project := ""
			if st.blockFeature() && strings.Contains(cmd, "fleet node") {
				if err := ensureHelperSystem(ctx, st, t, gw, gwTLS); err != nil {
					return ctx, err
				}
				project = "system"
			}
			return startBackground(ctx, st, cmd, apiURL, gw, gwTLS, project)
		})

		// 跟「我启动」一样在后台跑一个不会自己退出的命令，但说的是另一个
		// project —— 比如另一个 project 的端口转发。
		sc.Step(`^我用另一个 project 启动 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if err := ensureLocalProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			return startBackground(ctx, st, cmd, apiURL, gw, gwTLS, otherProject)
		})

		sc.Step(`^我停止它$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			stop := st.stop
			st.stop = nil
			st.mu.Unlock()
			if stop != nil {
				stop()
			}
			return ctx, nil
		})

		// 一个在键盘前的命令，要有一个真的终端：它得能看出自己有个
		// 终端，场景也得能看见终端是什么样。
		sc.Step(`^我在一个终端里执行 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			return runInTerminal(ctx, st, 24, 80, cmd, apiURL, gw, gwTLS, false)
		})

		sc.Step(`^我在一个 (\d+) 列 (\d+) 行的终端里执行 "(.*)"$`, func(ctx context.Context, rows, cols int, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			return runInTerminal(ctx, st, rows, cols, cmd, apiURL, gw, gwTLS, false)
		})

		sc.Step(`^我在一个终端里启动 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			return runInTerminal(ctx, st, 24, 80, cmd, apiURL, gw, gwTLS, true)
		})

		sc.Step(`^我在一个 (\d+) 列 (\d+) 行的终端里启动 "(.*)"$`, func(ctx context.Context, rows, cols int, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			return runInTerminal(ctx, st, rows, cols, cmd, apiURL, gw, gwTLS, true)
		})

		sc.Step(`^我在终端里输入 "(.*)"$`, func(ctx context.Context, text string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			term := st.scenarioTerminal()
			if term == nil {
				return ctx, fmt.Errorf("the command was not given a terminal")
			}
			// The session has to be up before anything is typed: the
			// keys go to the box, and there is no box yet.
			if !st.waitForOutput("login shell", 10*time.Second) {
				return ctx, fmt.Errorf("the session did not come up: %q", st.out())
			}
			if err := term.typeText(text + "\n"); err != nil {
				return ctx, terminalError(err)
			}
			return ctx, nil
		})

		sc.Step(`^终端里应该看不到 (.*)$`, func(ctx context.Context, unwanted string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			term := st.scenarioTerminal()
			if term == nil {
				return ctx, fmt.Errorf("the command was not given a terminal")
			}
			// The terminal is given a moment to show what it was
			// given.
			time.Sleep(300 * time.Millisecond)
			if got := term.output(); strings.Contains(got, unwanted) {
				return ctx, fmt.Errorf("the terminal shows %q, want it not to show %q", got, unwanted)
			}
			return ctx, nil
		})

		sc.Step(`^本地终端应该恢复原来的样子$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			term := st.scenarioTerminal()
			if term == nil {
				return ctx, fmt.Errorf("the command was not given a terminal")
			}
			if !term.restored() {
				return ctx, fmt.Errorf("the terminal was not given back the way it was")
			}
			return ctx, nil
		})

		sc.Step(`^我把终端变成 (\d+) 列 (\d+) 行$`, func(ctx context.Context, rows, cols int) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			term := st.scenarioTerminal()
			if term == nil {
				return ctx, fmt.Errorf("the command was not given a terminal")
			}
			if err := term.resize(rows, cols); err != nil {
				return ctx, terminalError(err)
			}
			return ctx, nil
		})

		sc.Step(`^输出最终应该包含 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// 后台跑的命令说的话不会正好赶上断言：这个步骤等它一会儿。
			if !st.waitForOutput(want, 10*time.Second) {
				return ctx, fmt.Errorf("the output does not say %q: %q", want, st.out())
			}
			return ctx, nil
		})

		sc.Step(`^我启动真网关$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The real gateway, in this process, on a port the
			// operating system picks. The client will talk to it over
			// TLS with the certificate the platform issued, so the whole
			// path runs for real.
			runCtx, cancel := context.WithCancel(ctx)

			st.mu.Lock()
			st.stopGateway = cancel
			st.mu.Unlock()

			go func() {
				runCLI(runCtx, st, "tnt gateway --addr 127.0.0.1:0 --public-timeout 4s", apiURL, gw, gwTLS)
			}()

			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if addr := addressAfter(st.out(), "tnt gateway listening on "); addr != "" {
					st.mu.Lock()
					st.gatewayAddr = addr
					srv := st.srv
					st.mu.Unlock()
					// The platform says where the gateway is: the
					// machines publish there, and the clients dial it.
					srv.SetGatewayAddr(addr)
					return ctx, nil
				}
				time.Sleep(10 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the gateway did not report its address:\n%s", st.out())
		})

		sc.Step(`^我停止网关$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			stop := st.stopGateway
			st.stopGateway = nil
			st.gatewayAddr = ""
			st.mu.Unlock()
			if stop != nil {
				stop()
			}
			return ctx, nil
		})

		sc.Step(`^节点已经连上平台$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The daemon prints its banner before it dials, so the
			// banner is not proof that the platform knows the machine.
			// The connection is: it says so on stderr.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if strings.Contains(st.errOut(), "connected fleet=") {
					return ctx, nil
				}
				time.Sleep(20 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the node did not connect:\n%s", st.errOut())
		})

		sc.Step(`^网关已经报出自己的地址$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			addr := st.gatewayAddr
			st.mu.Unlock()
			if addr == "" {
				return ctx, fmt.Errorf("the gateway did not report its address:\n%s", st.out())
			}
			return ctx, nil
		})

		// 用名字连网关：这才是公网客户端的样子 —— 只有 TLS 和 SNI，没有
		// 客户端证书。证书是平台 CA 签的 wildcard，所以客户端信任同一
		// 个 CA 就能验过。
		sc.Step(`^我用名字 (\S+) 连接网关并发送 (.*)$`, func(ctx context.Context, name, payload string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			st.mu.Lock()
			addr := st.gatewayAddr
			st.mu.Unlock()
			if addr == "" {
				return ctx, fmt.Errorf("no gateway is running")
			}

			authority, err := pki.Load(pki.DefaultDir())
			if err != nil {
				return ctx, fmt.Errorf("load the platform's authority: %v", err)
			}

			started := time.Now()
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second},
				"tcp", addr, &tls.Config{
					RootCAs:    authority.Pool(),
					ServerName: name,
					MinVersion: tls.VersionTLS12,
				})
			if err != nil {
				st.mu.Lock()
				st.publicRefused = true
				st.publicElapsed = time.Since(started)
				st.echoed = ""
				st.mu.Unlock()
				return ctx, nil
			}
			defer conn.Close()

			if _, err := conn.Write([]byte(unescapeNewlines(payload))); err != nil {
				st.mu.Lock()
				st.publicRefused = true
				st.publicElapsed = time.Since(started)
				st.mu.Unlock()
				return ctx, nil
			}

			// A public connection is closed at the timeout when nothing
			// answers, so the read is given longer than that.
			conn.SetReadDeadline(time.Now().Add(15 * time.Second))
			raw, _ := io.ReadAll(conn)
			elapsed := time.Since(started)

			st.mu.Lock()
			st.echoed = string(raw)
			st.publicElapsed = elapsed
			st.publicRefused = len(raw) == 0
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^网关应该不接受这个连接$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			refused := st.publicRefused
			elapsed := st.publicElapsed
			st.mu.Unlock()
			if !refused {
				return ctx, fmt.Errorf("the gateway accepted a connection for a name that is not published (after %s)", elapsed)
			}
			return ctx, nil
		})

		sc.Step(`^网关应该等到超时才关掉这个连接$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			elapsed := st.publicElapsed
			got := st.echoed
			st.mu.Unlock()
			if got != "" {
				return ctx, fmt.Errorf("the connection was answered with %q, want nothing", got)
			}
			// The gateway is told to wait four seconds in this harness.
			// Waiting at least half of it is what "until the timeout"
			// means here.
			if elapsed < 2*time.Second {
				return ctx, fmt.Errorf("the connection was closed after %s, want it to wait for the timeout", elapsed)
			}
			return ctx, nil
		})

		sc.Step(`^箱子的 (\d+) 端口没有在听$`, func(ctx context.Context, port string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			number, err := strconv.Atoi(port)
			if err != nil {
				return ctx, fmt.Errorf("%q is not a port: %v", port, err)
			}

			st.mu.Lock()
			stand, ok := st.sandbox.(*sandbox.Stub)
			st.mu.Unlock()
			if !ok || stand == nil {
				return ctx, fmt.Errorf("there is no machine running")
			}
			stand.Refuse(number)
			return ctx, nil
		})

		sc.Step(`^没有证书的连接应该被网关拒绝$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			addr := st.gatewayAddr
			st.mu.Unlock()
			if addr == "" {
				return ctx, fmt.Errorf("no gateway is running")
			}

			// A client with no certificate. The gateway asks for one and
			// checks it against the platform's authority, so this
			// connection is not a connection at all.
			conn, err := tls.Dial("tcp", addr, &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         "web.tnthub.app",
				MinVersion:         tls.VersionTLS12,
			})
			if err != nil {
				return ctx, nil // refused during the handshake
			}
			defer conn.Close()

			// TLS 1.3 finishes the client's handshake before the server
			// has looked at the certificate, so the refusal may only
			// arrive with the first byte.
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 1)
			if _, err := conn.Read(buf); err != nil {
				return ctx, nil // refused
			}
			return ctx, fmt.Errorf("the gateway accepted a connection without a certificate")
		})

		sc.Step(`^project 可以换成客户端证书$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			cred, err := scenarioStore(st).Select("")
			if err != nil {
				return ctx, err
			}

			st.mu.Lock()
			endpoint := st.endpoint
			st.mu.Unlock()

			// The project is traded for a certificate here, once, at the
			// platform. The certificate is what the gateway sees.
			//
			// The signature is over the path as it goes on the wire,
			// version prefix and all.
			base, err := url.Parse(endpoint)
			if err != nil {
				return ctx, err
			}
			path := strings.TrimRight(base.Path, "/") + "/projects/" + cred.ID + "/certificates"
			req, err := http.NewRequest(http.MethodPost, endpoint+"/projects/"+cred.ID+"/certificates", nil)
			if err != nil {
				return ctx, err
			}
			sig, err := sign.Sign(cred.Key, cred.ID, http.MethodPost, path, nil)
			if err != nil {
				return ctx, err
			}
			req.Header.Set("Authorization", sig.Header())

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return ctx, err
			}
			defer resp.Body.Close()

			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				return ctx, err
			}
			if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
				return ctx, fmt.Errorf("the certificate exchange answered %d: %s", resp.StatusCode, raw)
			}

			var issued struct {
				Certificate string `json:"certificate"`
				PrivateKey  string `json:"private_key"`
				CA          string `json:"ca"`
				Serial      string `json:"serial"`
			}
			if err := json.Unmarshal(raw, &issued); err != nil {
				return ctx, fmt.Errorf("parse the certificate: %v\n%s", err, raw)
			}
			if issued.Certificate == "" || issued.PrivateKey == "" || issued.CA == "" {
				return ctx, fmt.Errorf("the platform did not issue a whole certificate: %s", raw)
			}

			// The certificate says who the account is: that is what the
			// gateway reads.
			block, _ := pem.Decode([]byte(issued.Certificate))
			if block == nil {
				return ctx, fmt.Errorf("the certificate is not PEM")
			}
			leaf, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return ctx, err
			}
			if leaf.Subject.CommonName == "" {
				return ctx, fmt.Errorf("the certificate does not say who the account is")
			}
			if issued.Serial == "" {
				return ctx, fmt.Errorf("the platform did not say which certificate it signed")
			}
			st.mu.Lock()
			st.certSerial = issued.Serial
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^刚刚换到的证书应该被吊销$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			st.mu.Lock()
			serial := st.certSerial
			st.mu.Unlock()
			if serial == "" {
				return ctx, fmt.Errorf("no certificate was bought in this scenario")
			}

			known, revoked := store.NewStore(st.statePath).CertificateStatus(serial)
			if !known {
				return ctx, fmt.Errorf("the platform does not know the certificate it signed (%s)", serial)
			}
			if !revoked {
				return ctx, fmt.Errorf("the certificate %s is still valid after logging out", serial)
			}
			return ctx, nil
		})

		sc.Step(`^两个 project 是两个身份$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// A key is a project. Two keys are two projects: the id
			// is the identity, and a name is only a label.
			db := store.NewStore(st.statePath)
			first, err := db.EnsureProject(mainProject)
			if err != nil {
				return ctx, err
			}
			second, err := db.EnsureProject(otherProject)
			if err != nil {
				return ctx, err
			}

			if first.ID == second.ID {
				return ctx, fmt.Errorf("two keys share the project %q", first.ID)
			}
			return ctx, nil
		})

		sc.Step(`^状态数据库 (.*) 里有 project$`, func(ctx context.Context, path string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			path = strings.ReplaceAll(path, "<dir>", st.credDir)
			path = strings.ReplaceAll(path, "<state>", st.statePath)
			st.mu.Lock()
			other := st.otherStateDSN
			st.mu.Unlock()
			path = strings.ReplaceAll(path, "<其他状态>", other)

			db, err := platformDB(path)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			var projects int
			if err := db.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&projects); err != nil {
				return ctx, fmt.Errorf("read the database: %v", err)
			}
			if projects == 0 {
				return ctx, fmt.Errorf("the database holds no project")
			}
			return ctx, nil
		})

		sc.Step(`^我的标准输入是 (.*)$`, func(ctx context.Context, in string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			st.stdin = in
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^环境变量 TNT_PROJECT 是\s*(.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			os.Setenv("TNT_PROJECT", name)
			return ctx, nil
		})

		sc.Step(`^我的 ssh agent 准备好了$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			dir, err := os.MkdirTemp("", "tnt-agent-")
			if err != nil {
				return ctx, fmt.Errorf("make the agent's directory: %v", err)
			}
			path := filepath.Join(dir, "agent.sock")
			ln, err := net.Listen("unix", path)
			if err != nil {
				return ctx, fmt.Errorf("make the agent's socket: %v", err)
			}

			// The agent is a stand-in: it takes the connections and
			// says nothing. What the scenario checks is that the box
			// was given a way to reach it.
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					conn.Close()
				}
			}()

			st.mu.Lock()
			st.agentSocket = ln
			st.mu.Unlock()

			os.Setenv("SSH_AUTH_SOCK", path)

			// The agent is the scenario's own: it goes away with the
			// scenario, and so does the variable that points at it.
			go func() {
				<-ctx.Done()
				ln.Close()
				os.Unsetenv("SSH_AUTH_SOCK")
			}()

			return ctx, nil
		})

		sc.Step(`^我在 (\d+) 上开一个本地服务$`, func(ctx context.Context, port string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			ln, err := net.Listen("tcp", "127.0.0.1:"+port)
			if err != nil {
				return ctx, fmt.Errorf("listen for the local service: %v", err)
			}

			// The service says back what it is given: the scenario
			// wants to see that the bytes travelled the whole way.
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					go func() {
						defer conn.Close()
						_, _ = io.Copy(conn, conn)
					}()
				}
			}()

			st.mu.Lock()
			st.localService = ln
			st.mu.Unlock()

			go func() {
				<-ctx.Done()
				ln.Close()
			}()

			return ctx, nil
		})

		// 一个箱子里的服务，只听箱子的 127.0.0.1：机器从外面是够不着
		// 它的 —— 箱子有自己的网络，它的 loopback 是它自己的。
		sc.Step(`^我在箱子的 (\d+) 端口开一个只听 127\.0\.0\.1 的服务$`, func(ctx context.Context, port string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			st.mu.Lock()
			stand, ok := st.sandbox.(*sandbox.Stub)
			st.mu.Unlock()
			if !ok || stand == nil {
				return ctx, fmt.Errorf("there is no machine running")
			}

			number, err := strconv.Atoi(port)
			if err != nil {
				return ctx, fmt.Errorf("%q is not a port: %v", port, err)
			}

			ln, err := stand.Loopback(number)
			if err != nil {
				return ctx, fmt.Errorf("open the box's own service: %v", err)
			}

			st.mu.Lock()
			st.boxService = ln
			st.mu.Unlock()

			go func() {
				<-ctx.Done()
				ln.Close()
			}()

			return ctx, nil
		})

		// 发行版装完 rootfs 不一定带 sftp-server：箱子自己的东西，箱子
		// 也可以没有。
		sc.Step(`^箱子里没有 sftp server$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			st.mu.Lock()
			stand, ok := st.sandbox.(*sandbox.Stub)
			st.mu.Unlock()
			if !ok || stand == nil {
				return ctx, fmt.Errorf("there is no machine running")
			}

			stand.Without("sftp-server")
			return ctx, nil
		})

		sc.Step(`^环境变量 TNT_PROJECT_KEY 是\s*(.*)$`, func(ctx context.Context, key string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if key == notedKey {
				st.mu.Lock()
				key = st.notedKey
				st.mu.Unlock()
			}
			os.Setenv("TNT_PROJECT_KEY", key)
			return ctx, nil
		})

		sc.Step(`^环境变量 TNT_PROJECT_ID 是\s*(.*)$`, func(ctx context.Context, id string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if id == notedID {
				st.mu.Lock()
				id = st.notedID
				st.mu.Unlock()
			}
			os.Setenv("TNT_PROJECT_ID", id)
			return ctx, nil
		})

		sc.Step(`^平台 API 由假服务应答$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// Point the CLI at the fake API, and give it the fake
			// gateway, so the requests it sends can be looked at.
			st.mu.Lock()
			st.endpoint = apiURL
			st.fakeGateway = true
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我不指定 endpoint 执行 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// No --endpoint on this line and no endpoint from the
			// harness: the command talks to the platform the account
			// logged in to, which is in the credential file.
			code := runCLIWith(ctx, st, cmd, apiURL, gw, gwTLS, false, false)
			st.mu.Lock()
			st.exitCode = code
			st.done = true
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我记下沙箱 (.*) 的 id$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			id, err := boxID(db, name)
			if err != nil {
				return ctx, err
			}
			if id == "" {
				return ctx, fmt.Errorf("there is no box named %s", name)
			}
			st.mu.Lock()
			st.notedBoxID = id
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^两个箱子的网络不一样$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// 机器按 id 认箱子，不是按名字 —— 先把名字换成 id。
			one, err := boxIDOf(st, "one")
			if err != nil {
				return ctx, err
			}
			two, err := boxIDOf(st, "two")
			if err != nil {
				return ctx, err
			}

			boxes, err := machineSandbox(st)
			if err != nil {
				return ctx, err
			}

			first, err := boxes.Network(ctx, one)
			if err != nil {
				return ctx, err
			}
			second, err := boxes.Network(ctx, two)
			if err != nil {
				return ctx, err
			}

			if first.Name == "" || second.Name == "" {
				return ctx, fmt.Errorf("a box has no network of its own: %q and %q", first.Name, second.Name)
			}
			if first.Name == second.Name {
				return ctx, fmt.Errorf("the two boxes are on the same network %q", first.Name)
			}
			return ctx, nil
		})

		sc.Step(`^机器给每个箱子一个网络$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			one, err := boxIDOf(st, "one")
			if err != nil {
				return ctx, err
			}
			two, err := boxIDOf(st, "two")
			if err != nil {
				return ctx, err
			}

			boxes, err := machineSandbox(st)
			if err != nil {
				return ctx, err
			}

			// 机器自己的回答：问运行时，不问自己的记忆。
			networks, err := boxes.Networks(ctx)
			if err != nil {
				return ctx, err
			}

			want := map[string]bool{
				sandbox.NetworkName(one): true,
				sandbox.NetworkName(two): true,
			}
			for _, network := range networks {
				if !want[network] {
					return ctx, fmt.Errorf("the machine has the network %q, and it is not a box's own", network)
				}
				delete(want, network)
			}
			if len(want) != 0 {
				return ctx, fmt.Errorf("the machine has %d networks, want one for each box", len(networks))
			}
			return ctx, nil
		})

		sc.Step(`^箱子 (.*) 的转发在自己的网关上$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			id, err := boxIDOf(st, name)
			if err != nil {
				return ctx, err
			}

			boxes, err := machineSandbox(st)
			if err != nil {
				return ctx, err
			}

			network, err := boxes.Network(ctx, id)
			if err != nil {
				return ctx, err
			}

			// 机器自己的日志是它说这件事的地方：转发在哪个地址、在
			// 哪个网络上。等一会儿：机器是过一会儿才把转发开好的。
			deadline := time.Now().Add(15 * time.Second)
			for {
				forwards := forwardsOf(st)
				if len(forwards) == 0 {
					if !time.Now().Before(deadline) {
						return ctx, fmt.Errorf("the machine did not say where the forward is:\n%s", st.errOut())
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}
				for _, forward := range forwards {
					if forward.network != network.Name {
						continue
					}
					host, _, err := net.SplitHostPort(forward.address)
					if err != nil {
						return ctx, fmt.Errorf("the machine said %q, which is not an address", forward.address)
					}
					if host != network.Host {
						return ctx, fmt.Errorf("the forward of the box %q is on %s, want the gateway of its own network %s",
							name, host, network.Host)
					}
					return ctx, nil
				}
				if !time.Now().Before(deadline) {
					return ctx, fmt.Errorf("the machine has no forward on the network %q of the box %q:\n%s",
						network.Name, name, st.errOut())
				}
				time.Sleep(50 * time.Millisecond)
			}
		})

		sc.Step(`^机器把箱子 (.*) 的网络拿走了$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// 箱子删了，平台上就没有它了 —— id 是场景在删之前记下的。
			id, err := boxIDOf(st, name)
			if err != nil {
				st.mu.Lock()
				id = st.notedBoxID
				st.mu.Unlock()
				if id == "" {
					return ctx, err
				}
			}

			boxes, err := machineSandbox(st)
			if err != nil {
				return ctx, err
			}

			// 箱子删了，机器是过一会儿才把它拿走的：等一下。
			want := sandbox.NetworkName(id)
			deadline := time.Now().Add(3 * time.Second)
			for {
				networks, err := boxes.Networks(ctx)
				if err != nil {
					return ctx, err
				}
				gone := true
				for _, network := range networks {
					if network == want {
						gone = false
					}
				}
				if gone {
					return ctx, nil
				}
				if !time.Now().Before(deadline) {
					return ctx, fmt.Errorf("the machine still has the network %q of the box that is gone", want)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})

		sc.Step(`^我记下机群 (.*) 的 id$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			id, err := fleetID(db, name)
			if err != nil {
				return ctx, err
			}
			if id == "" {
				return ctx, fmt.Errorf("there is no fleet named %s", name)
			}
			st.mu.Lock()
			st.notedFleetID = id
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我记下 project (.*) 的 id$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			id, err := projectID(db, name)
			if err != nil {
				return ctx, err
			}
			if id == "" {
				return ctx, fmt.Errorf("there is no project named %s", name)
			}
			st.mu.Lock()
			st.notedProjectID = id
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我已经创建了沙箱 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A box needs a fleet to live in, so the account gets one
			// first — the way a user would.
			fleet, err := ensureFleet(ctx, st, apiURL, gw, gwTLS, "", "main")
			if err != nil {
				return ctx, err
			}

			// Run the real command so the box lands in the local store the
			// same way it would in production — but throw the output away,
			// otherwise it would pollute the assertions that follow.
			//
			// The command does not name a fleet: the platform picks it.
			_ = fleet
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt box create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我用另一个 project 创建了沙箱 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A different project means a different owner, so the box
			// lands in somebody else's hands. $TNT_PROJECT is the way to
			// act as another project without touching the local config.
			if err := ensureLocalProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			if _, err := ensureFleet(ctx, st, apiURL, gw, gwTLS, otherProject, "other"); err != nil {
				return ctx, err
			}

			os.Setenv("TNT_PROJECT", otherProject)
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt box create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			os.Unsetenv("TNT_PROJECT")
			return ctx, nil
		})

		sc.Step(`^另一个 project 创建了沙箱 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// An ordinary project: it has no fleet of its own and does not
			// choose one — the platform puts the box where the project has
			// usage rights.
			if err := ensureLocalProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}

			os.Setenv("TNT_PROJECT", otherProject)
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt box create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			os.Unsetenv("TNT_PROJECT")
			return ctx, nil
		})

		sc.Step(`^我创建了机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// Run the real command so the fleet lands in the platform the
			// same way it would in production — but throw the output away,
			// it is setup, not the thing being asserted on.
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt fleet create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()

			// A fleet is a pool of machines: put one in it, or it cannot
			// take any work.
			if err := ensureMachine(st, name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我有权限使用机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The right to put boxes on a fleet's machines is a
			// membership. Creating the fleet is not what grants it —
			// the project is put on the member list, and that is what
			// lets it place a box there.
			//
			// The fleet is made if it is not there: a scenario that
			// wants to use a fleet needs one to use.
			if err := ensureNamedFleet(ctx, st, apiURL, gw, gwTLS, name); err != nil {
				return ctx, err
			}
			if err := addMember(st, currentProjectName(st), name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^另一个 project 创建了机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// Creating a fleet is an system project's act, so the second
			// project is appointed one: the scenario is about which fleet
			// is chosen, not about who may create one.
			if err := ensureLocalProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			if err := makeSystem(st, otherProject); err != nil {
				return ctx, err
			}
			os.Setenv("TNT_PROJECT", otherProject)
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt fleet create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			os.Unsetenv("TNT_PROJECT")
			return ctx, nil
		})

		sc.Step(`^我用另一个 project 执行 "(.*)"$`, func(ctx context.Context, cmd string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if err := ensureLocalProject(ctx, st, t, otherProject, gw, gwTLS); err != nil {
				return ctx, err
			}
			os.Setenv("TNT_PROJECT", otherProject)
			code := runCLI(ctx, st, substituteNoted(st, cmd), apiURL, gw, gwTLS)
			os.Unsetenv("TNT_PROJECT")
			st.mu.Lock()
			st.exitCode = code
			st.done = true
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^平台把机群 (.*) 设置成公开$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// This is the system project's move: the platform's data is a
			// database, and a person with access to it edits it by hand.
			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			if _, err := db.Exec(`UPDATE fleets SET public = 1 WHERE name = ?`, name); err != nil {
				return ctx, fmt.Errorf("open the fleet to everybody: %v", err)
			}
			return ctx, nil
		})

		sc.Step(`^平台把 project (.*) 标记成系统 project$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The system project is appointed by editing the database —
			// the same move an operator makes in the database it will
			// become.
			if err := ensureLocalProject(ctx, st, t, name, gw, gwTLS); err != nil {
				return ctx, err
			}
			if err := makeSystem(st, name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^平台把 project (.*) 加进机群 (.*)$`, func(ctx context.Context, project, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The project has to exist before it can be put on a list.
			if err := ensureLocalProject(ctx, st, t, project, gw, gwTLS); err != nil {
				return ctx, err
			}

			// The member list holds project ids, and the name is how a
			// scenario names a project. Members are managed by an
			// system project, which is the move being made here: run
			// the real command with the target project id.
			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			id, err := projectID(db, project)
			db.Close()
			if err != nil {
				return ctx, err
			}
			if id == "" {
				return ctx, fmt.Errorf("the database has no project named %q", project)
			}
			code := runCLI(ctx, st, "tnt fleet join "+name+" --project "+id, apiURL, gw, gwTLS)
			if code != 0 {
				return ctx, fmt.Errorf("tnt fleet join %s --project %s failed with exit code %d\nstdout:\n%s\nstderr:\n%s",
					name, id, code, st.out(), st.errOut())
			}
			return ctx, nil
		})

		sc.Step(`^平台 API 收到的路径应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := api.lastRequestPath(); got != want {
				return ctx, fmt.Errorf("platform API path = %q, want %q", got, want)
			}
			return ctx, nil
		})

		// 带前缀的原始路径：假 API 自己会剥掉 /api/v1，所以要另外记一份。
		sc.Step(`^平台 API 收到的原始路径应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := api.lastRequestRawPath(); got != want {
				return ctx, fmt.Errorf("platform API raw path = %q, want %q", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^我清空输出$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.clearOutput()
			return ctx, nil
		})

		sc.Step(`^平台 API 服务器已就绪$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The server prints the address it is listening on. The port
			// may have been left to the operating system, so it has to be
			// read back rather than assumed.
			out := st.out()
			const marker = "listening on "
			i := strings.Index(out, marker)
			if i < 0 {
				return ctx, fmt.Errorf("the server did not report its address:\nstdout: %q\nstderr: %q", out, st.errOut())
			}
			addr := out[i+len(marker):]
			if nl := strings.IndexAny(addr, "\r\n"); nl >= 0 {
				addr = addr[:nl]
			}
			addr = strings.TrimSpace(addr)
			if addr == "" {
				return ctx, fmt.Errorf("the server reported an empty address")
			}

			st.mu.Lock()
			st.endpoint = "http://" + addr + platform.APIPrefix
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我应该收到包含 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			got := st.echoed
			st.mu.Unlock()
			if !strings.Contains(got, want) {
				return ctx, fmt.Errorf("received %q, want it to contain %q\nstderr:\n%s", got, want, st.errOut())
			}
			return ctx, nil
		})

		sc.Step(`^我连接到 (.*) 并发送 (.*)$`, func(ctx context.Context, addr, payload string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				return ctx, fmt.Errorf("dial %s: %v", addr, err)
			}
			defer conn.Close()

			if _, err := conn.Write([]byte(unescapeNewlines(payload))); err != nil {
				return ctx, fmt.Errorf("write to %s: %v", addr, err)
			}

			// Read until the other side closes — a simulated box answers
			// with a complete response and then hangs up.
			conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			raw, _ := io.ReadAll(conn)

			st.mu.Lock()
			st.echoed = string(raw)
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^我应该收到 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			st.mu.Lock()
			got := st.echoed
			st.mu.Unlock()
			if got != want {
				return ctx, fmt.Errorf("received %q, want %q", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^退出码应该是 (\d+)$`, func(ctx context.Context, want int) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.code(); got != want {
				return ctx, fmt.Errorf("exit code should be %d, got %d\nstdout:\n%s\nstderr:\n%s",
					want, got, st.out(), st.errOut())
			}
			return ctx, nil
		})

		sc.Step(`^输出应该包含 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.out(); !strings.Contains(got, want) {
				return ctx, fmt.Errorf("stdout does not contain %q, got:\n%s", want, got)
			}
			return ctx, nil
		})

		// 平台地址是用户给的：前缀是产品的事。
		sc.Step(`^记住的平台地址应该是平台的地址$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			entry, err := scenarioStore(st).Current()
			if err != nil {
				return ctx, fmt.Errorf("no project stored: %v", err)
			}
			if entry.Endpoint != apiURL {
				return ctx, fmt.Errorf("the project remembers %q, want the platform's address %q", entry.Endpoint, apiURL)
			}
			return ctx, nil
		})

		sc.Step(`^输出应该包含平台的地址$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.out(); !strings.Contains(got, apiURL) {
				return ctx, fmt.Errorf("stdout does not mention the platform's address %q, got:\n%s", apiURL, got)
			}
			return ctx, nil
		})

		sc.Step(`^输出不应该包含 (.*)$`, func(ctx context.Context, unwanted string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.out(); strings.Contains(got, unwanted) {
				return ctx, fmt.Errorf("stdout should not contain %q, got:\n%s", unwanted, got)
			}
			return ctx, nil
		})

		sc.Step(`^错误输出应该包含 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.errOut(); !strings.Contains(got, want) {
				return ctx, fmt.Errorf("stderr does not contain %q, got:\n%s", want, got)
			}
			return ctx, nil
		})

		sc.Step(`^错误输出不应该包含 (.*)$`, func(ctx context.Context, unwanted string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if got := st.errOut(); strings.Contains(got, unwanted) {
				return ctx, fmt.Errorf("stderr should not contain %q, got:\n%s", unwanted, got)
			}
			return ctx, nil
		})

		sc.Step(`^本地保存的 project id 应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			entry, err := scenarioStore(st).Current()
			if err != nil {
				return ctx, fmt.Errorf("no project stored: %v", err)
			}
			if entry.ID != want {
				return ctx, fmt.Errorf("stored project id = %q, want %q", entry.ID, want)
			}
			return ctx, nil
		})

		sc.Step(`^本地没有 project$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if _, err := scenarioStore(st).Current(); err == nil {
				return ctx, fmt.Errorf("a project was stored but should not have been")
			}
			return ctx, nil
		})

		sc.Step(`^本地没有 project (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if _, err := scenarioStore(st).Entry(name); err == nil {
				return ctx, fmt.Errorf("the project %q is stored but should not have been", name)
			}
			return ctx, nil
		})

		sc.Step(`^本地还有 project (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if _, err := scenarioStore(st).Entry(name); err != nil {
				return ctx, fmt.Errorf("the project %q should still be here: %v", name, err)
			}
			return ctx, nil
		})

		sc.Step(`^当前 project 应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			name, err := scenarioStore(st).CurrentName()
			if err != nil {
				return ctx, fmt.Errorf("there is no current project: %v", err)
			}
			if name != want {
				return ctx, fmt.Errorf("the current project is %q, want %q", name, want)
			}
			return ctx, nil
		})

		sc.Step(`^我记下当前 project id$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			entry, err := scenarioStore(st).Current()
			if err != nil {
				return ctx, err
			}
			st.mu.Lock()
			st.notedID = entry.ID
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^本地保存的 project id 应该还是记下的那个$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			entry, err := scenarioStore(st).Current()
			if err != nil {
				return ctx, err
			}
			st.mu.Lock()
			noted := st.notedID
			st.mu.Unlock()
			if entry.ID != noted {
				return ctx, fmt.Errorf("the project id is %q, want %q", entry.ID, noted)
			}
			return ctx, nil
		})

		sc.Step(`^我记下当前 project 的私钥$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			key, err := scenarioStore(st).LoadKey(currentProjectName(st))
			if err != nil {
				return ctx, err
			}
			st.mu.Lock()
			st.notedKey = key.PrivateKey
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^本地保存的 project id 应该以 (.*) 开头$`, func(ctx context.Context, prefix string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			entry, err := scenarioStore(st).Current()
			if err != nil {
				return ctx, fmt.Errorf("no project stored: %v", err)
			}
			if !strings.HasPrefix(entry.ID, prefix) {
				return ctx, fmt.Errorf("stored project id = %q, want it to start with %q", entry.ID, prefix)
			}
			return ctx, nil
		})

		sc.Step(`^网关收到的 SNI 应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := gw.lastSNI(); got != want {
				return ctx, fmt.Errorf("gateway SNI = %q, want %q", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^网关收到的请求应该包含 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := gw.lastRequest(); !strings.Contains(got, want) {
				return ctx, fmt.Errorf("gateway request = %q, want it to contain %q", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^网关收到的请求不应该包含 (.*)$`, func(ctx context.Context, unwanted string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := gw.lastRequest(); strings.Contains(got, unwanted) {
				return ctx, fmt.Errorf("gateway request = %q, want it not to contain %q", got, unwanted)
			}
			return ctx, nil
		})

		sc.Step(`^网关收到的客户端证书应该是 (.*)$`, func(ctx context.Context, want string) (context.Context, error) {
			ctx, _ = ensureState(ctx, t)
			if got := gw.lastClientCN(); got != want {
				return ctx, fmt.Errorf("gateway saw client certificate %q, want %q", got, want)
			}
			return ctx, nil
		})

		sc.Step(`^我创建了超卖比是 ([0-9.]+) 的机群 (.*)$`, func(ctx context.Context, ratio, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A machine is full at this many times its own size: the
			// fleet's line between "there is room" and "it is full".
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt fleet create "+name+" --oversubscription-ratio "+ratio, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()

			if err := ensureMachine(st, name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我创建了空机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// A pool with no machine in it: the fleet is created, but
			// nothing is serving it yet.
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt fleet create "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^重复接入机群 (.*) 还是同一台机器$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The first join registers the machine.
			runCLI(ctx, st, "tnt fleet connect --fleet "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			first := st.stdout.String()
			st.stdout.Reset()
			st.stderr.Reset()
			st.mu.Unlock()

			// The second join is the same machine: the platform knows it
			// by the fleet and the host name, so it is the same node
			// coming back, not a second one.
			runCLI(ctx, st, "tnt fleet connect --fleet "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			second := st.stdout.String()
			st.mu.Unlock()

			firstID := nodeIDFrom(first)
			secondID := nodeIDFrom(second)
			if firstID == "" || secondID == "" {
				return ctx, fmt.Errorf("the join did not report a node id:\n%s\n%s", first, second)
			}
			if firstID != secondID {
				return ctx, fmt.Errorf("the second join made a different node: %q then %q", firstID, secondID)
			}
			return ctx, nil
		})

		sc.Step(`^我给机群 (.*) 加一台机器$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			if err := ensureMachine(st, name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我把机器移出机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The machine leaves the pool: the platform forgets the node.
			if err := removeMachine(st, name); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我给机群 (.*) 加两台机器$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// Two machines in the pool, so the platform has to choose.
			if err := addMachine(st, name, "machine-a"); err != nil {
				return ctx, err
			}
			if err := addMachine(st, name, "machine-b"); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我把机群 (.*) 里的机器 (.*) 标记为掉线$`, func(ctx context.Context, name, host string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The connection is gone: the node keeps its identity, but
			// the platform does not put new work on it.
			if err := markNodeLost(st, name, host); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^两台机器上的沙箱数一样$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			counts, err := boxesPerMachine(st)
			if err != nil {
				return ctx, err
			}
			if len(counts) != 2 {
				return ctx, fmt.Errorf("the pool has %d machine(s), want 2", len(counts))
			}
			if counts[0] != counts[1] {
				return ctx, fmt.Errorf("the machines carry %d and %d boxes — the work is not spread", counts[0], counts[1])
			}
			return ctx, nil
		})

		sc.Step(`^沙箱没有落在掉线的机器上$`, func(ctx context.Context) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()

			var name, host string
			err = db.QueryRow(
				`SELECT b.name, n.host FROM boxes b
				 JOIN nodes n ON n.id = b.node_id
				 WHERE n.state = 'lost'`,
			).Scan(&name, &host)
			if err == sql.ErrNoRows {
				return ctx, nil
			}
			if err != nil {
				return ctx, fmt.Errorf("look at the boxes: %v", err)
			}
			return ctx, fmt.Errorf("box %q was placed on the lost machine %q", name, host)
		})

		sc.Step(`^我把机器接入机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			// The output would pollute the assertions that follow.
			if st.blockFeature() {
				if err := ensureHelperSystem(ctx, st, t, gw, gwTLS); err != nil {
					return ctx, err
				}
				runCLIWithProject(ctx, st, "tnt fleet connect --fleet "+name, apiURL, gw, gwTLS, true, true, "system")
				return ctx, nil
			}
			st.mu.Lock()
			st.discard = true
			st.mu.Unlock()
			runCLI(ctx, st, "tnt fleet connect --fleet "+name, apiURL, gw, gwTLS)
			st.mu.Lock()
			st.discard = false
			st.mu.Unlock()
			return ctx, nil
		})

		sc.Step(`^本地记下了机群 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			raw, err := os.ReadFile(filepath.Join(st.credDir, "node.json"))
			if err != nil {
				return ctx, fmt.Errorf("read the node file: %v", err)
			}
			var cfg struct {
				Fleet string `json:"fleet"`
			}
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return ctx, fmt.Errorf("parse the node file: %v", err)
			}
			if cfg.Fleet != name {
				return ctx, fmt.Errorf("the node file says fleet %q, want %q", cfg.Fleet, name)
			}
			return ctx, nil
		})

		sc.Step(`^机群 (.*) 里的节点状态应该是 (.*)$`, func(ctx context.Context, name, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The platform marks the node lost a moment after the
			// connection goes, so the state is polled for a little while
			// rather than read once.
			deadline := time.Now().Add(3 * time.Second)
			var last string
			for time.Now().Before(deadline) {
				last = nodeState(st, name)
				if last == want {
					return ctx, nil
				}
				time.Sleep(20 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the node of fleet %q is %q, want %q", name, last, want)
		})

		sc.Step(`^沙箱 (.*) 的状态应该是 (.*)$`, func(ctx context.Context, name, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)

			// The machine says what state a box is in, and the platform
			// writes it down when the frame arrives: the state is
			// polled for a little while rather than read once.
			deadline := time.Now().Add(3 * time.Second)
			var last string
			for time.Now().Before(deadline) {
				last = boxState(st, name)
				if last == want {
					return ctx, nil
				}
				time.Sleep(20 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the box %q is %q, want %q", name, last, want)
		})

		sc.Step(`^系统 project 发布了公开块 (.*)$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			acting := currentProjectName(st)
			if projectSystem(st, acting) {
				// The acting project is already a system project: it
				// publishes the block itself.
				runCLIWithProject(ctx, st, "tnt block create "+name, apiURL, gw, gwTLS, true, true, "")
				runCLIWithProject(ctx, st, "tnt block public "+name, apiURL, gw, gwTLS, true, true, "")
				return ctx, nil
			}
			if err := ensureHelperSystem(ctx, st, t, gw, gwTLS); err != nil {
				return ctx, err
			}
			runCLIWithProject(ctx, st, "tnt block create "+name, apiURL, gw, gwTLS, true, true, "system")
			runCLIWithProject(ctx, st, "tnt block public "+name, apiURL, gw, gwTLS, true, true, "system")
			return ctx, nil
		})

		sc.Step(`^我记下块 (.*) 的 id$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()
			var id string
			if err := db.QueryRow(`SELECT id FROM blocks WHERE name = ? ORDER BY created_at DESC LIMIT 1`, name).Scan(&id); err != nil {
				return ctx, fmt.Errorf("there is no block named %s", name)
			}
			st.mu.Lock()
			st.notedBlockID = id
			st.mu.Unlock()
			return ctx, nil
		})

		// 杀掉某个挂载点的后台 daemon（SIGKILL），让场景可以验证
		// `tnt block umount --force` 能把机器和块都收干净。
		sc.Step(`^我杀掉 "(.*)" 的挂载 daemon$`, func(ctx context.Context, mountpoint string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			abs, err := filepath.Abs(strings.ReplaceAll(mountpoint, "<dir>", st.credDir))
			if err != nil {
				return ctx, err
			}
			if _, err := killMountDaemon(abs); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^块 (.*) 的状态应该是 (.*)$`, func(ctx context.Context, name, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			deadline := time.Now().Add(3 * time.Second)
			var last string
			for time.Now().Before(deadline) {
				last = blockState(st, name)
				if last == want {
					return ctx, nil
				}
				time.Sleep(20 * time.Millisecond)
			}
			return ctx, fmt.Errorf("the block %q is %q, want %q", name, last, want)
		})

		// Export and import scenarios use small raw fixtures instead of a
		// mounted filesystem. The fixture has the filesystem magic and a
		// marker page, so an import followed by an export can be compared
		// byte for byte without being a real ext4/xfs filesystem.
		sc.Step(`^我有一个大小为 (\S+) 的 (ext4|xfs) 镜像 "(.*)"，写着 "(.*)"$`, func(ctx context.Context, sizeText, fs, path, marker string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			size, err := featureBlockSize(sizeText)
			if err != nil {
				return ctx, fmt.Errorf("size %q: %v", sizeText, err)
			}
			path = strings.ReplaceAll(path, "<dir>", st.credDir)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return ctx, err
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return ctx, err
			}
			fail := func(err error) (context.Context, error) {
				f.Close()
				return ctx, err
			}
			if err := f.Truncate(size); err != nil {
				return fail(err)
			}
			switch fs {
			case "ext4":
				if _, err := f.WriteAt([]byte{0x53, 0xef}, 1024+0x38); err != nil {
					return fail(err)
				}
			case "xfs":
				if _, err := f.WriteAt([]byte("XFSB"), 0); err != nil {
					return fail(err)
				}
			default:
				return fail(fmt.Errorf("unsupported fixture filesystem %q", fs))
			}
			if marker != "" {
				if int64(8192+len(marker)) > size {
					return fail(fmt.Errorf("fixture marker does not fit in %s", sizeText))
				}
				if _, err := f.WriteAt([]byte(marker), 8192); err != nil {
					return fail(err)
				}
			}
			if err := f.Close(); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^我有一个大小为 (\S+) 的文件 "(.*)"，内容是 "(.*)"$`, func(ctx context.Context, sizeText, path, content string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			size, err := featureFileSize(sizeText)
			if err != nil {
				return ctx, fmt.Errorf("size %q: %v", sizeText, err)
			}
			if int64(len(content)) > size {
				return ctx, fmt.Errorf("file content does not fit in %s", sizeText)
			}
			path = strings.ReplaceAll(path, "<dir>", st.credDir)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return ctx, err
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return ctx, err
			}
			if err := f.Truncate(size); err != nil {
				f.Close()
				return ctx, err
			}
			if _, err := f.WriteAt([]byte(content), 0); err != nil {
				f.Close()
				return ctx, err
			}
			if err := f.Close(); err != nil {
				return ctx, err
			}
			return ctx, nil
		})

		sc.Step(`^文件 "(.*)" 的大小应该是 (\d+) 字节$`, func(ctx context.Context, path, wantText string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			path = strings.ReplaceAll(path, "<dir>", st.credDir)
			want, err := strconv.ParseInt(wantText, 10, 64)
			if err != nil {
				return ctx, err
			}
			info, err := os.Stat(path)
			if err != nil {
				return ctx, err
			}
			if info.Size() != want {
				return ctx, fmt.Errorf("file %s is %d bytes, want %d", path, info.Size(), want)
			}
			return ctx, nil
		})

		sc.Step(`^文件 "(.*)" 和 "(.*)" 应该完全相同$`, func(ctx context.Context, left, right string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			left = strings.ReplaceAll(left, "<dir>", st.credDir)
			right = strings.ReplaceAll(right, "<dir>", st.credDir)
			a, err := os.ReadFile(left)
			if err != nil {
				return ctx, err
			}
			b, err := os.ReadFile(right)
			if err != nil {
				return ctx, err
			}
			if !bytes.Equal(a, b) {
				if len(a) != len(b) {
					return ctx, fmt.Errorf("files differ: %s is %d bytes, %s is %d bytes", left, len(a), right, len(b))
				}
				for i := range a {
					if a[i] != b[i] {
						return ctx, fmt.Errorf("files differ at byte %d: %s has 0x%02x, %s has 0x%02x", i, left, a[i], right, b[i])
					}
				}
			}
			return ctx, nil
		})

		sc.Step(`^沙箱 (.*) 不存在$`, func(ctx context.Context, name string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			db, err := platformDB(st.statePath)
			if err != nil {
				return ctx, err
			}
			defer db.Close()
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM boxes WHERE name = ?`, name).Scan(&n); err != nil {
				return ctx, err
			}
			if n > 0 {
				return ctx, fmt.Errorf("box %q exists, want it not to", name)
			}
			return ctx, nil
		})

		sc.Step(`^我有 root$`, func(ctx context.Context) (context.Context, error) {
			if runtime.GOOS != "linux" || os.Geteuid() != 0 {
				return ctx, fmt.Errorf("this scenario needs Linux and root")
			}
			return ctx, nil
		})
		sc.Step(`^服务 (.*) 的单元文件应该包含 (.*)$`, func(ctx context.Context, name, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			raw, err := os.ReadFile(filepath.Join(st.credDir, "services", name+".service"))
			if err != nil {
				return ctx, fmt.Errorf("read the unit file: %v", err)
			}
			if !strings.Contains(string(raw), want) {
				return ctx, fmt.Errorf("the unit file does not carry %q:\n%s", want, raw)
			}
			return ctx, nil
		})
		sc.Step(`^服务 (.*) 的配置文件应该包含 (.*)$`, func(ctx context.Context, name, want string) (context.Context, error) {
			ctx, st := ensureState(ctx, t)
			raw, err := os.ReadFile(filepath.Join(st.credDir, "services", name+".yaml"))
			if err != nil {
				return ctx, fmt.Errorf("read the service configuration: %v", err)
			}
			if !strings.Contains(string(raw), want) {
				return ctx, fmt.Errorf("the service configuration does not carry %q:\n%s", want, raw)
			}
			return ctx, nil
		})
	}
}

// nodeState returns the state of the node serving the named fleet.
//
// It reads the database the way an system project would: the platform
// owns it, and the node's state is in there.
func nodeState(st *scenarioState, fleet string) string {
	db, err := platformDB(st.statePath)
	if err != nil {
		return ""
	}
	defer db.Close()

	var state string
	err = db.QueryRow(
		`SELECT n.state FROM nodes n
		 JOIN fleets f ON f.id = n.fleet_id
		 WHERE f.name = ?`, fleet,
	).Scan(&state)
	if err != nil {
		return ""
	}
	return state
}

// boxState returns the state of the named box.
//
// It reads the database the way an system project would: the platform
// owns it, and the box's state is in there.
func boxState(st *scenarioState, name string) string {
	db, err := platformDB(st.statePath)
	if err != nil {
		return ""
	}
	defer db.Close()

	var state string
	if err := db.QueryRow(`SELECT state FROM boxes WHERE name = ?`, name).Scan(&state); err != nil {
		return ""
	}
	return state
}

// blockState returns the state of the block with that name.
func blockState(st *scenarioState, name string) string {
	db, err := platformDB(st.statePath)
	if err != nil {
		return ""
	}
	defer db.Close()
	var state string
	if err := db.QueryRow(`SELECT state FROM blocks WHERE name = ? ORDER BY created_at DESC LIMIT 1`, name).Scan(&state); err != nil {
		return ""
	}
	return state
}

// killMountDaemon kills the background mount daemon of a mountpoint with
// SIGKILL, so that a scenario can leave the machine in the state a forced
// unmount has to clean up. It returns the pid it killed.
func killMountDaemon(abs string) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, fmt.Errorf("read /proc: %w", err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil {
			continue
		}
		env := map[string]string{}
		for _, kv := range strings.Split(string(raw), "\x00") {
			if i := strings.IndexByte(kv, '='); i > 0 {
				env[kv[:i]] = kv[i+1:]
			}
		}
		if env[blockwriter.DaemonChildEnv] != "1" || env[blockwriter.DaemonMountEnv] != abs {
			continue
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			return 0, fmt.Errorf("find the mount daemon %d: %w", pid, err)
		}
		if err := proc.Kill(); err != nil {
			return 0, fmt.Errorf("kill the mount daemon %d: %w", pid, err)
		}
		return pid, nil
	}
	return 0, fmt.Errorf("no mount daemon for %s", abs)
}

// startBackground starts a command that does not stop by itself — a
// port-forward and the like — and waits for its first line of output.
//
// The command lives until the scenario stops it. The project it speaks
// for is named here, and not read from the state later: the command runs
// in another goroutine, and what it says for must be settled before it
// starts.
func startBackground(ctx context.Context, st *scenarioState, cmd, apiURL string, gw *fakeGateway, gwTLS *tls.Config, project string) (context.Context, error) {
	runCtx, cancel := context.WithCancel(ctx)

	st.mu.Lock()
	st.stop = cancel
	// The command may print nothing of its own — the buffer can
	// already hold the banner of something else — so what is
	// waited for is *new* output, not any output.
	before := st.stdout.Len()
	st.running = true
	st.mu.Unlock()

	// The machine's own half of a box: the stand-in the node
	// runs its boxes in. It is made here, so the scenario can
	// ask it what it knows about a box's network.
	if strings.Contains(cmd, "fleet node") && strings.Contains(cmd, "--sandbox stub") {
		st.mu.Lock()
		st.sandbox = sandbox.NewStub()
		st.mu.Unlock()
	}

	go func() {
		code := runCLIAs(runCtx, st, cmd, apiURL, gw, gwTLS, project)
		st.mu.Lock()
		st.running = false
		if !st.done {
			st.exitCode = code
			st.done = true
		}
		st.mu.Unlock()
	}()

	// A block mount formats and mounts its disk before it prints its
	// first line; formatting a bigger disk can take a few seconds on a
	// busy machine.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		st.mu.Lock()
		grown := st.stdout.Len() > before
		running := st.running
		st.mu.Unlock()
		if grown || !running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ctx, nil
}

// runCLI runs one command against the scenario's platform server.
//
// The CLI is pointed at the server with --endpoint, so the request really
// goes over HTTP. A scenario can ask for the fake API instead, which is
// how the client's side of the contract is pinned down.
func runCLI(ctx context.Context, st *scenarioState, cmd string, apiURL string, gw *fakeGateway, gwTLS *tls.Config) int {
	return runCLIWith(ctx, st, cmd, apiURL, gw, gwTLS, true, false)
}

// runCLIAs runs one command as a named project.
//
// The project is settled before the command starts: a command that runs
// in another goroutine must not read it from the state later.
func runCLIAs(ctx context.Context, st *scenarioState, cmd, apiURL string, gw *fakeGateway, gwTLS *tls.Config, project string) int {
	return runCLIWithProject(ctx, st, cmd, apiURL, gw, gwTLS, true, false, project)
}

// runCLINode runs a command whose output is thrown away.
//
// The node daemon runs for the rest of the scenario and says something
// when it starts; that must not land in the buffers the assertions read.
func runCLINode(ctx context.Context, st *scenarioState, cmd string, apiURL string, gw *fakeGateway, gwTLS *tls.Config) int {
	return runCLIWith(ctx, st, cmd, apiURL, gw, gwTLS, true, true)
}

// runCLIWith is the shared body of the two runners above.
func runCLIWith(ctx context.Context, st *scenarioState, cmd string, apiURL string, gw *fakeGateway, gwTLS *tls.Config, useEndpoint bool, quiet bool) int {
	return runCLIWithProject(ctx, st, cmd, apiURL, gw, gwTLS, useEndpoint, quiet, "")
}

// runCLIWithProject is the shared body, for a command that speaks for a
// named project. An empty project means the current one.
func runCLIWithProject(ctx context.Context, st *scenarioState, cmd string, apiURL string, gw *fakeGateway, gwTLS *tls.Config, useEndpoint bool, quiet bool, project string) int {
	// A scenario may name a file in its own directory: the placeholders
	// are filled in here, so the feature file does not have to know where
	// the harness put things.
	cmd = strings.ReplaceAll(cmd, "<dir>", st.credDir)
	cmd = strings.ReplaceAll(cmd, "<state>", st.statePath)
	cmd = strings.ReplaceAll(cmd, "<其他状态>", st.otherStateDSN)
	cmd = strings.ReplaceAll(cmd, "<平台地址>", apiURL)

	fields := strings.Fields(cmd)
	if len(fields) > 0 && fields[0] == "tnt" {
		fields = fields[1:]
	}

	st.mu.Lock()
	stdin := st.stdin
	endpoint := st.endpoint
	fakeGateway := st.fakeGateway
	gatewayAddr := st.gatewayAddr
	boxes := st.sandbox
	st.mu.Unlock()

	if endpoint == "" {
		endpoint = apiURL
	}

	env := &cli.Env{
		Output:   "text",
		Store:    scenarioStore(st),
		StateDSN: st.statePath,
		// The project the command speaks for. Empty means the current
		// one, which is what most scenarios want.
		Project: project,
		// The service files live in the scenario's own directory, so a
		// scenario never touches the real machine's services.
		ServiceDir: filepath.Join(st.credDir, "services"),
		// The node file lives in the scenario's own directory too, so a
		// scenario never touches the real machine's node.
		NodePath: filepath.Join(st.credDir, "node.json"),
		// The machine's own half of a box. The stand-in is made by the
		// step that starts the node, and the scenario holds on to it.
		Sandbox: boxes,
		Stdin:   strings.NewReader(stdin),
		Stdout:  &lockedWriter{st: st, to: "stdout"},
		Stderr:  &lockedWriter{st: st, to: "stderr"},
	}
	if term := st.scenarioTerminal(); term != nil {
		// The command is at a keyboard: its input is a terminal, and
		// the command can tell that it has one.
		env.Stdin = term.slave
	}
	if quiet {
		env.Stdout = io.Discard
		env.Stderr = io.Discard
	}

	if useEndpoint {
		// The CLI talks to the platform over HTTP. The scenario names the
		// platform through the environment, the way an embedded client
		// would; the command line itself only names it at login.
		env.Endpoint = endpoint
	}

	if fakeGateway {
		env.Dialer = &gateway.Dialer{Addr: gw.addr, TLSConfig: gwTLS}
	} else if gatewayAddr != "" {
		// The scenario started a real gateway, so the tunnel goes
		// through it — over TLS, with the certificate the platform
		// issued.
		env.Gateway = gatewayAddr
	}

	code := cli.Run(ctx, fields, env)
	if code == 0 && !st.blockFeature() && len(fields) >= 3 &&
		fields[0] == "project" && fields[1] == "create" {
		db, err := platformDB(st.statePath)
		if err == nil {
			var id string
			if err := db.QueryRow(`SELECT id FROM projects WHERE name = ? ORDER BY created_at DESC LIMIT 1`, fields[2]).Scan(&id); err == nil && id != "" {
				_ = seedRootfsBlock(st, id)
			}
			db.Close()
		}
	}
	return code
}

// nodeIDFrom reads the node id out of the join's output.
func nodeIDFrom(out string) string {
	const marker = "node "
	i := strings.Index(out, marker)
	if i < 0 {
		return ""
	}
	rest := out[i+len(marker):]
	if j := strings.IndexAny(rest, " \t\r\n"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// addressAfter reads the address a command printed after a marker.
//
// The server and the gateway print the address they are listening on, and
// the port may have been left to the operating system — so it has to be
// read back rather than assumed.
func addressAfter(out, marker string) string {
	i := strings.Index(out, marker)
	if i < 0 {
		return ""
	}
	addr := out[i+len(marker):]
	if nl := strings.IndexAny(addr, "\r\n"); nl >= 0 {
		addr = addr[:nl]
	}
	return strings.TrimSpace(addr)
}

// boxesPerMachine counts the boxes on every machine of the pool.
func boxesPerMachine(st *scenarioState) ([]int, error) {
	db, err := platformDB(st.statePath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(
		`SELECT node_id, COUNT(*) FROM boxes WHERE node_id IS NOT NULL GROUP BY node_id`)
	if err != nil {
		return nil, fmt.Errorf("look at the boxes: %v", err)
	}
	defer rows.Close()

	counts := map[string]int{}
	for rows.Next() {
		var node string
		var count int
		if err := rows.Scan(&node, &count); err != nil {
			return nil, fmt.Errorf("look at the boxes: %v", err)
		}
		counts[node] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]int, 0, len(counts))
	for _, c := range counts {
		out = append(out, c)
	}
	sort.Ints(out)
	return out, nil
}

// unescapeNewlines turns the literal "\n" in a feature file into a real
// newline, so a step can carry a multi-line HTTP request.
func unescapeNewlines(s string) string {
	return strings.ReplaceAll(s, `\n`, "\n")
}

// lockedWriter serialises writes into the scenario buffers, because
// port-forward writes from several goroutines.
type lockedWriter struct {
	st *scenarioState
	to string
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.st.mu.Lock()
	defer w.st.mu.Unlock()
	if w.st.discard {
		return len(p), nil
	}
	if w.to == "stderr" {
		w.st.stderr.Write(p)
	} else {
		w.st.stdout.Write(p)
	}
	return len(p), nil
}
