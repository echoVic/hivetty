package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAPIAgentSpec(t *testing.T) {
	ag, err := ParseAPIAgentSpec("deepseek=openai:deepseek-chat:https://api.deepseek.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if ag.Name != "deepseek" || ag.Protocol != ProtoOpenAI || ag.Model != "deepseek-chat" {
		t.Fatalf("解析异常: %+v", ag)
	}
	if ag.BaseURL != "https://api.deepseek.com/v1" {
		t.Fatalf("baseURL 异常: %q", ag.BaseURL)
	}

	ag, err = ParseAPIAgentSpec("claude-api=anthropic:claude-sonnet-4-20250514:https://api.anthropic.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if ag.Protocol != ProtoAnthropic {
		t.Fatalf("协议异常: %+v", ag)
	}
	// baseURL 带端口也能完整保留
	ag, err = ParseAPIAgentSpec("local=openai:qwen2.5:http://127.0.0.1:8000/v1")
	if err != nil {
		t.Fatal(err)
	}
	if ag.BaseURL != "http://127.0.0.1:8000/v1" {
		t.Fatalf("带端口 baseURL 异常: %q", ag.BaseURL)
	}

	for _, bad := range []string{"", "no-equal", "x=bad", "x=bad:onlyproto", "x=bad:model:nourl"} {
		if _, err := ParseAPIAgentSpec(bad); err == nil {
			t.Errorf("规格 %q 应解析失败", bad)
		}
	}
	// 未知协议拒绝
	if _, err := ParseAPIAgentSpec("x=foo:m:http://x/v1"); err == nil {
		t.Error("未知协议应拒绝")
	}
}

func TestRunOpenAI(t *testing.T) {
	work := newGitWorktree(t)

	// mock OpenAI server：按请求序号返回「工具调用→工具调用→纯文本完成」
	var calls []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("路径异常: %s", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["model"] != "deepseek-chat" {
			t.Errorf("model 异常: %v", body["model"])
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("Authorization 异常: %q", r.Header.Get("Authorization"))
		}
		calls = append(calls, body)
		step := len(calls)
		var msg map[string]any
		switch step {
		case 1:
			msg = map[string]any{
				"role": "assistant", "content": "先写个文件",
				"tool_calls": []any{map[string]any{
					"id": "call-1", "type": "function",
					"function": map[string]any{"name": "write_file",
						"arguments": `{"path":"hello.txt","content":"hi from api agent"}`},
				}},
			}
		case 2:
			msg = map[string]any{
				"role": "assistant", "content": "看看仓库状态",
				"tool_calls": []any{map[string]any{
					"id": "call-2", "type": "function",
					"function": map[string]any{"name": "run_command",
						"arguments": `{"command":"git status --short"}`},
				}},
			}
		default:
			msg = map[string]any{"role": "assistant", "content": "任务完成：已写入 hello.txt"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := RunAgent(context.Background(), &APIAgent{
		Name: "deepseek", Protocol: ProtoOpenAI,
		BaseURL: srv.URL + "/v1", Model: "deepseek-chat", APIKey: "test-key",
	}, RunOptions{Prompt: "新增 hello.txt", Dir: work, Out: &out})
	if err != nil {
		t.Fatal(err)
	}

	// 文件被工具真实写入
	b, err := os.ReadFile(filepath.Join(work, "hello.txt"))
	if err != nil || string(b) != "hi from api agent" {
		t.Fatalf("write_file 未生效: %q err=%v", b, err)
	}
	// 输出流记录了三步日志
	log := out.String()
	for _, want := range []string{"第 1 步", "write_file(", "工具结果", "第 3 步", "完成"} {
		if !strings.Contains(log, want) {
			t.Errorf("输出流缺少 %q，实际:\n%s", want, log)
		}
	}
	// 第二次请求应包含 tool 消息回喂
	if len(calls) < 2 {
		t.Fatalf("应至少 2 次请求，实际 %d", len(calls))
	}
	msgs2 := calls[1]["messages"].([]any)
	last := msgs2[len(msgs2)-1].(map[string]any)
	if last["role"] != "tool" || last["tool_call_id"] != "call-1" {
		t.Errorf("工具结果回喂格式异常: %+v", last)
	}
}

func TestRunAnthropic(t *testing.T) {
	work := newGitWorktree(t)

	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("路径异常: %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("认证头异常: x-api-key=%q", r.Header.Get("x-api-key"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "claude-sonnet-4-20250514" {
			t.Errorf("model 异常: %v", body["model"])
		}
		calls++
		var content []any
		if calls == 1 {
			content = []any{map[string]any{
				"type": "text", "text": "我先写个文件",
			}, map[string]any{
				"type": "tool_use", "id": "tu-1", "name": "write_file",
				"input": map[string]any{"path": "note.md", "content": "anthropic wrote this"},
			}}
		} else {
			content = []any{map[string]any{"type": "text", "text": "完成"}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": content})
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := RunAgent(context.Background(), &APIAgent{
		Name: "claude-api", Protocol: ProtoAnthropic,
		BaseURL: srv.URL + "/v1", Model: "claude-sonnet-4-20250514", APIKey: "test-key",
	}, RunOptions{Prompt: "写个 note", Dir: work, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(work, "note.md"))
	if err != nil || string(b) != "anthropic wrote this" {
		t.Fatalf("write_file 未生效: %q err=%v", b, err)
	}
	if !strings.Contains(out.String(), "完成") {
		t.Errorf("应输出完成日志:\n%s", out.String())
	}
}

// TestRunAgentPathSafety 验证 read_file 不能越出 worktree。
func TestRunAgentPathSafety(t *testing.T) {
	work := newGitWorktree(t)
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls++
		var msg map[string]any
		if calls == 1 {
			// 第一步：要求读越界文件（应被引擎拒绝）
			msg = map[string]any{
				"role": "assistant", "content": "看看系统文件",
				"tool_calls": []any{map[string]any{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "read_file", "arguments": `{"path":"../../etc/hosts"}`},
				}},
			}
		} else {
			// 第二步：不再要工具，任务完成
			msg = map[string]any{"role": "assistant", "content": "那就算了"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := RunAgent(context.Background(), &APIAgent{
		Name: "x", Protocol: ProtoOpenAI, BaseURL: srv.URL, Model: "m", APIKey: "k",
	}, RunOptions{Prompt: "读文件", Dir: work, Out: &out})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "路径越出 worktree") {
		t.Errorf("越界路径应被拒绝，实际:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "完成") {
		t.Errorf("越界拒绝后应正常完成:\n%s", out.String())
	}
}

// TestRunnerRunFunc 验证 Runner 对进程内 RunFunc 任务的生命周期管理
// （状态机、输出缓冲、订阅、Stop 取消）。
func TestRunnerRunFunc(t *testing.T) {
	r := NewRunner()
	work := t.TempDir()
	runFunc := func(ctx context.Context, out io.Writer) error {
		// 用 ctx 验证 Stop 能取消 in-process 任务
		<-ctx.Done()
		return ctx.Err()
	}
	tk := Task{ID: "api-1", Name: "API 任务", Dir: work, RunFunc: runFunc}
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}
	if err := r.Start("api-1"); err != nil {
		t.Fatal(err)
	}
	st, _ := r.State("api-1")
	if st.Status != StatusRunning {
		t.Fatalf("应 running，实际 %s", st.Status)
	}
	if err := r.Stop("api-1"); err != nil {
		t.Fatal(err)
	}
	got := waitStatus(t, r, "api-1", StatusFailed, 5*time.Second)
	if got.ExitCode == 0 {
		t.Error("被 Stop 的 RunFunc 任务退出码不应为 0")
	}
}

// newGitWorktree 创建带 main 分支初始提交的真实 git 仓库（工具命令的执行底座）。
func newGitWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-b", "main", "-q")
	run("config", "user.email", "test@agentor")
	run("config", "user.name", "agentor-test")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "seed")
	return dir
}
