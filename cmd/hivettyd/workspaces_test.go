package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

func mustJSON(v any) []byte { return server.MustJSON(v) }

func dialWS(t *testing.T, ts *httptest.Server, wid string) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) +
		"/api/v1/workspaces/" + wid + "/terminals/agent/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	c.SetReadLimit(8 << 20)
	return c
}

func readReady(t *testing.T, c *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	typ, data, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageText {
		t.Fatalf("期望 ready 文本帧，typ=%v err=%v", typ, err)
	}
	var msg map[string]any
	json.Unmarshal(data, &msg)
	if msg["type"] != "ready" {
		t.Fatalf("期望 type=ready，实际 %v", msg)
	}
}

func newV3TestServer(t *testing.T) (*httptest.Server, *engine.WorkspaceManager) {
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agents := []engine.Agent{
		{Name: "test-sh", Bin: "sh", Desc: "测试用 sh"},
	}
	wm := engine.NewWorkspaceManager(orch, agents)
	t.Cleanup(wm.CloseAll)
	mux := server.NewStandaloneMux(orch, wm)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, wm
}

// TestWSAttachSh 起一个 sh 工作区，WS attach，发 input 命令，验证收到输出。
func TestWSAttachSh(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	c := dialWS(t, ts, s.ID)
	defer c.CloseNow()
	readReady(t, c)
	c.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo ws-hello\n",
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(data), "ws-hello") {
			return
		}
	}
}

// TestWSReconnectAlive：attach → 断开 → 再 attach，会话仍存活且输入回显。
func TestWSReconnectAlive(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	// 第一次 attach
	c1 := dialWS(t, ts, s.ID)
	readReady(t, c1)
	c1.CloseNow()

	// 等一下让 daemon 清理
	time.Sleep(200 * time.Millisecond)

	// 第二次 attach
	c2 := dialWS(t, ts, s.ID)
	defer c2.CloseNow()
	readReady(t, c2)
	c2.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo after-reconnect\n",
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		typ, data, err := c2.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(data), "after-reconnect") {
			return
		}
	}
}

// TestWSLargeScrollback：sh 输出 200KB，WS attach 应能完整回放（>64KB）。
func TestWSLargeScrollback(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}
	c := dialWS(t, ts, s.ID)
	defer c.CloseNow()
	readReady(t, c)

	// 发命令生成 200KB 输出
	c.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "head -c 200000 /dev/zero | tr '\\0' x\n",
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var total int
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if typ == websocket.MessageBinary {
			total += len(data)
			// 200KB 输出 ≈ 200000 字符 + 命令回显
			if total > 180000 {
				return
			}
		}
	}
}

// TestWSDualClient：两个客户端同时 attach，A 输入两端都看到，A resize B 收到 echo。
func TestWSDualClient(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}
	cA := dialWS(t, ts, s.ID)
	defer cA.CloseNow()
	readReady(t, cA)

	cB := dialWS(t, ts, s.ID)
	defer cB.CloseNow()
	readReady(t, cB)

	// A 发 resize，B 应收到 resize_echo
	cA.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "resize", "cols": 100, "rows": 40,
	}))

	// A 发 input，两端都应收到 dual-sync 回显
	cA.Write(context.Background(), websocket.MessageText, mustJSON(map[string]any{
		"type": "input", "data": "echo dual-sync\n",
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	sawEchoA, sawEchoB, sawResizeEcho := false, false, false
	for !(sawEchoA && sawEchoB && sawResizeEcho) {
		readOne := func(c *websocket.Conn, which string) {
			cctx, ccancel := context.WithTimeout(ctx, 1*time.Second)
			defer ccancel()
			typ, data, err := c.Read(cctx)
			if err != nil {
				return
			}
			s := string(data)
			if strings.Contains(s, "dual-sync") {
				if which == "A" {
					sawEchoA = true
				} else {
					sawEchoB = true
				}
			}
			if typ == websocket.MessageText {
				var msg map[string]any
				json.Unmarshal(data, &msg)
				if msg["type"] == "resize_echo" {
					if msg["cols"].(float64) != 100 || msg["rows"].(float64) != 40 {
						t.Fatalf("resize_echo 尺寸不对: %v", msg)
					}
					sawResizeEcho = true
				}
			}
		}
		readOne(cA, "A")
		readOne(cB, "B")
		select {
		case <-ctx.Done():
			t.Fatalf("超时: echoA=%v echoB=%v resizeEcho=%v", sawEchoA, sawEchoB, sawResizeEcho)
		default:
		}
	}
}

func TestWorkspaceMultiTerminalDiffSendBackMergeAndArchive(t *testing.T) {
	ts, sm := newV3TestServer(t)

	// 1. 新建 worktree 工作区
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "wt", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	// 2. 新开辅助终端，并通过指定 tid 的 WS 独立通信
	resp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals", "application/json",
		strings.NewReader(`{"role":"shell","title":"aux"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("AddTerminal HTTP err=%v resp=%v", err, resp)
	}
	var term server.TerminalJSON
	_ = json.NewDecoder(resp.Body).Decode(&term)
	resp.Body.Close()

	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) +
		"/api/v1/workspaces/" + s.ID + "/terminals/" + term.ID + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Dial aux term: %v", err)
	}
	readReady(t, c)
	_ = c.Write(ctx, websocket.MessageText, mustJSON(map[string]any{"type": "input", "data": "echo aux-ok\n"}))
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("Read aux: %v", err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(data), "aux-ok") {
			break
		}
	}
	_ = c.CloseNow()

	// 关闭辅助终端
	delTermReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals/"+term.ID, nil)
	delTermResp, err := http.DefaultClient.Do(delTermReq)
	if err != nil || delTermResp.StatusCode != http.StatusOK {
		t.Fatalf("Delete terminal 失败: err=%v resp=%v", err, delTermResp)
	}
	delTermResp.Body.Close()

	// 3. 在 worktree 写改动 → 脏目录归档应返回 409 dirty_worktree
	fpath := filepath.Join(s.Dir, "work.txt")
	if err := os.WriteFile(fpath, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	archReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/workspaces/"+s.ID, nil)
	archResp, err := http.DefaultClient.Do(archReq)
	if err != nil {
		t.Fatal(err)
	}
	if archResp.StatusCode != http.StatusConflict {
		t.Fatalf("脏 worktree 归档应 409，实际 %d", archResp.StatusCode)
	}
	var errBody map[string]any
	_ = json.NewDecoder(archResp.Body).Decode(&errBody)
	archResp.Body.Close()
	if errBody["error"] != "dirty_worktree" {
		t.Fatalf("期望 dirty_worktree，实际 %v", errBody)
	}

	// 4. Diff + SendBack + Hook + Review + Merge
	diffResp, err := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID + "/diff")
	if err != nil || diffResp.StatusCode != http.StatusOK {
		t.Fatalf("diff 失败: %v", err)
	}
	diffResp.Body.Close()

	sbResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/send-back", "application/json",
		strings.NewReader(`{"comments":[{"file":"work.txt","line":1,"body":"补注释"}],"note":"请改","submit":false}`))
	if err != nil || sbResp.StatusCode != http.StatusOK {
		t.Fatalf("send-back 失败: err=%v resp=%v", err, sbResp)
	}
	var afterSB server.WorkspaceJSON
	_ = json.NewDecoder(sbResp.Body).Decode(&afterSB)
	sbResp.Body.Close()
	if afterSB.Epoch != 2 || afterSB.ReviewState != engine.ReviewRejected {
		t.Fatalf("send-back 后状态异常: %+v", afterSB)
	}

	// hook 上报状态（epoch 2，优先使用 workspace_id）
	hkResp, err := http.Post(ts.URL+"/api/v1/hook", "application/json",
		bytes.NewBuffer(mustJSON(map[string]any{"workspace_id": s.ID, "epoch": 2, "state": "blocked", "detail": "确认"})))
	if err != nil || hkResp.StatusCode != http.StatusOK {
		t.Fatalf("hook 失败: %v", err)
	}
	hkResp.Body.Close()

	// 未 approve 不能 merge
	mFail, _ := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/merge", "application/json", nil)
	if mFail.StatusCode != http.StatusConflict {
		t.Fatalf("未 approve 合并应 409，实际 %d", mFail.StatusCode)
	}
	mFail.Body.Close()

	// approve 后合并成功，worktree 干净后可归档
	rvResp, _ := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/review", "application/json",
		strings.NewReader(`{"verdict":"approve","note":"LGTM"}`))
	rvResp.Body.Close()
	mOK, _ := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/merge", "application/json", nil)
	if mOK.StatusCode != http.StatusOK {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(mOK.Body)
		t.Fatalf("merge 期望 200，实际 %d: %s", mOK.StatusCode, b.String())
	}
	mOK.Body.Close()

	archReq2, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/workspaces/"+s.ID, nil)
	archResp2, _ := http.DefaultClient.Do(archReq2)
	if archResp2.StatusCode != http.StatusOK {
		t.Fatalf("合并后干净归档期望 200，实际 %d", archResp2.StatusCode)
	}
	archResp2.Body.Close()
}

func TestControlPlaneHTTPAndSSEStream(t *testing.T) {
	ts, sm := newV3TestServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/v1/events: %v", err)
	}
	defer sseResp.Body.Close()
	if ct := sseResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("SSE Content-Type 异常: %q", ct)
	}

	evLineCh := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			evLineCh <- sc.Text()
		}
		close(evLineCh)
	}()

	// 读取初始 ready 帧
	sawReady := false
	for !sawReady {
		select {
		case ln, ok := <-evLineCh:
			if !ok {
				t.Fatal("SSE 流提前关闭")
			}
			if strings.HasPrefix(ln, "event: ready") {
				sawReady = true
			}
		case <-ctx.Done():
			t.Fatal("超时未收到 SSE ready")
		}
	}

	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "sse-ctrl", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	// 验证 SSE 收到 workspace.created
	sawCreated := false
	for !sawCreated {
		select {
		case ln, ok := <-evLineCh:
			if !ok {
				t.Fatal("SSE 流提前关闭")
			}
			if strings.Contains(ln, `"type":"workspace.created"`) && strings.Contains(ln, s.ID) {
				sawCreated = true
			}
		case <-ctx.Done():
			t.Fatal("超时未收到 workspace.created SSE 事件")
		}
	}

	// POST /input -> POST /wait -> GET /output -> POST /restart (JSON options)
	inResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals/agent/input", "application/json",
		strings.NewReader(`{"data":"printf 'SSE_HTTP_%s\\n' OK","submit":true}`))
	if err != nil || inResp.StatusCode != http.StatusOK {
		t.Fatalf("POST input 失败: err=%v resp=%v", err, inResp)
	}
	inResp.Body.Close()

	waitResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals/agent/wait", "application/json",
		strings.NewReader(`{"states":["working","done","idle"],"pattern":"SSE_HTTP_OK","timeout_seconds":4}`))
	if err != nil || waitResp.StatusCode != http.StatusOK {
		t.Fatalf("POST wait 失败: err=%v resp=%v", err, waitResp)
	}
	var wRes engine.WaitResult
	_ = json.NewDecoder(waitResp.Body).Decode(&wRes)
	waitResp.Body.Close()
	if !wRes.Matched || !strings.Contains(wRes.Output, "SSE_HTTP_OK") {
		t.Fatalf("wait 结果异常: %+v", wRes)
	}

	outResp, err := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID + "/output?lines=30")
	if err != nil || outResp.StatusCode != http.StatusOK {
		t.Fatalf("GET output 失败: err=%v resp=%v", err, outResp)
	}
	var tOut engine.TerminalOutput
	_ = json.NewDecoder(outResp.Body).Decode(&tOut)
	outResp.Body.Close()
	if !strings.Contains(tOut.Text, "SSE_HTTP_OK") {
		t.Fatalf("output 内容缺少 SSE_HTTP_OK: %+v", tOut)
	}

	rstResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/restart", "application/json",
		strings.NewReader(`{"resume":false}`))
	if err != nil || rstResp.StatusCode != http.StatusOK {
		t.Fatalf("POST restart 失败: err=%v resp=%v", err, rstResp)
	}
	rstResp.Body.Close()
}

func TestWorkspacePatchNotifyAndRead(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "orig", Agent: "test-sh", Kind: engine.WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}

	// PATCH rename + status_text
	patchReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/workspaces/"+s.ID,
		strings.NewReader(`{"name":"前端服务","status_text":"vite :5173"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH 失败: err=%v resp=%v", err, patchResp)
	}
	var sj server.WorkspaceJSON
	_ = json.NewDecoder(patchResp.Body).Decode(&sj)
	patchResp.Body.Close()
	if sj.Name != "前端服务" || sj.StatusText != "vite :5173" {
		t.Fatalf("PATCH 后字段异常: %+v", sj)
	}

	// 清除 status_text
	clrReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/workspaces/"+s.ID,
		strings.NewReader(`{"status_text":""}`))
	clrReq.Header.Set("Content-Type", "application/json")
	clrResp, err := http.DefaultClient.Do(clrReq)
	if err != nil || clrResp.StatusCode != http.StatusOK {
		t.Fatalf("清除 status_text 失败: err=%v resp=%v", err, clrResp)
	}
	sj = server.WorkspaceJSON{}
	_ = json.NewDecoder(clrResp.Body).Decode(&sj)
	clrResp.Body.Close()
	if sj.StatusText != "" || sj.Name != "前端服务" {
		t.Fatalf("清除 status_text 后字段异常: %+v", sj)
	}

	// POST /notify & POST /read
	nResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/notify", "application/json",
		strings.NewReader(`{"title":"Claude","body":"需要审批"}`))
	if err != nil || nResp.StatusCode != http.StatusOK {
		t.Fatalf("notify 失败: err=%v resp=%v", err, nResp)
	}
	sj = server.WorkspaceJSON{}
	_ = json.NewDecoder(nResp.Body).Decode(&sj)
	nResp.Body.Close()
	if sj.UnreadCount != 1 || sj.LastNotify == nil || sj.LastNotify.Body != "需要审批" {
		t.Fatalf("notify 后字段异常: %+v", sj)
	}

	rResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/read", "application/json", nil)
	if err != nil || rResp.StatusCode != http.StatusOK {
		t.Fatalf("read 失败: err=%v resp=%v", err, rResp)
	}
	sj = server.WorkspaceJSON{}
	_ = json.NewDecoder(rResp.Body).Decode(&sj)
	rResp.Body.Close()
	if sj.UnreadCount != 0 {
		t.Fatalf("read 后 unread_count 应为 0，实际 %d", sj.UnreadCount)
	}

	// POST /terminals 支持携带 dir 参数
	subDir := filepath.Join(t.TempDir(), "nested-ws")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subDir, _ = filepath.EvalSymlinks(subDir)
	addReq, _ := json.Marshal(map[string]string{"role": "shell", "title": "sub", "dir": subDir})
	tResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals", "application/json", bytes.NewReader(addReq))
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("AddTerminalInDir HTTP 失败: err=%v resp=%v", err, tResp)
	}
	var added server.TerminalJSON
	_ = json.NewDecoder(tResp.Body).Decode(&added)
	tResp.Body.Close()
	if added.ID == "" {
		t.Fatalf("期望返回新建终端 ID，实际 %+v", added)
	}
	tm, err := s.Terminal(added.ID)
	if err != nil {
		t.Fatalf("获取终端失败: %v", err)
	}
	_, _ = tm.PTY.Write([]byte("printf '\\033]7;file://localhost'\"$PWD\"'\\007'\n"))
	deadline := time.Now().Add(3 * time.Second)
	gotSub := false
	for time.Now().Before(deadline) {
		gResp, gErr := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID + "/terminals")
		if gErr == nil {
			var list []server.TerminalJSON
			_ = json.NewDecoder(gResp.Body).Decode(&list)
			gResp.Body.Close()
			for _, it := range list {
				if it.ID == added.ID && it.Cwd == subDir {
					gotSub = true
					break
				}
			}
		}
		if gotSub {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !gotSub {
		t.Fatalf("期望新终端 cwd 落在 %q，实际超时未观测到", subDir)
	}
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/workspaces/"+s.ID+"/terminals/"+added.ID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("清理辅助终端失败: err=%v resp=%v", err, delResp)
	}
	delResp.Body.Close()

	// POST /api/v1/hook 完整 HookEvent（workspace_id + agent + notify + clear_read + clear_notify）
	hkBody := mustJSON(map[string]any{
		"workspace_id": s.ID,
		"state":        "working",
		"detail":       "Running Bash",
		"agent":        "claude",
		"notify":       true,
		"title":        "Claude",
		"body":         "确认执行 Bash",
	})
	hkResp, err := http.Post(ts.URL+"/api/v1/hook", "application/json", bytes.NewReader(hkBody))
	if err != nil || hkResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /hook 失败: err=%v resp=%v", err, hkResp)
	}
	hkResp.Body.Close()

	gResp, err := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(gResp.Body).Decode(&sj)
	gResp.Body.Close()
	if sj.AgentState != "working" || sj.DetectedAgent != "claude" || sj.StateReason.Detail != "Running Bash" || sj.UnreadCount != 1 || sj.LastNotify == nil {
		t.Fatalf("hook 上报后工作区视图异常: %+v", sj)
	}

	clrHook := mustJSON(map[string]any{
		"workspace_id": s.ID,
		"state":        "idle",
		"detail":       "Task completed",
		"clear_read":   true,
		"clear_notify": true,
	})
	clrResp2, err := http.Post(ts.URL+"/api/v1/hook", "application/json", bytes.NewReader(clrHook))
	if err != nil || clrResp2.StatusCode != http.StatusOK {
		t.Fatalf("清除 hook 失败: err=%v resp=%v", err, clrResp2)
	}
	clrResp2.Body.Close()
	gResp2, _ := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID)
	sj = server.WorkspaceJSON{}
	_ = json.NewDecoder(gResp2.Body).Decode(&sj)
	gResp2.Body.Close()
	if sj.AgentState != "idle" || len(sj.Terminals) == 0 || sj.Terminals[0].AgentState != "idle" || sj.UnreadCount != 0 || sj.LastNotify != nil {
		t.Fatalf("clear_read/clear_notify 后异常: %+v", sj)
	}
}

func TestWorkspaceRunAndOSC7501Status(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "run-http", Agent: "test-sh", Kind: engine.WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}

	// 1. POST /api/v1/workspaces/{wid}/run (wait=true, split=vertical)
	runBody := mustJSON(map[string]any{
		"shell_cmd":       "printf 'HTTP_RUN_%s\\n' DONE && exit 3",
		"split":           "vertical",
		"wait":            true,
		"timeout_seconds": 5,
	})
	runResp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/run", "application/json", bytes.NewReader(runBody))
	if err != nil || runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /run 失败: err=%v resp=%v", err, runResp)
	}
	var rr map[string]any
	_ = json.NewDecoder(runResp.Body).Decode(&rr)
	runResp.Body.Close()
	if rr["exited"] != true || int(rr["exit_code"].(float64)) != 3 || rr["split"] != "vertical" || !strings.Contains(rr["output"].(string), "HTTP_RUN_DONE") {
		t.Fatalf("POST /run 响应异常: %+v", rr)
	}

	// 2. 通过 PTY 发送 OSC 7501，在 GET /api/v1/workspaces 中可观测 status_kind / status_progress / state=blocked
	tm, err := s.Terminal(engine.MainTerminalID)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tm.PTY.Write([]byte("printf '\\033]7501;state=blocked:kind=question:progress=80:app=codex\\007'\n"))

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		resp, gErr := http.Get(ts.URL + "/api/v1/workspaces/" + s.ID)
		if gErr == nil {
			var sj server.WorkspaceJSON
			_ = json.NewDecoder(resp.Body).Decode(&sj)
			resp.Body.Close()
			if sj.AgentState == "blocked" && sj.StatusKind == "question" && sj.StatusProgress != nil && *sj.StatusProgress == 80 {
				return
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("GET /workspaces 未反映 OSC 7501 blocked(question) progress=80")
}

// POST /notify 带 "push": false 时只在 Mac 上记一条通知，不推到手机（Mac 上的界面转述它显示过的通知时用）。
func TestNotifyEndpointCanSkipPush(t *testing.T) {
	ts, sm := newV3TestServer(t)
	s, err := sm.Create(engine.CreateWorkspaceRequest{Name: "n", Agent: "test-sh", Kind: engine.WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	events, unsub := sm.SubscribeEvents()
	defer unsub()
	for _, c := range []struct {
		body string
		push bool
	}{
		{`{"title":"构建","body":"通过了"}`, true},
		{`{"title":"构建","body":"又通过了","push":false}`, false},
	} {
		resp, err := http.Post(ts.URL+"/api/v1/workspaces/"+s.ID+"/notify", "application/json", strings.NewReader(c.body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("notify 失败: err=%v resp=%v", err, resp)
		}
		resp.Body.Close()
		deadline := time.After(3 * time.Second)
	wait:
		for {
			select {
			case ev := <-events:
				if ev.Type == engine.EventNotification && ev.WorkspaceID == s.ID {
					if ev.Data["push"] != c.push {
						t.Fatalf("%s：push 应为 %v，实际 %v", c.body, c.push, ev.Data)
					}
					break wait
				}
			case <-deadline:
				t.Fatalf("%s：等不到通知事件", c.body)
			}
		}
	}
}
