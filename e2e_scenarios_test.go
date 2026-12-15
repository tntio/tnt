package main_test

// 端到端场景：真的二进制、真的平台进程、真的网关进程、真的 SQLite
// 数据库，走一遍 feature 文件里写的那些场景。
//
// BDD 套件（features_test.go）钉的是命令行这一侧：它调了哪些路径、怎么
// 读错误、怎么改当前 project。套件里的平台是在同一个进程里跑的，命令行
// 也是在同一个进程里调的。
//
// 这里钉的是另一件事：这些零件拼起来到底能不能用。
//
//   - 平台是另一个进程（tnt server），客户端真的走 HTTP。
//   - 网关是另一个进程（tnt gateway），端口转发真的穿过它。
//   - 机器是另一个进程（tnt fleet node），它真的占着控制通道。
//   - 数据在真的 SQLite 文件里，两个进程真的同时开着它。
//
// 场景的名字就是 feature 文件里的场景名：跑完能一眼看出哪些场景真的
// 走了一遍。

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/sign"
)

// TestEndToEndScenarios walks the scenarios of the feature files.
//
// It is slow — it starts a platform, a gateway and a machine for every
// journey — so it is skipped in short mode.
func TestEndToEndScenarios(t *testing.T) {
	if testing.Short() {
		t.Skip("端到端场景测试要起好几个进程")
	}

	t.Run("默认的 project", test默认的project)
	t.Run("身份", test身份)
	t.Run("机群和沙箱", test机群和沙箱)
	t.Run("机器和容量", test机器和容量)
	t.Run("签名", test签名)
}

// test默认的project is the journey of a machine that has never used tnt.
//
// The first command needs a project, and there is none: the client makes
// one, registers it with the platform and keeps the key. The project is
// called "default" — the name says what it is.
func test默认的project(t *testing.T) {
	e := newE2E(t)
	e.startPlatform()

	// $TNT_BASE_URL says which platform to talk to: the address is
	// remembered with the project, so the next command does not repeat
	// it.
	out, errOut, code := e.runEnv(map[string]string{"TNT_BASE_URL": e.endpoint}, "box", "list")
	e.wantCode(t, code, 0, "box list", out, errOut)
	if !strings.Contains(out, "No boxes found.") {
		t.Errorf("列沙箱没有说没有沙箱:\n%s", out)
	}

	out, _, code = e.run("project", "current")
	e.wantCode(t, code, 0, "project current", out, "")
	if !strings.Contains(out, "Project default") {
		t.Errorf("自动建的 project 不叫 default:\n%s", out)
	}
	if !strings.Contains(out, "prj_") {
		t.Errorf("自动建的 project 没有 id:\n%s", out)
	}
}

// test身份 is the project.feature journey.
//
// Who is asking is the first thing there is: the project is a key pair,
// every request is signed with it, and the platform checks the signature
// before it does anything.
func test身份(t *testing.T) {
	e := newE2E(t)
	e.startPlatform()

	// 建一个 project：名字和 id。
	out, errOut, code := e.run("project", "create", "web", "--endpoint", e.endpoint)
	e.wantCode(t, code, 0, "project create", out, errOut)
	if !strings.Contains(out, "Project web created") || !strings.Contains(out, "prj_") {
		t.Errorf("建 project 没有报出名字和 id:\n%s", out)
	}
	e.seedRootfs()

	// 第一个 project 成为当前 project。
	out, _, code = e.run("project", "current")
	e.wantCode(t, code, 0, "project current", out, "")
	if !strings.Contains(out, "Project web") {
		t.Errorf("当前 project 不是刚建的那个:\n%s", out)
	}

	// 再建一个 project 不改当前 project。
	out, errOut, code = e.run("project", "create", "other")
	e.wantCode(t, code, 0, "project create other", out, errOut)
	out, _, code = e.run("project", "current")
	e.wantCode(t, code, 0, "project current", out, "")
	if !strings.Contains(out, "Project web") {
		t.Errorf("建第二个 project 把当前 project 改了:\n%s", out)
	}

	// 同一个名字不能建两次。
	out, errOut, code = e.run("project", "create", "web")
	e.wantCode(t, code, 2, "project create web (again)", out, errOut)
	if !strings.Contains(errOut, "a project named web already exists") {
		t.Errorf("重名没有被挡下来:\n%s", errOut)
	}

	// 列出本地的 project。
	out, _, code = e.run("project", "list")
	e.wantCode(t, code, 0, "project list", out, "")
	for _, want := range []string{"web", "other", "prj_"} {
		if !strings.Contains(out, want) {
			t.Errorf("project 列表里没有 %q:\n%s", want, out)
		}
	}

	// 切换当前 project。
	out, errOut, code = e.run("project", "use", "other")
	e.wantCode(t, code, 0, "project use other", out, errOut)
	if !strings.Contains(out, "Now using project other") {
		t.Errorf("切换 project 没有报出:\n%s", out)
	}
	out, _, code = e.run("project", "current")
	e.wantCode(t, code, 0, "project current", out, "")
	if !strings.Contains(out, "Project other") {
		t.Errorf("当前 project 没有切过去:\n%s", out)
	}

	// 切换到不存在的 project。
	out, errOut, code = e.run("project", "use", "nope")
	e.wantCode(t, code, 2, "project use nope", out, errOut)
	if !strings.Contains(errOut, "no project matches") {
		t.Errorf("切到不存在的 project 没有说清楚:\n%s", errOut)
	}

	// 忘掉一个 project 只动本地：远端还在，本地没了。
	out, errOut, code = e.run("project", "forget", "other")
	e.wantCode(t, code, 0, "project forget other", out, errOut)
	if !strings.Contains(out, "Forgot project other") {
		t.Errorf("忘掉 project 没有报出:\n%s", out)
	}
	out, _, code = e.run("project", "list")
	e.wantCode(t, code, 0, "project list", out, "")
	if strings.Contains(out, "other") {
		t.Errorf("本地还有被忘掉的 project:\n%s", out)
	}
	if !strings.Contains(out, "web") {
		t.Errorf("本地没有留下的 project:\n%s", out)
	}

	// 忘掉不存在的 project。
	out, errOut, code = e.run("project", "forget", "nope")
	e.wantCode(t, code, 2, "project forget nope", out, errOut)
	if !strings.Contains(errOut, "no project matches") {
		t.Errorf("忘掉不存在的 project 没有说清楚:\n%s", errOut)
	}

	// rotate 换掉密钥，id 不变。
	id := e.projectID(t, "web")
	out, errOut, code = e.run("project", "rotate", "web")
	e.wantCode(t, code, 0, "project rotate", out, errOut)
	if !strings.Contains(out, "Project web rotated") {
		t.Errorf("rotate 没有报出:\n%s", out)
	}
	if after := e.projectID(t, "web"); after != id {
		t.Errorf("rotate 之后 id 变了: %s → %s", id, after)
	}

	// 密钥不对时平台拒绝。
	out, errOut, code = e.runEnv(map[string]string{
		"TNT_PROJECT_KEY": "enp6enp6enp6enp6enp6enp6enp6enp6enp6enp6eno",
	}, "box", "list")
	e.wantCode(t, code, 1, "box list (bad key)", out, errOut)
	if !strings.Contains(errOut, "401") {
		t.Errorf("密钥不对时平台没有拒绝:\n%s", errOut)
	}

	// 还有箱子的 project 不能删。
	e.createFleet()
	e.useFleet()
	e.joinFleet()
	out, errOut, code = e.run("box", "create", "web")
	e.wantCode(t, code, 0, "box create", out, errOut)
	out, errOut, code = e.run("project", "delete", "web")
	e.wantCode(t, code, 1, "project delete", out, errOut)
	if !strings.Contains(errOut, "still holds") {
		t.Errorf("有箱子的 project 被删了:\n%s", errOut)
	}

	// 箱子删掉之后 project 才能删。
	out, errOut, code = e.run("box", "delete", "web")
	e.wantCode(t, code, 0, "box delete", out, errOut)
	out, errOut, code = e.run("project", "delete", "web")
	e.wantCode(t, code, 0, "project delete", out, errOut)
	if !strings.Contains(out, "Project web deleted") {
		t.Errorf("删 project 没有报出:\n%s", out)
	}
}

// test机群和沙箱 is the fleet.feature and box.feature journey.
//
// A fleet is a pool of machines, and a box is a workload that lives in
// one. The client never says which: the platform picks.
func test机群和沙箱(t *testing.T) {
	e := newE2E(t)
	// The gateway comes first: it is the one that has to be known before
	// the platform starts, because the platform tells the machines and
	// the clients where it is.
	e.startGateway()
	e.startPlatform()

	out, errOut, code := e.run("project", "create", "main", "--endpoint", e.endpoint)
	e.wantCode(t, code, 0, "project create", out, errOut)
	e.seedRootfs()

	// 创建机群。
	out, errOut, code = e.run("fleet", "create", "team")
	e.wantCode(t, code, 0, "fleet create", out, errOut)
	if !strings.Contains(out, "Fleet team created") {
		t.Errorf("建机群没有报出:\n%s", out)
	}

	// 同名机群不能重复创建。
	out, errOut, code = e.run("fleet", "create", "team")
	e.wantCode(t, code, 1, "fleet create (again)", out, errOut)
	if !strings.Contains(errOut, "already exists") {
		t.Errorf("重名的机群没有被挡下来:\n%s", errOut)
	}

	// 列出能用的机群。
	out, _, code = e.run("fleet", "list")
	e.wantCode(t, code, 0, "fleet list", out, "")
	for _, want := range []string{"team", "NODES"} {
		if !strings.Contains(out, want) {
			t.Errorf("机群列表里没有 %q:\n%s", want, out)
		}
	}

	// 上了成员名单，才有权在机群上放箱子。
	out, errOut, code = e.run("fleet", "join", "team")
	e.wantCode(t, code, 0, "fleet join", out, errOut)

	// 接入机群：这台机器进了池子。
	e.joinFleet()
	e.runNode()

	// 创建沙箱：平台自己挑机群、挑机器。
	out, errOut, code = e.run("box", "create", "web")
	e.wantCode(t, code, 0, "box create", out, errOut)
	for _, want := range []string{"Box web created", "fleet=team", "node="} {
		if !strings.Contains(out, want) {
			t.Errorf("建沙箱的输出里没有 %q:\n%s", want, out)
		}
	}

	// 同名沙箱可以再来一个：名字是标签，id 才是身份。
	out, errOut, code = e.run("box", "create", "web")
	e.wantCode(t, code, 0, "box create (again)", out, errOut)
	if !strings.Contains(out, "Box web created") {
		t.Errorf("重名的沙箱没有建起来:\n%s", out)
	}

	// 名字指向两个沙箱，客户端说清楚，让人用 id。
	out, errOut, code = e.run("box", "events", "web")
	e.wantCode(t, code, 1, "box events (ambiguous)", out, errOut)
	if !strings.Contains(errOut, "names 2 boxes") {
		t.Errorf("重名的沙箱没有说清楚:\n%s", errOut)
	}

	// 列出已有的沙箱。
	out, _, code = e.run("box", "list")
	e.wantCode(t, code, 0, "box list", out, "")
	for _, want := range []string{"web", "running", "team", "FLEET", "NODE"} {
		if !strings.Contains(out, want) {
			t.Errorf("沙箱列表里没有 %q:\n%s", want, out)
		}
	}

	// 沙箱的事件：用 id 指名。
	web := e.boxID(t, "web")
	out, _, code = e.run("box", "events", web)
	e.wantCode(t, code, 0, "box events", out, "")
	for _, want := range []string{"created", "running"} {
		if !strings.Contains(out, want) {
			t.Errorf("沙箱的事件里没有 %q:\n%s", want, out)
		}
	}

	// 端口转发穿过真的网关。
	e.portForward()

	// 删除沙箱：两个都删，名字说了不算，id 才算。
	for range 2 {
		id := e.boxID(t, "web")
		out, errOut, code = e.run("box", "delete", id)
		e.wantCode(t, code, 0, "box delete", out, errOut)
		if !strings.Contains(out, "Box web deleted") {
			t.Errorf("删沙箱没有报出:\n%s", out)
		}
	}
	out, _, code = e.run("box", "list")
	e.wantCode(t, code, 0, "box list", out, "")
	if strings.Contains(out, "web") {
		t.Errorf("沙箱还在列表里:\n%s", out)
	}

	// 机器离开机群。
	out, errOut, code = e.run("fleet", "disconnect")
	e.wantCode(t, code, 0, "fleet disconnect", out, errOut)
	if !strings.Contains(out, "Left fleet team") {
		t.Errorf("离开机群没有报出:\n%s", out)
	}

	// 没入网的机器不能离开机群。
	out, errOut, code = e.run("fleet", "disconnect")
	e.wantCode(t, code, 1, "fleet disconnect (again)", out, errOut)
	if !strings.Contains(errOut, "not connected to a fleet") {
		t.Errorf("没入网的机器没有被挡下来:\n%s", errOut)
	}
}

// test机器和容量 is the machines.feature journey.
//
// A machine that is not there is not a failure: the box waits for one,
// and the platform puts it on a machine as soon as one has room.
func test机器和容量(t *testing.T) {
	e := newE2E(t)
	e.startPlatform()

	out, errOut, code := e.run("project", "create", "main", "--endpoint", e.endpoint)
	e.wantCode(t, code, 0, "project create", out, errOut)
	e.seedRootfs()

	// 机群里没有机器沙箱就等着。
	out, errOut, code = e.run("fleet", "create", "team")
	e.wantCode(t, code, 0, "fleet create", out, errOut)
	out, errOut, code = e.run("fleet", "join", "team")
	e.wantCode(t, code, 0, "fleet join", out, errOut)
	out, errOut, code = e.run("box", "create", "web")
	e.wantCode(t, code, 0, "box create", out, errOut)
	if !strings.Contains(out, "waiting_capacity") {
		t.Errorf("没有机器时沙箱没有等着:\n%s", out)
	}
	if !strings.Contains(out, "waiting for a machine") {
		t.Errorf("没有机器时没有说清楚在等什么:\n%s", out)
	}

	// 机器来了箱子就上位：reconciler 每几秒看一次。
	//
	// 这里接进机群的是这台机器自己：它没有说自己有多大，平台就按默认
	// 的大小算它 —— 四个 CPU，八 GB 内存。
	e.joinFleet()
	e.runNode()
	e.waitBoxState(t, "web", "running", 15*time.Second)

	out, _, code = e.run("box", "list")
	e.wantCode(t, code, 0, "box list", out, "")
	if !strings.Contains(out, "running") {
		t.Errorf("机器来了沙箱还在等:\n%s", out)
	}

	// 机器满了新箱子就等着。
	//
	// 一台机器装得下几个箱子是它自己决定的：机器报了自己的大小，平台
	// 按那个算。这里一个一个地建，直到有一个开始等着。
	waiting := false
	for i := 0; i < 128 && !waiting; i++ {
		name := fmt.Sprintf("box-%d", i)
		out, errOut, code = e.run("box", "create", name)
		e.wantCode(t, code, 0, "box create "+name, out, errOut)
		if strings.Contains(out, "waiting_capacity") {
			waiting = true
		}
	}
	if !waiting {
		t.Error("机器装满了也没有箱子等着")
	}

	// 数据库里也是这么写的：有一个箱子在等，其余的在跑。
	running := e.queryOne(t, `SELECT COUNT(*) FROM boxes WHERE state = 'running'`)
	held := e.queryOne(t, `SELECT COUNT(*) FROM boxes WHERE state = 'waiting_capacity'`)
	if running < 1 {
		t.Errorf("数据库里 %d 个箱子在跑，want 至少一个", running)
	}
	if held != 1 {
		t.Errorf("数据库里 %d 个箱子在等，want 1", held)
	}
}

// test签名 is the api.feature journey against the real platform.
//
// Every request is signed, and the platform says no when the signature is
// not right.
func test签名(t *testing.T) {
	e := newE2E(t)
	e.startPlatform()

	out, errOut, code := e.run("project", "create", "main", "--endpoint", e.endpoint)
	e.wantCode(t, code, 0, "project create", out, errOut)

	// 没有签名的请求：平台拒收。
	resp, err := http.Get(e.endpoint + "/boxes")
	if err != nil {
		t.Fatalf("问平台失败: %v", err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("没签名的请求是 %d, want 401", resp.StatusCode)
	}
	if !strings.Contains(body, "invalid_signature") {
		t.Errorf("没签名的请求没有说清是签名不对:\n%s", body)
	}

	// 签了名的请求：平台认。
	out, errOut, code = e.run("box", "list")
	e.wantCode(t, code, 0, "box list", out, errOut)

	// 同一个请求再来一次：平台说这是重放。
	id := e.projectID(t, "main")
	seed := e.projectKey(t, "main")
	header := e.signHeader(t, id, seed, http.MethodGet, "/api/v1/boxes", nil)

	first := e.send(t, http.MethodGet, "/boxes", header, nil)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("签名的请求是 %d, want 200: %s", first.StatusCode, readAll(t, first))
	}
	readAll(t, first)

	again := e.send(t, http.MethodGet, "/boxes", header, nil)
	if again.StatusCode != http.StatusUnauthorized {
		t.Errorf("重放的请求是 %d, want 401", again.StatusCode)
	}
	if body := readAll(t, again); !strings.Contains(body, "replayed_request") {
		t.Errorf("重放的请求没有说清是重放:\n%s", body)
	}
}

// ---------------------------------------------------------------- 帮手

// wantCode says what the command should have said.
//
// The output goes into the failure message: a test that fails because of
// the wrong text should show the text.
func (e *e2e) wantCode(t *testing.T, code, want int, what, out, errOut string) {
	t.Helper()
	if code == want {
		return
	}
	t.Errorf("%s 退出码是 %d, want %d\nstdout:\n%s\nstderr:\n%s", what, code, want, out, errOut)
}

// projectID is the id of the local project with that name.
func (e *e2e) projectID(t *testing.T, name string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(e.configDir, "config.json"))
	if err != nil {
		t.Fatalf("读本地配置失败: %v", err)
	}
	var config struct {
		Current  string `json:"current"`
		Projects map[string]struct {
			ID string `json:"id"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("解析本地配置失败: %v", err)
	}
	entry, ok := config.Projects[name]
	if !ok {
		t.Fatalf("本地没有 project %q", name)
	}
	return entry.ID
}

// projectKey is the private key of the local project with that name.
//
// It is the seed of the key pair: the platform only ever sees the other
// half, so the private key is only here.
func (e *e2e) projectKey(t *testing.T, name string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(e.configDir, "keys", name+".json"))
	if err != nil {
		t.Fatalf("读 project 的私钥失败: %v", err)
	}
	var key struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal(raw, &key); err != nil {
		t.Fatalf("解析 project 的私钥失败: %v", err)
	}
	return key.PrivateKey
}

// signHeader makes the Authorization header a signed request carries.
//
// The path is the one that goes on the wire — the API prefix and all —
// because that is what the signature is made over.
func (e *e2e) signHeader(t *testing.T, id, seed, method, path string, body []byte) string {
	t.Helper()

	raw, err := base64.RawURLEncoding.DecodeString(seed)
	if err != nil {
		t.Fatalf("解码私钥失败: %v", err)
	}
	sig, err := sign.Sign(sign.FromSeed(raw), id, method, path, body)
	if err != nil {
		t.Fatalf("签名失败: %v", err)
	}
	return sig.Header()
}

// send makes a request to the platform with that header.
func (e *e2e) send(t *testing.T, method, path, header string, body []byte) *http.Response {
	t.Helper()

	req, err := http.NewRequest(method, e.endpoint+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("建请求失败: %v", err)
	}
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求平台失败: %v", err)
	}
	return resp
}

// waitBoxState waits for the sandbox to be in that state.
//
// The platform reconciles in the background: a box that waits for a
// machine is put on one a few seconds later.
func (e *e2e) waitBoxState(t *testing.T, name, want string, within time.Duration) {
	t.Helper()

	deadline := time.Now().Add(within)
	var last string
	for time.Now().Before(deadline) {
		out, _, code := e.run("box", "list")
		if code == 0 {
			last = out
			if strings.Contains(out, want) {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("沙箱 %q 没有在 %s 内变成 %q，最后看到的是:\n%s", name, within, want, last)
}

// readAll reads a response's body.
func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读回答失败: %v", err)
	}
	resp.Body.Close()
	return string(raw)
}

// boxID is the id of a box with that name.
//
// A name may be used twice, so the first one is the answer: the test asks
// for the id because the name is not enough.
func (e *e2e) boxID(t *testing.T, name string) string {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+e.statePath)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	var id string
	if err := db.QueryRow(`SELECT id FROM boxes WHERE name = ? ORDER BY id LIMIT 1`, name).Scan(&id); err != nil {
		t.Fatalf("读数据库失败: %v", err)
	}
	return id
}

// queryOne is one number out of the database.
//
// It is how an operator looks at the platform's data: the database is
// open, and the question is asked in SQL.
func (e *e2e) queryOne(t *testing.T, query string, args ...any) int {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+e.statePath)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("读数据库失败: %v", err)
	}
	return n
}
