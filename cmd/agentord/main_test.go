package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
	ts := httptest.NewServer(newMux(orch, runner))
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
