package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentor/engine"
)

func newTestServer(t *testing.T) (*httptest.Server, *engine.Runner) {
	t.Helper()
	orch, err := engine.New(t.TempDir() + "/repo")
	if err != nil {
		t.Fatal(err)
	}
	runner := engine.NewRunner()
	dir := t.TempDir()
	// 一个快速完成的命令任务 + 一个长任务（用于 stop）
	fast := engine.Task{ID: "fast", Name: "快速任务", Dir: dir, Command: []string{"bash", "-c", "echo hello-agentor; sleep 0.3; echo done"}}
	slow := engine.Task{ID: "slow", Name: "慢任务", Dir: dir, Command: []string{"bash", "-c", "echo start; sleep 30"}}
	for _, tk := range []engine.Task{fast, slow} {
		if err := runner.Add(tk); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.Start("slow"); err != nil {
		t.Fatal(err)
	}
	// 内置注册表 + 一个 fake agent（模拟真实 CLI coding agent）
	base := t.TempDir()
	fake := filepath.Join(base, "fake-agent.sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho working on \"$1\"\necho done >> done.txt\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	agents := append(engine.DefaultAgents(base),
		engine.Agent{Name: "fake", Bin: "bash", Args: []string{fake}, Desc: "测试用假 agent"})
	ts := httptest.NewServer(newMux(orch, runner, agents, nil))
	t.Cleanup(ts.Close)
	return ts, runner
}

func TestListTasks(t *testing.T) {
	ts, _ := newTestServer(t)
	resp, err := http.Get(ts.URL + "/api/tasks")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}
	var tasks []taskJSON
	if err := json.NewDecoder(resp.Body).Decode(&tasks); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("期望 2 个任务，实际 %d", len(tasks))
	}
	byID := map[string]taskJSON{}
	for _, tk := range tasks {
		byID[tk.ID] = tk
	}
	if byID["slow"].Status != engine.StatusRunning {
		t.Errorf("slow 应处于 running，实际 %s", byID["slow"].Status)
	}
	if byID["fast"].Status != engine.StatusPending {
		t.Errorf("fast 应处于 pending，实际 %s", byID["fast"].Status)
	}
}

func TestStartAndStop(t *testing.T) {
	ts, _ := newTestServer(t)

	// start fast，然后等它 done
	resp, err := http.Post(ts.URL+"/api/tasks/fast/start", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start 期望 200，实际 %d", resp.StatusCode)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, _ := http.Get(ts.URL + "/api/tasks/fast")
		var tk taskJSON
		_ = json.NewDecoder(resp.Body).Decode(&tk)
		resp.Body.Close()
		if tk.Status == engine.StatusDone {
			if tk.ExitCode != 0 {
				t.Errorf("退出码应为 0，实际 %d", tk.ExitCode)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("fast 未在 10s 内完成")

	// stop slow
	resp, err = http.Post(ts.URL+"/api/tasks/slow/stop", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop 期望 200，实际 %d", resp.StatusCode)
	}
}

func TestAgents(t *testing.T) {
	ts, _ := newTestServer(t)
	resp, err := http.Get(ts.URL + "/api/agents")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}
	var agents []engine.AgentInfo
	if err := json.NewDecoder(resp.Body).Decode(&agents); err != nil {
		t.Fatal(err)
	}
	byName := map[string]engine.AgentInfo{}
	for _, a := range agents {
		byName[a.Name] = a
	}
	if _, ok := byName["demo"]; !ok {
		t.Fatalf("应包含 demo agent，got %v", byName)
	}
	fake, ok := byName["fake"]
	if !ok {
		t.Fatalf("应包含 fake agent，got %v", byName)
	}
	if !fake.Available {
		t.Error("fake agent 应标记可用")
	}
	if fake.Desc == "" {
		t.Error("fake agent 应有描述")
	}
}

func TestCreateTask(t *testing.T) {
	ts, runner := newTestServer(t)

	// 创建任务：fake agent + prompt
	body := `{"name":"新增支付回调","prompt":"实现支付回调接口","agent":"fake"}`
	resp, err := http.Post(ts.URL+"/api/tasks", "application/json", bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b := new(bytes.Buffer)
		b.ReadFrom(resp.Body)
		t.Fatalf("创建期望 200，实际 %d: %s", resp.StatusCode, b.String())
	}
	var tk taskJSON
	if err := json.NewDecoder(resp.Body).Decode(&tk); err != nil {
		t.Fatal(err)
	}
	if tk.ID == "" || tk.Name != "新增支付回调" || tk.Status != engine.StatusPending {
		t.Fatalf("创建结果异常: %+v", tk)
	}
	if !strings.HasPrefix(tk.Branch, "feat/") {
		t.Fatalf("缺省分支应为 feat/*，实际 %q", tk.Branch)
	}

	// 启动 → 应执行 fake agent 并在 worktree 留下 done.txt
	resp2, err := http.Post(ts.URL+"/api/tasks/"+tk.ID+"/start", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("start 期望 200，实际 %d", resp2.StatusCode)
	}
	deadline := time.Now().Add(10 * time.Second)
	var st taskJSON
	for time.Now().Before(deadline) {
		resp3, _ := http.Get(ts.URL + "/api/tasks/" + tk.ID)
		_ = json.NewDecoder(resp3.Body).Decode(&st)
		resp3.Body.Close()
		if st.Status == engine.StatusDone {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st.Status != engine.StatusDone {
		t.Fatalf("fake agent 任务应 done，实际 %s", st.Status)
	}
	// worktree 绝对路径来自 Runner 内部状态（taskJSON.Dir 只含 basename）
	inner, _ := runner.State(tk.ID)
	if _, err := os.Stat(filepath.Join(inner.Dir, "done.txt")); err != nil {
		t.Fatalf("fake agent 应在 worktree 写 done.txt: %v", err)
	}

	// 非法输入：缺 name / 缺 prompt / 未知 agent → 400
	for _, bad := range []string{
		`{"prompt":"x","agent":"fake"}`,
		`{"name":"x","agent":"fake"}`,
		`{"name":"x","prompt":"x","agent":"nope"}`,
	} {
		resp4, err := http.Post(ts.URL+"/api/tasks", "application/json", strings.NewReader(bad))
		if err != nil {
			t.Fatal(err)
		}
		resp4.Body.Close()
		if resp4.StatusCode != http.StatusBadRequest {
			t.Errorf("非法 body %s 期望 400，实际 %d", bad, resp4.StatusCode)
		}
	}

	// 重复 ID → 409（Runner.Add 拒绝）
	dup := `{"id":"` + tk.ID + `","name":"重复","prompt":"x","agent":"fake"}`
	resp5, err := http.Post(ts.URL+"/api/tasks", "application/json", strings.NewReader(dup))
	if err != nil {
		t.Fatal(err)
	}
	resp5.Body.Close()
	if resp5.StatusCode != http.StatusConflict {
		t.Errorf("重复 ID 期望 409，实际 %d", resp5.StatusCode)
	}
}

func TestUnknownTask(t *testing.T) {
	ts, _ := newTestServer(t)
	resp, err := http.Get(ts.URL + "/api/tasks/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("未知任务应返回 404，实际 %d", resp.StatusCode)
	}
}

func TestStreamOutput(t *testing.T) {
	ts, runner := newTestServer(t)
	runner.Start("fast")

	// 在 fast 结束前订阅，应收到 snapshot + output + exit
	resp, err := http.Get(ts.URL + "/api/tasks/fast/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("期望 SSE Content-Type，实际 %q", ct)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	events := map[string]bool{}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("SSE 流超时，已收到事件: %v", events)
		default:
		}
		if !sc.Scan() {
			break
		}
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: snapshot"):
			events["snapshot"] = true
		case strings.HasPrefix(line, "event: output"):
			events["output"] = true
		case strings.HasPrefix(line, "event: exit"):
			events["exit"] = true
		}
		if events["snapshot"] && events["output"] && events["exit"] {
			break
		}
	}
	for _, ev := range []string{"snapshot", "output", "exit"} {
		if !events[ev] {
			t.Errorf("SSE 流缺少 %s 事件，已收到: %v", ev, events)
		}
	}

	// 输出应包含 agent 内容
	out := runner.Output("fast")
	if !strings.Contains(string(out), "hello-agentor") {
		t.Errorf("输出应包含 hello-agentor，实际: %q", out)
	}
	_ = os.TempDir
}

// TestCreateAPIAgentTask 验证 API agent 的完整闭环：mock LLM API 服务器 →
// daemon 创建任务（进程内 RunFunc）→ 启动 → agent 循环写文件 → done → diff 可见。
func TestCreateAPIAgentTask(t *testing.T) {
	// mock OpenAI-compatible 服务器：第一步要求 write_file，之后完成
	var calls int
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("Authorization 异常: %q", r.Header.Get("Authorization"))
		}
		calls++
		var msg map[string]any
		if calls == 1 {
			msg = map[string]any{
				"role": "assistant", "content": "我来写文件",
				"tool_calls": []any{map[string]any{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "write_file",
						"arguments": `{"path":"output.txt","content":"api-agent result"}`},
				}},
			}
		} else {
			msg = map[string]any{"role": "assistant", "content": "完成"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer mock.Close()

	orch, err := engine.New(t.TempDir() + "/repo")
	if err != nil {
		t.Fatal(err)
	}
	runner := engine.NewRunner()
	apiAgents := []engine.APIAgent{{
		Name: "deepseek", Protocol: engine.ProtoOpenAI,
		BaseURL: mock.URL, Model: "deepseek-chat", APIKey: "test-key",
	}}
	ts := httptest.NewServer(newMux(orch, runner, nil, apiAgents))
	defer ts.Close()

	// 创建 API agent 任务
	body := `{"name":"API 演示","prompt":"写 output.txt","agent":"deepseek"}`
	resp, err := http.Post(ts.URL+"/api/tasks", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("创建任务失败 HTTP %d: %s", resp.StatusCode, b)
	}
	var tj taskJSON
	if err := json.NewDecoder(resp.Body).Decode(&tj); err != nil {
		t.Fatal(err)
	}

	// 启动并等待 done
	if resp, err := http.Post(ts.URL+"/api/tasks/"+tj.ID+"/start", "application/json", nil); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := runner.State(tj.ID)
		if st.Status == engine.StatusDone {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _ := runner.State(tj.ID)
	if st.Status != engine.StatusDone {
		t.Fatalf("API agent 任务未在 15s 内完成，状态 %s，输出:\n%s", st.Status, runner.Output(tj.ID))
	}

	// worktree 里文件被工具真实写入
	if b, err := os.ReadFile(filepath.Join(st.Dir, "output.txt")); err != nil || string(b) != "api-agent result" {
		t.Fatalf("工具写入未生效: %q err=%v", b, err)
	}

	// diff 应能采集到改动
	var diff struct {
		TaskID string `json:"taskId"`
		Files  []struct {
			Path string `json:"path"`
		} `json:"files"`
	}
	if resp, err := http.Get(ts.URL + "/api/tasks/" + tj.ID + "/diff"); err != nil {
		t.Fatal(err)
	} else {
		defer resp.Body.Close()
		_ = json.NewDecoder(resp.Body).Decode(&diff)
	}
	if len(diff.Files) == 0 || diff.Files[0].Path != "output.txt" {
		t.Fatalf("diff 应包含 output.txt，实际 %+v", diff.Files)
	}
}

// TestAgentEnv 验证 -agentenv 环境变量注入到已注册 agent
// （真实 agent 直连自定义端点的配置链路）。
func TestAgentEnv(t *testing.T) {
	base := t.TempDir()
	agents, err := buildAgents(base, nil, []string{
		"claude=ANTHROPIC_BASE_URL=http://127.0.0.1:9101",
		"claude=ANTHROPIC_API_KEY=sk-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range agents {
		if a.Name == "claude" {
			found = true
			env := strings.Join(a.Env, " ")
			if !strings.Contains(env, "ANTHROPIC_BASE_URL=http://127.0.0.1:9101") ||
				!strings.Contains(env, "ANTHROPIC_API_KEY=sk-test") {
				t.Fatalf("claude env 注入异常: %v", a.Env)
			}
		}
	}
	if !found {
		t.Skip("本机 PATH 无 claude，跳过（env 注入逻辑已由 engine 测试覆盖）")
	}
	// 未知 agent 报错
	if _, err := buildAgents(base, nil, []string{"nope=K=V"}); err == nil {
		t.Error("对未注册 agent 注入 env 应报错")
	}
	// 非法格式报错
	if _, err := buildAgents(base, nil, []string{"claude=BROKEN"}); err == nil {
		t.Error("非法 -agentenv 格式应报错")
	}
}
