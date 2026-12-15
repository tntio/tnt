package main_test

// 端到端测试：平台和网关都是真的进程，客户端真的走 HTTP 和 TLS。
//
// BDD 套件跑的是进程内的 CLI（internal/cli.Run），平台 API 和网关是假的
// —— 它们钉住的是「客户端调了哪些路径、怎么读错误」。这里钉住的是另一
// 件事：这些零件拼起来到底能不能用。
//
// 流程和一个人用 tnt 的流程一样：
//
//	tnt project create web  建一个 project，拿到它的 id
//	tnt fleet create team   建一个机群
//	tnt fleet connect       把这台机器接进机群
//	tnt fleet node          守住连接，机器在线
//	tnt box create web      建沙箱（平台自己挑机群、挑机器）
//	tnt box list            列沙箱
//	tnt box port-forward    端口转发穿过网关
//	tnt box delete web      删沙箱
//	tnt fleet disconnect    机器离开机群
//
// 数据在本地：一个 state.db，平台和网关读的是同一份，证书权威也在它
// 旁边。平台和网关都把沙箱模拟出来：22 端口回声，其它端口答一段 HTTP。
//
// 这个测试不 fork 客户端以外的任何东西，也不连外网 —— 但它连的东西都是
// 真的：真的进程、真的 socket、真的 TLS 握手、真的平台签的证书。

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/blockstore"
)

// e2eTimeout is how long the test waits for a process to say something.
const e2eTimeout = 20 * time.Second

// TestEndToEnd walks the whole path a person walks.
//
// It is slow — it compiles the binary and starts three processes — so it is
// skipped in short mode.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("端到端测试要编译二进制、起进程")
	}

	e := newE2E(t)

	// The gateway first: the platform tells the machines and the clients
	// where it is, so it has to be known before they start.
	e.startGateway()
	e.t.Logf("网关起来了: %s", e.gateway)
	e.startPlatform()
	e.t.Logf("平台起来了: API=%s 网关=%s", e.endpoint, e.channel)

	e.createProject()
	e.t.Log("project 建好了，id 拿到了")
	e.createFleet()
	e.t.Log("机群 team 建好了")
	e.useFleet()
	e.t.Log("project 上了机群的成员名单")
	e.joinFleet()
	e.t.Log("机器接进了机群")
	e.runNode()
	e.t.Log("节点守住了连接，机器在线")
	e.createBox()
	e.t.Log("沙箱建好了，平台自己挑了机群和机器")
	e.ssh()
	e.t.Log("ssh 进去了，命令在箱子里跑起来了")
	e.checkLocalData()
	e.t.Log("本地数据里账号、机群、机器、沙箱都在")
	e.listBoxes()
	e.t.Log("沙箱列出来了")
	e.portForward()
	e.t.Log("端口转发穿过真网关，字节回来了")
	e.boxEvents()
	e.t.Log("沙箱的事件说它起来了")
	e.deleteBox()
	e.t.Log("沙箱删掉了")
	e.disconnect()
	e.t.Log("机器离开了机群")
	e.checkLogs()
	e.t.Log("平台和网关的日志都对上了")
}

// e2e is one end-to-end run: the binary, the local data and the processes.
type e2e struct {
	t         *testing.T
	bin       string
	configDir string
	statePath string

	// endpoint is the platform API base URL, with the version prefix.
	endpoint string
	// channel is the gateway the platform says it is (kept under the old
	// name so the log line reads the same).
	channel string
	// gateway is where the gateway listens.
	gateway string

	// serverLog is the platform's log, gatewayLog the gateway's.
	serverLog  *logBuffer
	gatewayLog *logBuffer
	nodeLog    *logBuffer
}

// newE2E prepares a directory for the local data.
//
// The binary is built once for the whole run: building it again for
// every journey would cost more than the journeys themselves.
func newE2E(t *testing.T) *e2e {
	t.Helper()

	dir := t.TempDir()
	return &e2e{
		t:         t,
		bin:       sharedBinary(t),
		configDir: dir,
		statePath: filepath.Join(dir, "state.db"),
	}
}

// sharedBin is the binary the end-to-end tests use.
var (
	sharedBinOnce sync.Once
	sharedBinPath string
	sharedBinErr  error
)

// sharedBinary builds the binary once and says where it is.
func sharedBinary(t *testing.T) string {
	t.Helper()

	sharedBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tnt-e2e")
		if err != nil {
			sharedBinErr = fmt.Errorf("建临时目录失败: %v", err)
			return
		}
		sharedBinPath = filepath.Join(dir, "tnt")
		build := exec.Command("go", "build", "-o", sharedBinPath, ".")
		build.Env = os.Environ()
		if out, err := build.CombinedOutput(); err != nil {
			sharedBinErr = fmt.Errorf("编译 tnt 失败: %v\n%s", err, out)
		}
	})
	if sharedBinErr != nil {
		t.Fatalf("%v", sharedBinErr)
	}
	return sharedBinPath
}

// env is the environment every child process gets.
//
// TNT_CONFIG_DIR keeps the credential, the node file and the database in
// the test's own directory — the machine running the test is left alone.
func (e *e2e) env() []string {
	return append(os.Environ(), "TNT_CONFIG_DIR="+e.configDir)
}

// startPlatform starts the platform API server.
//
// It is a real process, listening on a real port, serving the real HTTP
// API out of the local database. The machines' control channel is a
// WebSocket on the same port.
func (e *e2e) startPlatform() {
	e.t.Helper()

	lines, log := e.start("server",
		"server",
		"--addr", "127.0.0.1:0",
		"--gateway", e.gateway,
		"--state", e.statePath,
	)
	e.serverLog = log

	banner := waitLines(e.t, lines, []string{
		"tnt server listening on ",
		"platform API base URL: ",
		"gateway: ",
	}, e2eTimeout)

	addr := after(banner["tnt server listening on "], "tnt server listening on ")
	if addr == "" {
		e.t.Fatalf("平台没有报出自己的地址: %q", banner["tnt server listening on "])
	}
	e.endpoint = after(banner["platform API base URL: "], "platform API base URL: ")
	if e.endpoint == "" {
		e.t.Fatalf("平台没有报出 API 地址: %q", banner["platform API base URL: "])
	}
	e.channel = after(banner["gateway: "], "gateway: ")
	if e.channel == "" {
		e.t.Fatalf("平台没有报出网关: %q", banner["gateway: "])
	}
}

// startGateway starts the gateway.
//
// It is a second process, sharing the same local data — the same database
// and the same certificate authority — which is what lets the platform
// issue a certificate the gateway trusts.
func (e *e2e) startGateway() {
	e.t.Helper()

	lines, log := e.start("gateway",
		"gateway",
		"--addr", "127.0.0.1:0",
		"--state", e.statePath,
	)
	e.gatewayLog = log

	banner := waitLines(e.t, lines, []string{"tnt gateway listening on "}, e2eTimeout)["tnt gateway listening on "]
	e.gateway = after(banner, "tnt gateway listening on ")
	if e.gateway == "" {
		e.t.Fatalf("网关没有报出自己的地址: %q", banner)
	}
}

// createProject creates a project and keeps its key.
//
// The key is made here, on this machine: the platform only ever sees the
// public half.
func (e *e2e) createProject() {
	e.t.Helper()

	out, errOut, code := e.run("project", "create", "web", "--endpoint", e.endpoint)
	if code != 0 {
		e.t.Fatalf("建 project 失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Project web created") {
		e.t.Fatalf("建 project 没有报出 id:\n%s", out)
	}
	if !strings.Contains(out, "prj_") {
		e.t.Fatalf("建 project 没有报出 id:\n%s", out)
	}
	e.seedRootfs()
}

// seedRootfs publishes the public rootfs block that a box created without
// an explicit block forks.
func (e *e2e) seedRootfs() {
	e.t.Helper()

	db, err := sql.Open("sqlite", e.statePath)
	if err != nil {
		e.t.Fatalf("打开数据库失败: %v", err)
	}
	var projectID string
	err = db.QueryRow(`SELECT id FROM projects WHERE system = 1 LIMIT 1`).Scan(&projectID)
	db.Close()
	if err != nil {
		e.t.Fatalf("找不到系统 project: %v", err)
	}

	bs, err := blockstore.Open(e.statePath)
	if err != nil {
		e.t.Fatalf("打开 blockstore 失败: %v", err)
	}
	defer bs.Close()
	if existing, err := bs.PublicByName(context.Background(), "rootfs"); err == nil && len(existing) > 0 {
		return
	}
	b, err := bs.Create(context.Background(), projectID, "rootfs", 10<<30, "ext4")
	if err != nil {
		e.t.Fatalf("建 rootfs 块失败: %v", err)
	}
	if _, err := bs.SetPublic(context.Background(), projectID, true, b.ID, true); err != nil {
		e.t.Fatalf("发布 rootfs 块失败: %v", err)
	}
	manifest := `{"size":10737418240,"fs":"ext4","extents":[]}`
	if _, err := bs.DB().Exec(`UPDATE blocks SET head_manifest_key = 'seed:rootfs' WHERE id = ?`, b.ID); err != nil {
		e.t.Fatalf("写 rootfs head 失败: %v", err)
	}
	if _, err := bs.DB().Exec(`INSERT OR IGNORE INTO block_manifests (key, block_id, size, sha256, created_at) VALUES ('seed:rootfs', ?, ?, '', ?)`,
		b.ID, len(manifest), time.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("写 rootfs manifest 失败: %v", err)
	}
	if _, err := bs.DB().Exec(`INSERT OR IGNORE INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES ('seed:rootfs', 0, ?)`,
		[]byte(manifest)); err != nil {
		e.t.Fatalf("写 rootfs manifest chunk 失败: %v", err)
	}
}

// createFleet creates the fleet the machines will serve.
func (e *e2e) createFleet() {
	e.t.Helper()

	out, errOut, code := e.run("fleet", "create", "team")
	if code != 0 {
		e.t.Fatalf("建机群失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Fleet team created") {
		e.t.Fatalf("建机群没有报出机群:\n%s", out)
	}
}

// useFleet puts the project on the fleet's member list.
//
// That is the right to put its own boxes on the machines of the fleet:
// creating the fleet is not what grants it.
func (e *e2e) useFleet() {
	e.t.Helper()

	out, errOut, code := e.run("fleet", "join", "team")
	if code != 0 {
		e.t.Fatalf("加入机群失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Joined fleet team") {
		e.t.Fatalf("加入机群没有报出:\n%s", out)
	}
}

// joinFleet puts this machine into the fleet.
func (e *e2e) joinFleet() {
	e.t.Helper()

	out, errOut, code := e.run("fleet", "connect", "--fleet", "team")
	if code != 0 {
		e.t.Fatalf("接入机群失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Connected to fleet team as node") {
		e.t.Fatalf("接入机群没有报出节点:\n%s", out)
	}
}

// runNode starts the node daemon and waits for it to hold the connection.
//
// The node is a process of its own, and the platform watches the
// connection: while it is open the machine is online.
func (e *e2e) runNode() {
	e.t.Helper()

	// The stand-in sandbox stands in for the containers: the journey is
	// about the protocol, and the podman sandbox needs a Linux machine.
	lines, log := e.start("fleet node", "fleet", "node", "--sandbox", "stub")
	e.nodeLog = log

	banner := waitLines(e.t, lines, []string{"serving fleet team"}, e2eTimeout)["serving fleet team"]
	if !strings.Contains(banner, "/nodes/connect") {
		e.t.Fatalf("节点连的不是平台的控制通道: %q", banner)
	}

	// The banner comes before the dial: the connection is what matters.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(e.nodeLog.String(), "connected fleet=") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("节点没有连上平台:\n%s", e.nodeLog.String())
}

// createBox creates a sandbox.
//
// The client does not say which fleet and which machine: the platform
// picks, and says what it picked.
func (e *e2e) createBox() {
	e.t.Helper()

	out, errOut, code := e.run("box", "create", "web")
	if code != 0 {
		e.t.Fatalf("建沙箱失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Box web created") {
		e.t.Fatalf("建沙箱没有报出沙箱:\n%s", out)
	}
	if !strings.Contains(out, "fleet=team") {
		e.t.Fatalf("沙箱没有落在 team 里:\n%s", out)
	}
	if !strings.Contains(out, "node=") {
		e.t.Fatalf("沙箱没有落在任何机器上:\n%s", out)
	}
}

// ssh connects to the box's shell and runs a command in it.
//
// The box needs no sshd of its own: the machine speaks the SSH
// protocol, and the session runs in the box.
func (e *e2e) ssh() {
	e.t.Helper()

	out, errOut, code := e.run("box", "ssh", "web", "--", "echo", "hello")
	if code != 0 {
		e.t.Fatalf("ssh 失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "echo hello") {
		e.t.Fatalf("ssh 没有把命令跑起来:\n%s", out)
	}

	// The name on the login says which user the session runs as — the
	// box's own user, looked up in the box.
	out, errOut, code = e.run("box", "ssh", "web", "--user", "alice", "--", "id")
	if code != 0 {
		e.t.Fatalf("ssh 以 alice 的身份失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "as alice") {
		e.t.Fatalf("ssh 没有以 alice 的身份跑:\n%s", out)
	}
}

// checkLocalData looks at the local data the platform and the gateway
// share.
//
// This is the "simulated with local data" part: there is no other machine
// — one database holds the projects, the fleets, the machines and the
// sandboxes, and the two processes read the same file.
func (e *e2e) checkLocalData() {
	e.t.Helper()

	db, err := sql.Open("sqlite", "file:"+e.statePath)
	if err != nil {
		e.t.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	var projects int
	if err := db.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&projects); err != nil {
		e.t.Fatalf("读数据库失败: %v", err)
	}
	if projects != 1 {
		e.t.Errorf("数据库里有 %d 个 project，想要 1 个", projects)
	}

	var fleet string
	fleets, err := db.Query(`SELECT name FROM fleets`)
	if err != nil {
		e.t.Fatalf("读数据库失败: %v", err)
	}
	defer fleets.Close()
	count := 0
	for fleets.Next() {
		if err := fleets.Scan(&fleet); err != nil {
			e.t.Fatalf("读数据库失败: %v", err)
		}
		count++
	}
	if count != 1 || fleet != "team" {
		e.t.Errorf("数据库里的机群不是 team: %+v", fleet)
	}

	var nodeState string
	nodes, err := db.Query(`SELECT state FROM nodes`)
	if err != nil {
		e.t.Fatalf("读数据库失败: %v", err)
	}
	defer nodes.Close()
	count = 0
	for nodes.Next() {
		if err := nodes.Scan(&nodeState); err != nil {
			e.t.Fatalf("读数据库失败: %v", err)
		}
		count++
	}
	if count != 1 || nodeState != "ready" {
		e.t.Errorf("数据库里的机器不是就绪的: %+v", nodeState)
	}

	var boxName, boxNode string
	boxes, err := db.Query(`SELECT name, node_id FROM boxes`)
	if err != nil {
		e.t.Fatalf("读数据库失败: %v", err)
	}
	defer boxes.Close()
	count = 0
	for boxes.Next() {
		if err := boxes.Scan(&boxName, &boxNode); err != nil {
			e.t.Fatalf("读数据库失败: %v", err)
		}
		count++
	}
	if count != 1 || boxName != "web" {
		e.t.Errorf("数据库里的沙箱不是 web: %+v", boxName)
	}
	if count == 1 && boxNode == "" {
		e.t.Error("沙箱没有落在任何机器上")
	}

	// The events are in the database too: the history of the sandbox is
	// a table, not a line in a file.
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM box_events`).Scan(&events); err != nil {
		e.t.Fatalf("读数据库失败: %v", err)
	}
	if events == 0 {
		e.t.Error("数据库里没有沙箱的事件")
	}
}

// listBoxes lists the sandboxes.
func (e *e2e) listBoxes() {
	e.t.Helper()

	out, errOut, code := e.run("box", "list")
	if code != 0 {
		e.t.Fatalf("列沙箱失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"NAME", "STATE", "FLEET", "NODE", "web", "running", "team"} {
		if !strings.Contains(out, want) {
			e.t.Errorf("沙箱列表里没有 %q:\n%s", want, out)
		}
	}
}

// portForward forwards a local port into the box, through the real gateway.
func (e *e2e) portForward() {
	e.t.Helper()

	// The local port is left to the operating system, and the command
	// says which one it got.
	lines, _ := e.start("port-forward",
		"box", "port-forward", e.boxID(e.t, "web"), "0:80",
	)

	banner := waitLines(e.t, lines, []string{"Forwarding from "}, e2eTimeout)["Forwarding from "]
	// The banner says: "Forwarding from 127.0.0.1:34567 -> web:80".
	local := after(banner, "Forwarding from ")
	if local == "" {
		e.t.Fatalf("端口转发没有报出本地地址: %q", banner)
	}
	localAddr, _, found := strings.Cut(local, " -> ")
	if !found {
		e.t.Fatalf("端口转发的地址看不懂: %q", banner)
	}
	if _, _, err := net.SplitHostPort(localAddr); err != nil {
		e.t.Fatalf("本地地址看不懂: %v", err)
	}

	resp, err := http.Get("http://" + localAddr + "/")
	if err != nil {
		e.t.Fatalf("穿过隧道请求失败: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("读隧道里的回答失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		e.t.Errorf("隧道里的回答是 %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "TNT local box") {
		e.t.Errorf("隧道里没有沙箱的回答:\n%s", body)
	}
}

// boxEvents reads the box's history.
//
// The port-forward woke the box up, so the machine told the platform, and
// the platform wrote it down: the state says where the box is, the events
// say how it got there.
func (e *e2e) boxEvents() {
	e.t.Helper()

	out, errOut, code := e.run("box", "events", e.boxID(e.t, "web"))
	if code != 0 {
		e.t.Fatalf("看沙箱的事件失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	for _, want := range []string{"WHEN", "KIND", "running", "created", "the box came up"} {
		if !strings.Contains(out, want) {
			e.t.Errorf("沙箱的事件里没有 %q:\n%s", want, out)
		}
	}

	// The newest event comes first: the box came up after it was made.
	running := strings.Index(out, "running")
	created := strings.Index(out, "created")
	if running < 0 || created < 0 || running > created {
		e.t.Errorf("沙箱的事件不是由新到旧排的:\n%s", out)
	}
}

// deleteBox deletes the sandbox.
func (e *e2e) deleteBox() {
	e.t.Helper()

	out, errOut, code := e.run("box", "delete", "web")
	if code != 0 {
		e.t.Fatalf("删沙箱失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Box web deleted") {
		e.t.Fatalf("删沙箱没有报出沙箱:\n%s", out)
	}

	// It is gone: the platform says so.
	out, _, code = e.run("box", "list")
	if code != 0 {
		e.t.Fatalf("列沙箱失败 (exit=%d)\n%s", code, out)
	}
	if strings.Contains(out, "web") {
		e.t.Errorf("沙箱还在列表里:\n%s", out)
	}
}

// disconnect takes the machine out of the fleet.
func (e *e2e) disconnect() {
	e.t.Helper()

	out, errOut, code := e.run("fleet", "disconnect")
	if code != 0 {
		e.t.Fatalf("离开机群失败 (exit=%d)\n%s\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "Left fleet team") {
		e.t.Fatalf("离开机群没有报出机群:\n%s", out)
	}
}

// checkLogs reads the logs the processes wrote.
//
// The platform's log says the API was really called, and the gateway's log
// says the tunnel really went through it.
func (e *e2e) checkLogs() {
	e.t.Helper()

	server := e.serverLog.String()
	for _, want := range []string{
		"POST /api/v1/projects",
		"POST /api/v1/fleets",
		"POST /api/v1/boxes",
		"GET /api/v1/boxes",
		"connected project=", // the node held the channel open
	} {
		if !strings.Contains(server, want) {
			e.t.Errorf("平台的日志里没有 %q:\n%s", want, server)
		}
	}

	// The machine registered the published ports, and the gateway carried
	// the clients through the work connections they asked for.
	gateway := e.gatewayLog.String()
	for _, want := range []string{"published id=", "tunnel account=", "work "} {
		if !strings.Contains(gateway, want) {
			e.t.Errorf("网关的日志里没有 %q:\n%s", want, gateway)
		}
	}

	// And the node itself says it connected and published.
	node := e.nodeLog.String()
	for _, want := range []string{"connected fleet=", "published web:80"} {
		if !strings.Contains(node, want) {
			e.t.Errorf("节点的日志里没有 %q:\n%s", want, node)
		}
	}
}

// run runs one tnt command and returns what it said.
func (e *e2e) run(args ...string) (string, string, int) {
	e.t.Helper()

	return e.runEnv(nil, args...)
}

// runEnv runs one tnt command with extra environment variables.
//
// It is how a script would talk to the platform: the key in the
// environment, and nothing on this machine.
func (e *e2e) runEnv(extra map[string]string, args ...string) (string, string, int) {
	e.t.Helper()

	cmd := exec.Command(e.bin, args...)
	cmd.Env = append(e.env(), envOf(extra)...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			e.t.Fatalf("跑 %v 失败: %v", args, err)
		}
		code = exit.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

// envOf turns a map into environment variables.
func envOf(extra map[string]string) []string {
	out := make([]string, 0, len(extra))
	for name, value := range extra {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out
}

// start begins a tnt process and watches what it says.
//
// The stdout comes back as a channel of lines, so a test can wait for the
// one it cares about; the stderr is collected into a buffer, because that
// is where the logs go.
func (e *e2e) start(name string, args ...string) (chan string, *logBuffer) {
	e.t.Helper()

	cmd := exec.Command(e.bin, args...)
	cmd.Env = e.env()

	log := &logBuffer{}
	cmd.Stderr = log

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("%s 起不来: %v", name, err)
	}

	lines := make(chan string, 64)
	done := make(chan struct{})
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-done:
				return
			}
		}
	}()

	e.t.Cleanup(func() {
		close(done)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return lines, log
}

// waitLines waits until every marker has shown up.
//
// The lines are kept, not thrown away: a process prints its banner in one
// go, and the test usually wants two of them.
func waitLines(t *testing.T, lines chan string, markers []string, timeout time.Duration) map[string]string {
	t.Helper()

	found := map[string]string{}
	deadline := time.After(timeout)
	for len(found) < len(markers) {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("进程退出了，只等到 %v", found)
			}
			for _, marker := range markers {
				if _, seen := found[marker]; !seen && strings.Contains(line, marker) {
					found[marker] = line
				}
			}
		case <-deadline:
			t.Fatalf("等了 %s 也没有等到 %v，只等到 %v", timeout, markers, found)
		}
	}
	return found
}

// after reads the text after a marker, up to the end of the line.
func after(line, marker string) string {
	i := strings.Index(line, marker)
	if i < 0 {
		return ""
	}
	rest := line[i+len(marker):]
	if j := strings.IndexAny(rest, "\r\n"); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}

// logBuffer collects a process's stderr.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write implements io.Writer.
func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String returns everything written so far.
func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
