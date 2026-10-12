package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestTask 建一个跑在临时 worktree 里的 demo-agent 任务。
func newTestTask(t *testing.T) (orch *Orchestrator, tk Task, cleanup func()) {
	t.Helper()
	base := t.TempDir()
	orch, err := New(filepath.Join(base, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatal(err)
	}
	script, err := WriteDemoAgent(filepath.Join(base, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := orch.CreateWorktrees([]TaskSpec{
		{ID: "task-1", Name: "测试任务", Branch: "feat/task-1", Command: []string{"bash", script, "测试任务"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return orch, tasks[0], func() {}
}

func waitStatus(t *testing.T, r *Runner, id string, want Status, timeout time.Duration) TaskInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := r.State(id)
		if err != nil {
			t.Fatal(err)
		}
		if st.Status == want {
			return st
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _ := r.State(id)
	t.Fatalf("任务 %s 未在 %v 内达到 %s，当前 %s", id, timeout, want, st.Status)
	return st
}

func TestRunnerLifecycle(t *testing.T) {
	_, tk, _ := newTestTask(t)
	r := NewRunner()
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	st := waitStatus(t, r, tk.ID, StatusDone, 30*time.Second)
	if st.ExitCode != 0 {
		t.Errorf("期望退出码 0，实际 %d", st.ExitCode)
	}
	out := string(r.Output(tk.ID))
	if !strings.Contains(out, "任务完成") {
		t.Errorf("输出应包含完成标记，实际：\n%s", out)
	}
	if !strings.Contains(out, "multiply") {
		t.Errorf("输出应包含 agent 改动痕迹（multiply），实际：\n%s", out)
	}

	// 完成后允许重跑（restart 语义），输出清空
	if err := r.Start(tk.ID); err != nil {
		t.Fatalf("完成后重跑应被允许: %v", err)
	}
	st = waitStatus(t, r, tk.ID, StatusDone, 30*time.Second)
	if st.ExitCode != 0 {
		t.Errorf("重跑期望退出码 0，实际 %d", st.ExitCode)
	}
}

func TestRunnerSubscribe(t *testing.T) {
	_, tk, _ := newTestTask(t)
	r := NewRunner()
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}

	ch, err := r.Subscribe(tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(tk.ID); err != nil {
		t.Fatal(err)
	}

	var got strings.Builder
	deadline := time.After(30 * time.Second)
	done := false
	for !done {
		select {
		case b, ok := <-ch:
			if !ok {
				done = true // 任务退出，订阅关闭
				break
			}
			got.Write(b)
		case <-deadline:
			t.Fatal("订阅流超时未关闭")
		}
	}
	if !strings.Contains(got.String(), "任务完成") {
		t.Errorf("订阅流应包含完整输出，实际：\n%s", got.String())
	}
}

func TestRunnerStop(t *testing.T) {
	// 用长时间运行的命令验证 Stop 能终止。
	// 注意：不经过 shell（如 bash -c "… sleep …"），因为 macOS 自带的
	// bash 3.2 在等待前台子进程时对 SIGTERM 的转发语义与 Linux 不同，
	// 直接测进程本身（sleep）才能稳定验证引擎的终止行为。
	r := NewRunner()
	tk := Task{ID: "slow", Name: "慢任务", Dir: os.TempDir(), Command: []string{"sleep", "30"}}
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := r.Stop(tk.ID); err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, r, tk.ID, StatusFailed, 10*time.Second)
	if st.ExitCode == 0 {
		t.Error("被 Stop 的任务退出码不应为 0")
	}
}

// TestRunnerEnvInjection 验证 Task.Env 会注入到 agent 子进程环境
// （真实 agent 直连自定义端点：base URL + API key 走的就是这条链路）。
func TestRunnerEnvInjection(t *testing.T) {
	r := NewRunner()
	dir := t.TempDir()
	tk := Task{
		ID: "env-1", Name: "环境变量任务", Dir: dir,
		Command: []string{"bash", "-c", "echo \"base=$AGENTOR_TEST_BASE\"; echo \"key=$AGENTOR_TEST_KEY\""},
		Env:     []string{"AGENTOR_TEST_BASE=http://127.0.0.1:9999/v1", "AGENTOR_TEST_KEY=sk-test"},
	}
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(tk.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, tk.ID, StatusDone, 10*time.Second)
	out := string(r.Output(tk.ID))
	for _, want := range []string{"base=http://127.0.0.1:9999/v1", "key=sk-test"} {
		if !strings.Contains(out, want) {
			t.Errorf("子进程环境缺少 %q，实际输出:\n%s", want, out)
		}
	}
}
