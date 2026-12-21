// Package platform serves the TNTHub platform API.
//
// The real platform does not exist yet — https://tnthub.com/api/v1/ answers
// 404 for every path. This package is a stand-in for it: a local HTTP
// server that speaks the same API, so the CLI can be exercised over real
// HTTP instead of against a hand-written fake.
//
// The data lives in a MySQL-compatible database (TiDB) named by the
// server configuration's state DSN. The client never opens that database.
// It talks to this server over HTTP.
//
// The endpoints are:
//
//	POST   /api/v1/projects           register a project (a public key)
//	GET    /api/v1/projects/current   the project behind the signature
//	POST   /api/v1/projects/{id}/key  replace a project's key
//	DELETE /api/v1/projects/{id}      delete a project
//	POST   /api/v1/projects/{id}/certificates  trade the project for a certificate
//	DELETE /api/v1/projects/{id}/certificates  revoke the certificates it holds
//	GET    /api/v1/boxes              the boxes you own
//	POST   /api/v1/boxes             create a box
//	POST   /api/v1/boxes/{name}/publishes   open a way into a port
//	GET    /api/v1/boxes/{name}/events      what happened to the box
//	GET    /api/v1/fleets/...         fleets, their members and nodes
//
// The /api/v1 prefix is optional, so both
//
//	--endpoint http://127.0.0.1:8080
//	--endpoint http://127.0.0.1:8080/api/v1
//
// work.
//
// ⚠️ The paths are provisional, for the same reason they are provisional in
// the client: the platform API has not been finalised. They are collected
// in this one file so there is exactly one place to change when it lands.
package platform

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/store"
)

// APIPrefix is the path prefix the production endpoint lives under.
const APIPrefix = "/api/v1"

// LoopbackAddr is a loopback listen address with a port the operating
// system picks. Tests use it to start a platform server on a free port.
const LoopbackAddr = "127.0.0.1:0"

// How many events the platform answers with.
//
// Ten is the default: enough to see what happened to a box. A hundred is
// the most it will answer with — the events of a box that has been up and
// down a thousand times are not worth reading all at once.
const (
	defaultEventLimit = 10
	maxEventLimit     = 100
)

// Server serves the platform API over HTTP.
type Server struct {
	// store holds the users and the boxes.
	store *store.Store
	// logger receives the request log. nil means no logging.
	logger *log.Logger

	// pkiMu guards authority, which is created on first use: a server
	// that never issues a certificate never touches the disk for one.
	pkiMu     sync.Mutex
	authority *pki.Authority

	// hub holds the node control connections.
	hub *NodeHub

	// keeper puts the boxes nobody is using to sleep.
	//
	// It is the platform that decides: it knows which boxes have
	// connections and what has happened to them.
	keeper *BoxKeeper

	// reconciler takes back the boxes of machines that are gone, and
	// puts the boxes that were waiting for capacity on machines that
	// have room.
	reconciler *Reconciler

	// blocks is the block metadata store in the same database.
	blocks *blockstore.MySQL
	// objects is the object store the platform signs URLs for; nil when
	// no repository is configured.
	objects    blockstore.ObjectStore
	repository string
	// blockGCMu makes sweepBlocks single-flight within this server: a
	// sweep that runs while another one is active gives up instead of
	// overlapping or queuing behind it.
	blockGCMu sync.Mutex
	// blockGCListedAt is when the sweeper last listed block objects.
	blockGCListedAt time.Time
	// blockGCLiveKeys is the live key count observed by the previous GC
	// scan, used as the next scan's Bloom filter capacity estimate.
	blockGCLiveKeys uint

	// quotas are the limits on what ordinary projects may create.
	quotas Quotas
}

// Quotas limits what ordinary projects may create on the server.
//
// The system project is exempt from every limit, and zero means no
// limit.
type Quotas struct {
	// MaxProjects is the most ordinary projects the server may hold.
	MaxProjects int
	// MaxBlocksPerProject is the most blocks one project may own.
	MaxBlocksPerProject int
	// MaxBlockSizeBytes is the largest size a block may be created or
	// resized to.
	MaxBlockSizeBytes int64
}

// SetQuotas applies the server's project and block limits.
func (s *Server) SetQuotas(q Quotas) {
	s.quotas = q
	s.store.SetMaxProjects(q.MaxProjects)
	if s.blocks != nil {
		s.blocks.SetQuotas(q.MaxBlocksPerProject, q.MaxBlockSizeBytes)
	}
}

// SetGatewayAddr records where the gateway listens.
//
// The machines are told: the platform knows where its data plane is, and
// a machine does not have to be told the address of the API it is already
// talking to.
func (s *Server) SetGatewayAddr(addr string) {
	s.hub.SetGatewayAddr(addr)
}

// NewServer returns a server backed by a local store.
func NewServer(store *store.Store) *Server {
	s := &Server{store: store}
	blocks, err := blockstore.Open(store.DSN())
	if err == nil {
		s.blocks = blocks
	}
	s.hub = NewNodeHub(store)
	if s.blocks != nil {
		s.hub.blocks = s.blocks
	}
	s.keeper = NewBoxKeeper(store, s.hub)
	s.reconciler = NewReconciler(store, s.hub)

	// The gateway asks the platform to wake a box, and this is the key
	// that says the request is the gateway's. It lives in the database
	// the two processes share, so nothing has to be configured twice.
	// The wake endpoint answers 503 if the key could not be written.
	_, _ = store.EnsureInternalKey(internalWakeKey)
	return s
}

// pki returns the platform's certificate authority, creating it on first
// use.
//
// It lives next to the database, so the platform and the gateway — two
// processes serving the same state — use the same root.
func (s *Server) pki() (*pki.Authority, error) {
	s.pkiMu.Lock()
	defer s.pkiMu.Unlock()

	if s.authority != nil {
		return s.authority, nil
	}
	authority, err := pki.Load(pki.DefaultDir())
	if err != nil {
		return nil, err
	}
	s.authority = authority
	return authority, nil
}

// NewLocalServer returns a server backed by the database named by dsn.
//
// The block repository is configured by the caller with
// SetBlockRepository — `tnt server` reads it from its configuration file.
// The CLI client never calls this: it always talks to a platform server
// over HTTP.
func NewLocalServer(dsn string) *Server {
	return NewServer(store.NewStore(dsn))
}

// SetLogger sends the request log to w.
//
// Every request gets a line: the method, the path, the status, how long it
// took, who was asking and the request id. The request id is the same one
// the client prints, so a failure can be traced from one side to the
// other.
//
// Passing nil turns the logging off.
func (s *Server) SetLogger(w io.Writer) {
	// The node control channel logs to the same place: it is part of the
	// platform, and a machine connecting is as much a request as an API
	// call.
	s.hub.SetLogger(w)
	s.keeper.SetLogger(w)
	s.reconciler.SetLogger(w)

	if w == nil {
		s.logger = nil
		return
	}
	s.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// Start runs the platform's background work until the context is done.
//
// It is separate from Serve so that a caller serving the API itself — a
// test, or a platform inside somebody else's process — can start the work
// too.
func (s *Server) Start(ctx context.Context) {
	go s.keeper.Run(ctx)
	go s.reconciler.Run(ctx)
	go s.runBlockSweeper(ctx)
}

// Handler returns the HTTP handler.
//
// The store is read fresh on every request, so a server and a `tnt` process
// running at the same time see each other's writes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.route)
	return s.logRequests(mux)
}

// ctxKey is the type of the context keys the server uses.
type ctxKey int

const (
	// ctxKeyAccess carries the access log record of the request in flight.
	ctxKeyAccess ctxKey = iota
	// ctxKeyRequestID carries the request id.
	ctxKeyRequestID
)

// accessLog is what the log line is built from.
//
// The handlers fill it in as they learn things — who is asking, what went
// wrong — and the wrapper writes the line once the request is done.
type accessLog struct {
	http.ResponseWriter

	status  int
	bytes   int
	user    string
	errCode string
}

// Write records the response size.
func (a *accessLog) Write(p []byte) (int, error) {
	n, err := a.ResponseWriter.Write(p)
	a.bytes += n
	return n, err
}

// WriteHeader records the status code.
//
// Without this the log would say 200 for everything — the default status
// is 200, and the handler's own WriteHeader would go straight past.
func (a *accessLog) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

// Hijack lets the WebSocket upgrade take the connection over.
//
// The node control channel is a WebSocket, and a WebSocket is an HTTP
// request that becomes a raw connection — so the log wrapper has to hand
// that ability on.
func (a *accessLog) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := a.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("the response writer cannot be hijacked")
	}
	return h.Hijack()
}

// logRequests wraps a handler with the access log.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.logger == nil {
			next.ServeHTTP(w, r)
			return
		}

		rec := &accessLog{ResponseWriter: w, status: http.StatusOK}
		reqID := requestID()

		ctx := context.WithValue(r.Context(), ctxKeyAccess, rec)
		ctx = context.WithValue(ctx, ctxKeyRequestID, reqID)

		start := time.Now()
		next.ServeHTTP(rec, r.WithContext(ctx))
		elapsed := time.Since(start)

		s.logger.Printf("%s %s %d %s user=%s%s req=%s from=%s",
			r.Method,
			r.URL.RequestURI(),
			rec.status,
			formatDuration(elapsed),
			orDash(rec.user),
			formatErrorCode(rec.errCode),
			reqID,
			r.RemoteAddr,
		)
	})
}

// formatDuration renders a duration in milliseconds.
func formatDuration(d time.Duration) string {
	return fmt.Sprintf("%.3fms", float64(d.Microseconds())/1000)
}

// orDash replaces an empty string with a dash, so the log line stays
// readable in columns.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// formatErrorCode renders the error code, if there was one.
func formatErrorCode(code string) string {
	if code == "" {
		return ""
	}
	return " err=" + code
}

// noteProject records who the request is from.
func noteProject(r *http.Request, project store.Project) {
	if rec, ok := r.Context().Value(ctxKeyAccess).(*accessLog); ok {
		rec.user = project.Name
	}
}

// noteProjectName records the name of a project that is not signed for
// yet — the one being created.
func noteProjectName(r *http.Request, name string) {
	if rec, ok := r.Context().Value(ctxKeyAccess).(*accessLog); ok {
		rec.user = name
	}
}

// noteError records why the request failed.
func noteError(r *http.Request, code string) {
	if rec, ok := r.Context().Value(ctxKeyAccess).(*accessLog); ok {
		rec.errCode = code
	}
}

// requestIDOf returns the request id of the request in flight.
func requestIDOf(r *http.Request) string {
	if id, ok := r.Context().Value(ctxKeyRequestID).(string); ok {
		return id
	}
	return ""
}

// route dispatches a request to the right handler.
func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	// The prefix is optional — the server is a drop-in for the production
	// endpoint, but a shorter one is easier to type.
	path = strings.TrimPrefix(path, APIPrefix)

	switch {
	case path == "/healthz":
		s.health(w, r)
	case path == "/internal/wake" && r.Method == http.MethodPost:
		s.wake(w, r)
	case path == "/projects" && r.Method == http.MethodPost:
		s.createProject(w, r)
	case path == "/projects/current" && r.Method == http.MethodGet:
		s.currentProject(w, r)
	case strings.HasPrefix(path, "/projects/"):
		s.routeProject(w, r, strings.TrimPrefix(path, "/projects/"))
	case path == "/boxes" && r.Method == http.MethodGet:
		s.listBoxes(w, r)
	case path == "/boxes" && r.Method == http.MethodPost:
		s.createBox(w, r)
	case strings.HasPrefix(path, "/boxes/"):
		s.routeBox(w, r, strings.TrimPrefix(path, "/boxes/"))
	case path == "/blocks" && r.Method == http.MethodGet:
		s.listBlocks(w, r)
	case path == "/blocks" && r.Method == http.MethodPost:
		s.createBlock(w, r)
	case strings.HasPrefix(path, "/blocks/"):
		s.routeBlock(w, r, strings.TrimPrefix(path, "/blocks/"))
	case path == "/fleets" && r.Method == http.MethodGet:
		s.listFleets(w, r)
	case path == "/fleets" && r.Method == http.MethodPost:
		s.createFleet(w, r)
	case strings.HasPrefix(path, "/fleets/"):
		s.routeFleet(w, r, strings.TrimPrefix(path, "/fleets/"))
	case path == "/nodes/connect" && r.Method == http.MethodGet:
		s.hub.ServeHTTP(w, r)
	default:
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
	}
}

// routeBox handles the paths under /boxes.
//
// A publish is a way into a box's port, so the collection lives under the
// box: `/boxes/{id}/publishes`.
//
// The box is named by its id: the client works out which box a person
// meant and sends the id, because an id is the one thing that cannot be
// ambiguous.
func (s *Server) routeBox(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the box id is not valid")
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deleteBox(w, r, id)
	case len(parts) == 2 && parts[1] == "publishes" && r.Method == http.MethodGet:
		s.listPublishes(w, r, id)
	case len(parts) == 2 && parts[1] == "publishes" && r.Method == http.MethodPost:
		s.createPublish(w, r, id)
	case len(parts) == 2 && parts[1] == "events" && r.Method == http.MethodGet:
		s.listBoxEvents(w, r, id)
	case len(parts) == 2 && parts[1] == "connections" && r.Method == http.MethodGet:
		s.listBoxConnections(w, r, id)
	case len(parts) == 2 && parts[1] == "start" && r.Method == http.MethodPost:
		s.startBox(w, r, id)
	case len(parts) == 2 && parts[1] == "stop" && r.Method == http.MethodPost:
		s.stopBox(w, r, id)
	case len(parts) == 3 && parts[1] == "publishes" && r.Method == http.MethodDelete:
		publishID, err := url.PathUnescape(parts[2])
		if err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the publish id is not valid")
			return
		}
		s.deletePublish(w, r, id, publishID)
	default:
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
	}
}

// routeFleet handles the paths under /fleets.
//
// The fleet is named by its id: the client works out which fleet a person
// meant and sends the id.
func (s *Server) routeFleet(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the fleet id is not valid")
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.getFleet(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		s.updateFleet(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deleteFleet(w, r, id)
	case len(parts) == 2 && parts[1] == "members" && r.Method == http.MethodGet:
		s.listMembers(w, r, id)
	case len(parts) == 2 && parts[1] == "members" && r.Method == http.MethodPost:
		s.addMember(w, r, id)
	case len(parts) == 3 && parts[1] == "members" && r.Method == http.MethodDelete:
		account, err := url.PathUnescape(parts[2])
		if err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the account id is not valid")
			return
		}
		s.removeMember(w, r, id, account)
	case len(parts) == 2 && parts[1] == "nodes" && r.Method == http.MethodGet:
		s.listNodes(w, r, id)
	case len(parts) == 2 && parts[1] == "nodes" && r.Method == http.MethodPost:
		s.registerNode(w, r, id)
	case len(parts) == 3 && parts[1] == "nodes" && r.Method == http.MethodDelete:
		nodeID, err := url.PathUnescape(parts[2])
		if err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the machine id is not valid")
			return
		}
		s.removeNode(w, r, id, nodeID)
	default:
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
	}
}

// health answers a liveness check.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(r, w, http.StatusMethodNotAllowed, "method_not_allowed",
			fmt.Sprintf("%s is not allowed on %s", r.Method, r.URL.Path))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// currentProject answers who the signature belongs to.
func (s *Server) currentProject(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)
	writeJSON(w, http.StatusOK, api.Project{
		ID:        project.ID,
		Name:      project.Name,
		PublicKey: project.PublicKey,
		System:    project.System,
	})
}

// createProject registers a project.
//
// No signature is needed: the project does not exist yet. What the client
// sends is a public key, and the platform gives the key an id — derived
// from the key itself, so that the same key always names the same
// project and nobody may claim an id that belongs to another key.
func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req api.ProjectRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the project needs a name")
		return
	}

	backend := store.NewBackend(s.store, "")
	created, err := backend.CreateProject(r.Context(), req.Name, req.PublicKey, "")
	if err != nil {
		writeFault(r, w, err)
		return
	}
	noteProjectName(r, created.Name)
	writeJSON(w, http.StatusCreated, created)
}

// routeProject handles the paths under /projects.
//
// A project owns its key and its certificates, so both live under it:
// `/projects/{id}/key` and `/projects/{id}/certificates`.
func (s *Server) routeProject(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, "the project id is not valid")
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deleteProject(w, r, id)
	case len(parts) == 2 && parts[1] == "key" && r.Method == http.MethodPost:
		s.rotateProjectKey(w, r, id)
	case len(parts) == 2 && parts[1] == "certificates" && r.Method == http.MethodPost:
		s.issueCertificate(w, r, id)
	case len(parts) == 2 && parts[1] == "certificates" && r.Method == http.MethodDelete:
		s.revokeCertificates(w, r, id)
	default:
		writeError(r, w, http.StatusNotFound, "not_found",
			fmt.Sprintf("no such endpoint: %s %s", r.Method, r.URL.Path))
	}
}

// rotateProjectKey replaces a project's key.
//
// The request is signed with the old key, so only its holder may replace
// it. The id stays: it is the project's name in the records, and the boxes
// it owns still belong to it.
func (s *Server) rotateProjectKey(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	if project.ID != id {
		writeError(r, w, http.StatusForbidden, api.CodeInvalidSignature,
			"the request names another project")
		return
	}

	var req api.ProjectRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(r, w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	rotated, err := backend.RotateProjectKey(r.Context(), req.PublicKey)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, rotated)
}

// deleteProject removes a project.
//
// It is refused while the project still holds boxes: they would lose
// their owner.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	if project.ID != id {
		writeError(r, w, http.StatusForbidden, api.CodeInvalidSignature,
			"the request names another project")
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	if err := backend.DeleteProject(r.Context()); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": project.ID})
}

// IssueClient signs a client certificate for the project and records it.
//
// Signing and recording are one step on purpose: a certificate nobody
// recorded cannot be revoked, and revocation is the only way back from a
// certificate that got out.
func (s *Server) IssueClient(projectID string) (*pki.Issued, error) {
	authority, err := s.pki()
	if err != nil {
		return nil, err
	}
	issued, err := authority.IssueClient(projectID, pki.ClientLifetime)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	if err := s.store.RecordCertificate(store.Certificate{
		Serial:    issued.Serial,
		Project:   projectID,
		IssuedAt:  now.UTC().Format(time.RFC3339),
		ExpiresAt: issued.ExpiresAt.UTC().Format(time.RFC3339),
	}); err != nil {
		return nil, err
	}
	return issued, nil
}

// issueCertificate trades the project for a client certificate.
//
// This is the handshake before the handshake: the private key never
// travels to the gateway. The client asks the platform once, gets a
// certificate that says which project it is, and the gateway trusts that
// certificate because the platform signed it — and because this platform
// still has it on the list of certificates it vouches for.
func (s *Server) issueCertificate(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	if project.ID != id {
		writeError(r, w, http.StatusForbidden, api.CodeInvalidSignature,
			"the request names another project")
		return
	}
	noteProject(r, project)

	issued, err := s.IssueClient(project.ID)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	authority, err := s.pki()
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"certificate": string(issued.Certificate),
		"private_key": string(issued.PrivateKey),
		"ca":          string(authority.PEM()),
		"serial":      issued.Serial,
		"expires_at":  issued.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// revokeCertificates revokes every certificate the project still holds.
//
// It is what forgetting a project calls. The certificates themselves stay
// valid until their expiry as far as TLS is concerned, so the gateway asks
// the record — which is why revocation reaches the gateway at all.
func (s *Server) revokeCertificates(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	if project.ID != id {
		writeError(r, w, http.StatusForbidden, api.CodeInvalidSignature,
			"the request names another project")
		return
	}
	noteProject(r, project)

	revoked, err := s.store.RevokeCertificates(project.ID)
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": revoked})
}

// listBoxes answers with the boxes the project owns.
//
// Only the project's own boxes: a project is the unit of isolation, and
// what another project owns is not there.
func (s *Server) listBoxes(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	boxes, err := backend.ListBoxes(r.Context())
	if err != nil {
		writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if boxes == nil {
		boxes = []api.Box{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"boxes": boxes})
}

// visibleForkBlock resolves a fork source by block id or by the name of
// a block the project may see (its own or a public one).
func (s *Server) visibleForkBlock(ctx context.Context, projectID, identity string) (blockstore.Block, error) {
	b, err := s.blocks.Get(ctx, identity)
	if err == nil {
		if b.ProjectID != projectID && !b.Public {
			return blockstore.Block{}, api.NewFault(404, api.CodeBlockNotFound,
				"no block matches %q", identity)
		}
		return b, nil
	}
	if f, ok := api.AsFault(err); !ok || f.Status != 404 {
		return blockstore.Block{}, err
	}
	blocks, err := s.blocks.ListVisible(ctx, projectID)
	if err != nil {
		return blockstore.Block{}, err
	}
	own := []blockstore.Block{}
	public := []blockstore.Block{}
	for _, blk := range blocks {
		if blk.Name != identity {
			continue
		}
		if blk.ProjectID == projectID {
			own = append(own, blk)
		} else if blk.Public {
			public = append(public, blk)
		}
	}
	matches := own
	if len(matches) == 0 {
		matches = public
	}
	if len(matches) == 0 {
		return blockstore.Block{}, api.NewFault(404, api.CodeBlockNotFound,
			"no block matches %q", identity)
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, blk := range matches {
			ids = append(ids, blk.ID)
		}
		return blockstore.Block{}, api.NewFault(409, api.CodeBlockConflict,
			"%q names %d blocks (%s) — use the id", identity, len(ids), strings.Join(ids, ", "))
	}
	return matches[0], nil
}

// createBox creates a box owned by the project.
//
// The request names the box and nothing else: the platform picks the
// fleet, and an ordinary project is not told that fleets exist at all.
func (s *Server) createBox(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	// The request names the box and nothing else. There is no fleet
	// field: the platform picks the fleet, so there is nothing for the
	// client to say. A stray one is ignored rather than refused — the
	// path is provisional and an older client may still send it.
	var body struct {
		Name  string `json:"name"`
		Fleet string `json:"fleet"`
		Block string `json:"block"`
		From  string `json:"from"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
			return
		}
	}
	if strings.TrimSpace(body.Name) == "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the box name is required")
		return
	}
	blockID := strings.TrimSpace(body.Block)
	fromID := strings.TrimSpace(body.From)
	if blockID != "" && fromID != "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "--block and --from cannot be used together")
		return
	}
	if blockID == "" && fromID == "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "one of block or from is required")
		return
	}

	// Resolve the root block before making the box: a request that names
	// a block that cannot be bound leaves no box behind.
	var rootBlock blockstore.Block
	var forkFrom string
	if s.blocks == nil {
		writeError(r, w, http.StatusServiceUnavailable, api.CodeBlockRepository,
			"the block metadata is not available")
		return
	}
	switch {
	case blockID != "":
		b, err := s.blocks.Get(r.Context(), blockID)
		if err != nil {
			writeFault(r, w, err)
			return
		}
		if b.ProjectID != project.ID && !b.Public {
			writeError(r, w, http.StatusNotFound, api.CodeBlockNotFound, fmt.Sprintf("no block matches %q", body.Block))
			return
		}
		if b.Public && b.ProjectID != project.ID {
			writeError(r, w, http.StatusForbidden, api.CodeBlockPublic,
				fmt.Sprintf("public block %q can only be forked", b.Name))
			return
		}
		if b.BoxID != "" {
			boxName := b.BoxName
			if boxName == "" {
				boxName = b.BoxID
			}
			writeError(r, w, http.StatusConflict, api.CodeBlockConflict,
				fmt.Sprintf("block %q is bound to box %s", b.Name, boxName))
			return
		}
		rootBlock = b
	case fromID != "":
		b, err := s.visibleForkBlock(r.Context(), project.ID, fromID)
		if err != nil {
			writeFault(r, w, err)
			return
		}
		forkFrom = b.ID
	}

	backend := store.NewBackend(s.store, project.ID)
	box, err := backend.CreateBox(r.Context(), body.Name)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if stored, found := s.store.BoxByID(box.ID); found && stored.Node != "" {
		s.hub.MarkPending(stored.Node, box.ID)
	}

	if forkFrom != "" {
		forked, err := s.blocks.Fork(r.Context(), project.ID, forkFrom, body.Name)
		if err != nil {
			_, _, _ = backend.DeleteBox(r.Context(), box.ID)
			writeFault(r, w, err)
			return
		}
		rootBlock = forked
	}
	if rootBlock.ID != "" {
		if _, err := s.blocks.Bind(r.Context(), rootBlock.ID, box.ID); err != nil {
			_, _, _ = backend.DeleteBox(r.Context(), box.ID)
			writeFault(r, w, err)
			return
		}
	}

	// A new box is not asleep: it is a machine that has to be running.
	// The machine that carries it is told to boot it, and it says what
	// happened — running, or the reason it could not come up.
	//
	// The root block is claimed when the box starts. If somebody else
	// holds it (a local mount, another writer), the box goes to error
	// and says why; it is still created and bound to its root.
	// A box that has no machine waits for capacity: there is nothing to
	// boot, and the reconciler puts it on a machine as soon as one has
	// room. Its root block is claimed when it is actually started, so it
	// stays available for the reconciler to hand to the machine.
	nodeID := ""
	if stored, found := s.store.BoxByID(box.ID); found {
		nodeID = stored.Node
	}
	var startBlock *node.BlockStart
	if rootBlock.ID != "" && nodeID != "" {
		claimed, ticket, err := s.blocks.ClaimForBox(r.Context(), box.ID, boxWriter(box.ID))
		if err != nil {
			_ = s.store.SetBoxState(box.ID, api.BoxStateError,
				"the box could not be started: "+err.Error())
			if view, found := s.store.BoxByID(box.ID); found {
				box.State = view.State
			}
			writeJSON(w, http.StatusCreated, box)
			return
		}
		if claimed.ID != "" {
			startBlock = blockStartMessage(claimed, ticket)
		}
	}

	// The client does not wait for the boot: the box is on its way up,
	// and the state says so.
	if nodeID != "" {
		if err := s.hub.StartWithBlock(nodeID, box.ID, box.Name, startBlock); err != nil {
			s.hub.logf("could not start the box %s: %v", box.ID, err)
			// The machine that should have started it was not there.
			// The box is not asleep — nobody has put it to sleep — but
			// it is not up either, and the history says why.
			if err := s.store.RecordEvent(box.ID, api.BoxStateError,
				"the box could not be started: "+err.Error()); err != nil {
				s.hub.logf("could not record the event of the box %s: %v", box.ID, err)
			}
		}
	}

	// The state is the machine's to say, and the machine may have
	// answered already: the box is asked for, and the answer comes
	// back on the control channel.
	view, found := s.store.BoxByID(box.ID)
	if found {
		box.State = view.State
	}

	writeJSON(w, http.StatusCreated, box)
}

// deleteBox deletes a box of the caller's own.
//
// The box is named by its id. A box of another project is not there: the
// platform does not say whether it exists.
func (s *Server) deleteBox(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, found := s.ownBox(project, id)
	if !found {
		writeError(r, w, http.StatusNotFound, api.CodeBoxNotFound,
			fmt.Sprintf("box %q does not exist", id))
		return
	}

	// The machine stops the box and takes it away before the platform
	// forgets the box: when the box has a root block, the machine's
	// final checkpoint needs the block's binding and writer lease to
	// still be there. Only after the machine says it is done do we
	// delete the record and unbind the block.
	if box.Node != "" {
		waitCtx, cancel := context.WithTimeout(r.Context(), removeWaitTimeout)
		err := s.hub.RemoveAndWait(waitCtx, box.Node, box.ID, box.Name)
		cancel()
		if err != nil {
			writeFault(r, w, err)
			return
		}
	}

	backend := store.NewBackend(s.store, project.ID)
	deleted, publishes, err := backend.DeleteBox(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if s.blocks != nil {
		if err := s.blocks.UnbindBox(r.Context(), deleted.ID); err != nil {
			s.hub.logf("could not unbind the block of the box %s: %v", deleted.ID, err)
		}
	}

	// The ports the box was publishing stop being published — a name
	// that leads to a box that is gone leads nowhere.
	for _, publish := range publishes {
		s.hub.Unassign(deleted.Node, publish.ID)
	}

	writeJSON(w, http.StatusOK, map[string]string{"deleted": deleted.ID})
}

// startBox starts a box by hand.
//
// The box may have been asleep, or waiting for a machine with room. The
// platform puts it on a machine — the fleet it belongs to, and the least
// loaded one with space — and tells that machine to boot it.
//
// The answer is immediate: the box goes into the starting state while the
// machine boots it, and the machine reports running or error when it is
// done.
func (s *Server) startBox(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, found := s.ownBox(project, id)
	if !found {
		writeError(r, w, http.StatusNotFound, api.CodeBoxNotFound,
			fmt.Sprintf("box %q does not exist", id))
		return
	}

	// A box that is already up stays up: starting it again would boot
	// it a second time for nothing. A start that is already under way
	// is the same answer.
	if box.State == api.BoxStateRunning && box.Node != "" {
		writeJSON(w, http.StatusOK, s.boxView(project, box))
		return
	}
	if box.State == api.BoxStateStarting {
		writeJSON(w, http.StatusOK, s.boxView(project, box))
		return
	}
	if box.State == api.BoxStateStopping {
		writeFault(r, w, api.NewFault(409, api.CodeBoxStopping,
			"the box %q is stopping — wait for it to stop before starting it", box.Name))
		return
	}

	// The machine comes first: a box without a machine has nothing to
	// run on. The platform puts it on one, and the machine that carried
	// it before lets it go.
	placed, machine, left, err := s.store.PlaceBox(box.ID)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if left != "" {
		s.hub.Release(left, placed.ID, placed.Name)
	}
	if placed.Node != "" {
		s.hub.MarkPending(placed.Node, placed.ID)
	}

	var startBlock *node.BlockStart
	if s.blocks != nil {
		claimed, ticket, err := s.blocks.ClaimForBox(r.Context(), placed.ID, boxWriter(placed.ID))
		if err != nil {
			_ = s.store.SetBoxState(placed.ID, api.BoxStateError,
				"the box could not be started: "+err.Error())
			view, _ := s.store.BoxByID(placed.ID)
			writeJSON(w, http.StatusOK, s.boxView(project, view))
			return
		}
		if claimed.ID != "" {
			startBlock = blockStartMessage(claimed, ticket)
		}
	}

	// Record the transition before telling the machine: a machine that
	// answers almost immediately must not have its running report
	// overwritten by the starting state afterwards.
	if err := s.store.SetBoxState(placed.ID, api.BoxStateStarting,
		"the box was started by hand"); err != nil {
		s.hub.logf("could not record the state of the box %s: %v", placed.ID, err)
	}
	if err := s.hub.StartWithBlock(machine.ID, placed.ID, placed.Name, startBlock); err != nil {
		s.hub.logf("could not start the box %s: %v", placed.ID, err)
		if err := s.store.SetBoxState(placed.ID, api.BoxStateError,
			"the box could not be started: "+err.Error()); err != nil {
			s.hub.logf("could not record the state of the box %s: %v", placed.ID, err)
		}
		view, _ := s.store.BoxByID(placed.ID)
		writeJSON(w, http.StatusOK, s.boxView(project, view))
		return
	}

	placed.State = api.BoxStateStarting
	writeJSON(w, http.StatusOK, s.boxView(project, placed))
}

// stopBox puts a box to sleep by hand.
//
// The machine stops the container and keeps the files: the box is asleep,
// not gone. A box that has no machine is asleep already.
//
// The answer is immediate: the box goes into the stopping state while
// the machine stops it and commits the final checkpoint, and the machine
// reports suspend or error when it is done.
func (s *Server) stopBox(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, found := s.ownBox(project, id)
	if !found {
		writeError(r, w, http.StatusNotFound, api.CodeBoxNotFound,
			fmt.Sprintf("box %q does not exist", id))
		return
	}

	// A box that is already asleep stays asleep, and one that is already
	// on its way down gets the same answer.
	if box.State == api.BoxStateSuspend {
		writeJSON(w, http.StatusOK, s.boxView(project, box))
		return
	}
	if box.State == api.BoxStateStopping {
		writeJSON(w, http.StatusOK, s.boxView(project, box))
		return
	}
	if box.State == api.BoxStateStarting && box.Node != "" && s.hub.Online(box.Node) {
		writeFault(r, w, api.NewFault(409, api.CodeBoxStarting,
			"the box %q is starting — wait for it to start before stopping it", box.Name))
		return
	}

	if box.Node != "" && s.hub.Online(box.Node) {
		// Record the transition before telling the machine so an
		// immediate answer cannot be overwritten afterwards.
		if err := s.store.SetBoxState(box.ID, api.BoxStateStopping,
			"the box was put to sleep by hand"); err != nil {
			s.hub.logf("could not record the state of the box %s: %v", box.ID, err)
		}
		if err := s.hub.Sleep(box.Node, box.ID, box.Name, 0); err != nil {
			s.hub.logf("could not put the box %s to sleep: %v", box.ID, err)
			// The machine went away between the check and the send.
			// Nobody is running the box, so the platform records it
			// asleep and releases the root block.
			s.finishStoppedBox(w, r, project, box)
			return
		}
		box.State = api.BoxStateStopping
		writeJSON(w, http.StatusOK, s.boxView(project, box))
		return
	}

	// A machine that is gone is not running the box. The platform records
	// it asleep at once and releases the root block.
	s.finishStoppedBox(w, r, project, box)
}

// finishStoppedBox records that a box with no reachable machine is asleep
// and releases its root block.
func (s *Server) finishStoppedBox(w http.ResponseWriter, r *http.Request, project store.Project, box store.Box) {
	if err := s.store.SetBoxState(box.ID, api.BoxStateSuspend,
		"the box was put to sleep by hand"); err != nil {
		s.hub.logf("could not record the state of the box %s: %v", box.ID, err)
	}
	if s.blocks != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		err := s.blocks.ReleaseBox(releaseCtx, box.ID)
		cancel()
		if err != nil {
			s.hub.logf("could not release the root block of the box %s: %v", box.ID, err)
		}
	}
	view, found := s.store.BoxByID(box.ID)
	if found {
		box = view
	}
	writeJSON(w, http.StatusOK, s.boxView(project, box))
}

// ownBox finds the box an id names, for a project that owns it.
//
// A box that is not the caller's is not there: the platform does not say
// whether it exists.
func (s *Server) ownBox(project store.Project, id string) (store.Box, bool) {
	box, found := s.store.BoxByID(id)
	if !found || box.Project != project.ID {
		return store.Box{}, false
	}
	return box, true
}

// boxView projects a box for the API.
//
// The fleet and the machine are the platform's facts: an ordinary project
// is told neither.
func (s *Server) boxView(project store.Project, box store.Box) api.Box {
	view := api.Box{
		ID:    box.ID,
		Name:  box.Name,
		State: box.State,
	}
	if !project.System {
		return view
	}
	if fleet, ok := s.store.FleetByID(box.Fleet); ok {
		view.Fleet = fleet.Name
	}
	if node, ok := s.store.NodeByID(box.Node); ok {
		view.Node = node.ID
		view.NodeHost = node.Host
	}
	return view
}

// listBoxEvents answers with what happened to a box.
//
// The events are the box's history, newest first: the state says where
// the box is, the events say how it got there. They are the project's, so
// a box that is not yours is not there.
func (s *Server) listBoxEvents(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, found := s.ownBox(project, id)
	if !found {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", id))
		return
	}

	limit, err := eventLimit(r)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	events := s.store.BoxEvents(box.ID, limit)
	if events == nil {
		events = []api.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// listBoxConnections answers with the connections that are open into a box.
//
// The list is the platform's picture of who is in the box right now: the
// gateway writes the connections down as the clients arrive and go. A box
// somebody is connected to is a box that stays awake, so the list is what
// the keeper looks at before it puts a box to sleep.
func (s *Server) listBoxConnections(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, found := s.ownBox(project, id)
	if !found {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", id))
		return
	}

	connections := []api.Connection{}
	for _, c := range s.store.BoxConnections(box.ID) {
		connections = append(connections, api.Connection{
			ID:      c.ID,
			Box:     c.Box,
			BoxName: box.Name,
			Publish: c.Publish,
			Project: c.Project,
			Client:  c.Client,
			Since:   c.Since,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": connections})
}

// eventLimit is how many events the caller wants.
//
// Ten is the default — enough to see what happened to a box — and a
// hundred is the most the platform will answer with.
func eventLimit(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return defaultEventLimit, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("the limit %q is not a number of events", raw)
	}
	if limit < 1 {
		return defaultEventLimit, nil
	}
	if limit > maxEventLimit {
		return maxEventLimit, nil
	}
	return limit, nil
}

// listFleets answers with the fleets the caller can see.
func (s *Server) listFleets(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	fleets, err := backend.ListFleets(r.Context())
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if fleets == nil {
		fleets = []api.Fleet{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"fleets": fleets})
}

// createFleet creates a fleet for the system project.
func (s *Server) createFleet(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	var body struct {
		Name string `json:"name"`
		api.FleetSettings
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
			return
		}
	}
	if strings.TrimSpace(body.Name) == "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the fleet name is required")
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	fleet, err := backend.CreateFleet(r.Context(), body.Name, body.FleetSettings)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, fleet)
}

// deleteFleet deletes a fleet.
func (s *Server) deleteFleet(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	if err := backend.DeleteFleet(r.Context(), id); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

// getFleet answers with one fleet.
func (s *Server) getFleet(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	fleet, err := backend.GetFleet(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, fleet)
}

// updateFleet changes a fleet's own properties.
//
// Today that is `public`: whether everybody may use the fleet. It is a
// property of the fleet, not a membership, so this is a PATCH on the fleet
// itself — there is no `join` verb.
func (s *Server) updateFleet(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	var body struct {
		Public *bool `json:"public"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
		return
	}
	if body.Public == nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the request names no fleet property to change")
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	fleet, err := backend.SetFleetPublic(r.Context(), id, *body.Public)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, fleet)
}

// listMembers answers with the accounts on a fleet's member list.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	members, err := backend.ListMembers(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if members == nil {
		members = []api.Member{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

// addMember puts a project on a fleet's member list.
//
// An empty project means the caller. That is how `tnt fleet join` is
// spelled in the API: a member of the collection, not a verb.
func (s *Server) addMember(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	var body struct {
		Project string `json:"project"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
			return
		}
	}

	backend := store.NewBackend(s.store, project.ID)
	fleet, err := backend.AddMember(r.Context(), id, body.Project)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, fleet)
}

// removeMember takes an account off a fleet's member list.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, id, account string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	if err := backend.RemoveMember(r.Context(), id, account); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"removed": account})
}

// removeNode takes a machine out of a fleet.
//
// The machine is named by id: the id is its identity, and two machines may
// report the same host name.
func (s *Server) removeNode(w http.ResponseWriter, r *http.Request, fleetID, nodeID string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	if err := backend.RemoveNode(r.Context(), fleetID, nodeID); err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"removed": nodeID})
}

// listNodes answers with the machines serving a fleet.
func (s *Server) listNodes(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	nodes, err := backend.ListNodes(r.Context(), id)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	if nodes == nil {
		nodes = []api.Node{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

// registerNode registers the calling machine as a node of a fleet.
func (s *Server) registerNode(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	var body struct {
		Host string `json:"host"`
		// SharedFS says the machine keeps its fleet directory on a
		// shared filesystem — JuiceFS — where another machine of the
		// same fleet sees the same files. A box cannot be handed
		// over between machines unless that is true of all of them.
		SharedFS bool `json:"shared_fs"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
			return
		}
	}
	if strings.TrimSpace(body.Host) == "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the node host is required")
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	node, err := backend.RegisterNode(r.Context(), id, body.Host, body.SharedFS)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

// Listen opens the listener for the API.
//
// It is separate from Serve so the caller can print the address it got —
// which matters when the port was left to the operating system.
func (s *Server) Listen(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	return ln, nil
}

// Serve serves the API on the listener until the context is cancelled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// The keeper looks after the boxes while the platform is up.
	s.Start(ctx)

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		// Let the in-flight requests finish before going away.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// ListenAndServe serves the API on addr until the context is cancelled.
//
// It returns the address it actually listened on, which matters when addr
// asks for port 0.
func (s *Server) ListenAndServe(ctx context.Context, addr string) (string, error) {
	ln, err := s.Listen(addr)
	if err != nil {
		return "", err
	}
	err = s.Serve(ctx, ln)
	return ln.Addr().String(), err
}

// writeJSON writes a JSON response.
func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":{"code":"internal_error","message":"could not encode the response"}}`,
			http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(raw)
}

// writeFault writes an error the storage produced.
//
// The storage knows the error code and the status that goes with it —
// "no fleet at all" is a conflict, "you may not do that" is a refusal —
// so the server only has to put it in the envelope.
func writeFault(r *http.Request, w http.ResponseWriter, err error) {
	if fault, ok := api.AsFault(err); ok {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	writeError(r, w, http.StatusInternalServerError, "internal_error", err.Error())
}

// decodeBody reads a request's JSON body.
//
// The body is read through requestBody, so the signature — which is made
// over the body — is checked against the same bytes the handler sees.
func decodeBody(r *http.Request, out any) error {
	raw, err := requestBody(r)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("the request body is not valid JSON: %w", err)
	}
	return nil
}

// writeError writes an error in the platform's envelope.
//
// The request id is what support needs to find the request, so it is always
// there — and it is the same id the access log carries, so the two can be
// tied together.
func writeError(r *http.Request, w http.ResponseWriter, status int, code, message string) {
	noteError(r, code)

	id := requestIDOf(r)
	if id == "" {
		id = requestID()
	}

	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":       code,
			"message":    message,
			"request_id": id,
		},
	})
}

// requestID returns a random identifier for a request.
func requestID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "req_unknown"
	}
	return "req_" + hex.EncodeToString(buf)
}
