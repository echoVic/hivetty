package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentCommand(t *testing.T) {
	a := Agent{Name: "claude", Bin: "claude", Args: []string{"-p", "--permission-mode", "acceptEdits"}}
	cmd := a.Command("实现登录页")
	want := []string{"claude", "-p", "--permission-mode", "acceptEdits", "实现登录页"}
	if strings.Join(cmd, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("Command() = %v, want %v", cmd, want)
	}
	// prompt 恒为最后一个参数：空 prompt 也不能丢位置
	cmd2 := a.Command("")
	if cmd2[len(cmd2)-1] != "" {
		t.Fatalf("空 prompt 应保留为最后一个参数，got %v", cmd2)
	}
}

func TestAgentAvailable(t *testing.T) {
	if !(&Agent{Bin: "sh"}).Available() {
		t.Fatal("sh 应在 PATH 中")
	}
	if (&Agent{Bin: "definitely-not-a-real-bin-xyz"}).Available() {
		t.Fatal("不存在的 bin 不应可用")
	}
	// 绝对路径：存在与不存在
	tmp := t.TempDir()
	p := filepath.Join(tmp, "fake-agent")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !(&Agent{Bin: p}).Available() {
		t.Fatal("存在的绝对路径应可用")
	}
	if (&Agent{Bin: filepath.Join(tmp, "nope")}).Available() {
		t.Fatal("不存在的绝对路径不应可用")
	}
}

func TestDefaultAgents(t *testing.T) {
	// 注入一个假 claude 到 PATH，验证自动探测注册
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))

	agents := DefaultAgents(tmp)
	got := map[string]Agent{}
	for _, a := range agents {
		got[a.Name] = a
	}
	if _, ok := got["demo"]; !ok {
		t.Fatal("demo agent 应恒注册")
	}
	cl, ok := got["claude"]
	if !ok {
		t.Fatalf("PATH 里有 claude 应自动注册，got %v", got)
	}
	if !cl.Available() {
		t.Fatal("假 claude 应可用")
	}
	if cl.Info().Name != "claude" {
		t.Fatalf("Info().Name = %q", cl.Info().Name)
	}
}

func TestParseAgentSpec(t *testing.T) {
	ag, err := ParseAgentSpec("myagent=/opt/bin/agent:-p:--verbose")
	if err != nil {
		t.Fatal(err)
	}
	if ag.Name != "myagent" || ag.Bin != "/opt/bin/agent" ||
		strings.Join(ag.Args, " ") != "-p --verbose" {
		t.Fatalf("解析结果异常: %+v", ag)
	}
	if _, err := ParseAgentSpec("noequalsign"); err == nil {
		t.Fatal("缺 = 应报错")
	}
	if _, err := ParseAgentSpec("=bin"); err == nil {
		t.Fatal("空 name 应报错")
	}
	if _, err := ParseAgentSpec("name="); err == nil {
		t.Fatal("空 bin 应报错")
	}
}

func TestNewTaskID(t *testing.T) {
	id := NewTaskID("task")
	if !strings.HasPrefix(id, "task-") || len(id) != len("task-")+8 {
		t.Fatalf("NewTaskID 格式异常: %q", id)
	}
	if NewTaskID("") == "" {
		t.Fatal("空前缀也要有 ID")
	}
	if NewTaskID("task") == NewTaskID("task") {
		// 极端情况下可能撞（纳秒级几乎不可能），这里只做存在性提示
		t.Log("两次调用撞 ID（几乎不可能，仅记录）")
	}
}

func TestSetupTask(t *testing.T) {
	base := t.TempDir()
	orch, err := New(filepath.Join(base, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := orch.InitDemoRepo(); err != nil {
		t.Fatal(err)
	}
	ag := Agent{Name: "demo", Bin: "bash", Args: []string{filepath.Join(base, "demo-agent.sh")}}

	tk, err := orch.SetupTask("task-1", "修复登录 Bug", "", ag, "修复登录 Bug")
	if err != nil {
		t.Fatal(err)
	}
	if tk.ID != "task-1" || tk.Name != "修复登录 Bug" {
		t.Fatalf("任务字段不符: %+v", tk)
	}
	if tk.Branch != "feat/task-1" {
		t.Fatalf("缺省分支应为 feat/task-1, got %q", tk.Branch)
	}
	if _, err := os.Stat(filepath.Join(tk.Dir, ".git")); err != nil {
		t.Fatalf("worktree 未创建: %v", err)
	}
	// 命令 = bash <script> <prompt>，prompt 在最后
	if got := strings.Join(tk.Command, " "); !strings.HasSuffix(got, "修复登录 Bug") {
		t.Fatalf("prompt 应作为命令最后一个参数: %v", tk.Command)
	}

	// 显式分支 + 自定义 id 路径
	tk2, err := orch.SetupTask("t2", "新任务", "feat/hello", ag, "做点事")
	if err != nil {
		t.Fatal(err)
	}
	if tk2.Branch != "feat/hello" {
		t.Fatalf("显式分支未生效: %q", tk2.Branch)
	}

	// 重复 ID：SetupTask 幂等复用 worktree（与 CreateWorktrees 语义一致），
	// 唯一性由 Runner.Add 保证。
	tk3, err := orch.SetupTask("task-1", "重复", "", ag, "x")
	if err != nil {
		t.Fatalf("重复 ID 的 SetupTask 应幂等复用: %v", err)
	}
	if tk3.Dir != tk.Dir {
		t.Fatalf("重复 ID 应复用同一 worktree: %s vs %s", tk3.Dir, tk.Dir)
	}
	r := NewRunner()
	if err := r.Add(tk); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(tk3); err == nil {
		t.Fatal("Runner.Add 重复 ID 应报错")
	}

	// 空 ID 应报错
	if _, err := orch.SetupTask("", "x", "", ag, "x"); err == nil {
		t.Fatal("空 ID 应报错")
	}
}
