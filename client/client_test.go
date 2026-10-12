package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAgents 验证 Agents() 解析 daemon 的 agent 列表。
func TestAgents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agents" {
			t.Errorf("期望 /api/agents，实际 %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"demo","bin":"bash","args":["demo-agent.sh"],"desc":"内置模拟 agent","available":true}]`))
	}))
	defer srv.Close()

	agents, err := New(srv.URL).Agents()
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].Name != "demo" || !agents[0].Available {
		t.Fatalf("解析异常: %+v", agents)
	}
}

// TestCreateTask 验证 CreateTask 的请求体与响应解析。
func TestCreateTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tasks" || r.Method != http.MethodPost {
			t.Errorf("期望 POST /api/tasks，实际 %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["name"] != "修复登录" || body["prompt"] != "修一下" || body["agent"] != "demo" {
			t.Fatalf("请求体异常: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"task-abc","name":"修复登录","branch":"feat/task-abc","status":"pending","exitCode":-1}`))
	}))
	defer srv.Close()

	tk, err := New(srv.URL).CreateTask("修复登录", "修一下", "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != "task-abc" || tk.Status != "pending" || !strings.HasPrefix(tk.Branch, "feat/") {
		t.Fatalf("创建结果异常: %+v", tk)
	}
}

// TestTailMultiLineData 验证 SSE 多行 data 字段被正确累积成完整输出块
// （daemon 把整块历史输出放进一个 data 字段，逐行处理会丢失内容）。
func TestTailMultiLineData(t *testing.T) {
	var mu sync.Mutex
	var outputs [][]byte
	var exited Task

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		// 模拟 daemon：snapshot + 多行 output + exit
		_, _ = w.Write([]byte("event: snapshot\ndata: {\"id\":\"t1\",\"name\":\"x\",\"status\":\"running\"}\n\n"))
		_, _ = w.Write([]byte("event: output\ndata: line1\n"))
		_, _ = w.Write([]byte("data: line2\n"))
		_, _ = w.Write([]byte("data: line3\n\n"))
		_, _ = w.Write([]byte("event: exit\ndata: {\"id\":\"t1\",\"status\":\"done\",\"exitCode\":0}\n\n"))
		fl.Flush()
	}))
	defer srv.Close()

	c := New(srv.URL)
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c.Tail(ctx, "t1",
		func(Task) {},
		func(b []byte) {
			mu.Lock()
			defer mu.Unlock()
			outputs = append(outputs, append([]byte(nil), b...))
		},
		func(t Task) {
			mu.Lock()
			exited = t
			mu.Unlock()
			close(done)
		},
		func(err error) { t.Errorf("onErr: %v", err) },
	)

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("等待 exit 事件超时")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(outputs) != 1 {
		t.Fatalf("期望 1 个输出块，得到 %d 个: %q", len(outputs), outputs)
	}
	got := string(outputs[0])
	want := "line1\nline2\nline3"
	if got != want {
		t.Fatalf("多行 data 未正确累积:\n got %q\nwant %q", got, want)
	}
	if exited.ID != "t1" || exited.Status != "done" {
		t.Fatalf("exit 事件解析错误: %+v", exited)
	}
}
