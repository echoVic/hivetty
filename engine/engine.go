// Package engine 是 agentor 的核心编排引擎，与 UI 完全解耦：
// 初始化演示仓库、创建并行 git worktree、为每个 worktree 编排一个 agent 任务。
// 后续 headless daemon（REST/WebSocket API）可直接复用本包。
package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Task 描述一个 agent 任务：跑在哪个 worktree、以什么命令启动。
type Task struct {
	ID      string   // 稳定标识，如 task-1
	Name    string   // 人类可读的任务名，如 "修复登录 Bug"
	Branch  string   // worktree 对应的分支，如 feat/task-1
	Dir     string   // worktree 的绝对路径
	Command []string // 启动 agent 的命令（首个元素为可执行文件）
	// Env 是本任务 agent 进程的附加环境变量（"K=V"），叠加在 daemon 进程环境之上。
	// 真实 agent 用它们直连自定义端点：ANTHROPIC_BASE_URL+ANTHROPIC_API_KEY（claude）、
	// OPENAI_BASE_URL+OPENAI_API_KEY（codex/opencode 等）。
	Env []string `json:"env,omitempty"`
	// RunFunc 非空时，Runner.Start 在进程内执行该函数代替外部命令
	// （内置 lightweight agent 用：引擎直接与 LLM API 对话并执行工具循环）。
	// 注意：函数不可序列化，绝不对外暴露。
	RunFunc func(ctx context.Context, out io.Writer) error `json:"-"`
}

// Status 是任务的运行状态，供 UI/daemon 展示。
type Status string

const (
	StatusPending Status = "pending" // 尚未启动
	StatusRunning Status = "running" // 运行中
	StatusDone    Status = "done"    // 正常退出
	StatusFailed  Status = "failed"  // 非零退出
)

// Orchestrator 负责仓库初始化与 worktree 编排。
type Orchestrator struct {
	repoDir string // 主仓库目录（不含 worktree）
	gitBin  string
}

// New 创建一个 Orchestrator。gitBin 为空时自动探测 PATH 中的 git。
func New(repoDir string) (*Orchestrator, error) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("engine: 找不到 git: %w", err)
	}
	if repoDir == "" {
		repoDir = filepath.Join(DemoBaseDir(), "repo")
	}
	return &Orchestrator{repoDir: repoDir, gitBin: gitBin}, nil
}

// RepoDir 返回主仓库目录。
func (o *Orchestrator) RepoDir() string { return o.repoDir }

// WorktreeDir 返回第 i 个任务的 worktree 路径。
func (o *Orchestrator) WorktreeDir(id string) string {
	return filepath.Join(filepath.Dir(o.repoDir), "wt-"+id)
}

func (o *Orchestrator) git(dir string, args ...string) (string, error) {
	cmd := exec.Command(o.gitBin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// InitDemoRepo 在 repoDir 初始化一个带初始提交的演示仓库：
//   - 已存在则跳过（幂等），保证多次运行 demo 不互相干扰
//   - seed 一个 README.md 和一个 main.go，让模拟 agent 有真实文件可改
func (o *Orchestrator) InitDemoRepo() error {
	if _, err := os.Stat(filepath.Join(o.repoDir, ".git")); err == nil {
		return nil // 已初始化，幂等
	}
	if err := os.MkdirAll(o.repoDir, 0o755); err != nil {
		return err
	}
	// 干净目录检查：git init 会失败如果目录非空且无 .git
	entries, err := os.ReadDir(o.repoDir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("engine: %s 非空且不是已初始化的仓库，请换一个目录", o.repoDir)
	}

	if _, err := o.git(o.repoDir, "init", "-b", "main"); err != nil {
		return err
	}
	if _, err := o.git(o.repoDir, "config", "user.email", "agentor@example.com"); err != nil {
		return err
	}
	if _, err := o.git(o.repoDir, "config", "user.name", "agentor"); err != nil {
		return err
	}

	seed := `# agentor-demo

一个用于演示 agentor 并行 agent 编排的最小仓库。

## 目录

- README.md — 本文件
- main.go — 一个朴素的计算器（demo-agent 会试着"改进"它）
`

	if err := os.WriteFile(filepath.Join(o.repoDir, "README.md"), []byte(seed), 0o644); err != nil {
		return err
	}

	mainGo := `package main

import "fmt"

// add 把两个整数相加。
func add(a, b int) int { return a + b }

func main() {
	fmt.Println("agentor-demo:", add(1, 2))
}
`
	if err := os.WriteFile(filepath.Join(o.repoDir, "main.go"), []byte(mainGo), 0o644); err != nil {
		return err
	}

	goMod := "module agentor-demo\n\ngo 1.21\n"
	if err := os.WriteFile(filepath.Join(o.repoDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		return err
	}

	if _, err := o.git(o.repoDir, "add", "."); err != nil {
		return err
	}
	if _, err := o.git(o.repoDir, "commit", "-m", "seed: 初始化演示仓库"); err != nil {
		return err
	}
	return nil
}

// CreateWorktrees 为每个任务创建独立的 git worktree（各自带新分支），
// 返回任务描述列表。重复调用时已存在的 worktree 直接复用（幂等）。
func (o *Orchestrator) CreateWorktrees(specs []TaskSpec) ([]Task, error) {
	if err := o.InitDemoRepo(); err != nil {
		return nil, err
	}
	tasks := make([]Task, 0, len(specs))
	for _, spec := range specs {
		dir := o.WorktreeDir(spec.ID)
		// 已存在则跳过创建，避免幂等失败
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			if _, err := o.git(o.repoDir, "worktree", "add", "-b", spec.Branch, dir); err != nil {
				return nil, fmt.Errorf("engine: 创建 worktree %s 失败: %w", spec.ID, err)
			}
		}
		tasks = append(tasks, Task{
			ID:      spec.ID,
			Name:    spec.Name,
			Branch:  spec.Branch,
			Dir:     dir,
			Command: spec.Command,
		})
	}
	return tasks, nil
}

// TaskSpec 是创建任务的输入描述。
type TaskSpec struct {
	ID      string
	Name    string
	Branch  string
	Command []string
}

// SetupAPITask 为 API agent 创建独立 worktree 并组装进程内 RunFunc
// （引擎直接与 LLM API 对话执行 agent 循环，不依赖本机任何二进制）：
//   - 仓库未初始化时自动初始化（幂等）；已有 .git 的自定义仓库直接复用
//   - branch 缺省为 feat/<id>
//   - 返回任务的 RunFunc 已绑定 prompt 与 worktree 目录
func (o *Orchestrator) SetupAPITask(id, name, branch string, ag APIAgent, prompt string) (Task, error) {
	if id == "" {
		return Task{}, fmt.Errorf("engine: 任务 ID 不能为空")
	}
	if branch == "" {
		branch = "feat/" + id
	}
	specs := []TaskSpec{{ID: id, Name: name, Branch: branch}}
	tasks, err := o.CreateWorktrees(specs)
	if err != nil {
		return Task{}, err
	}
	tk := tasks[0]
	dir := tk.Dir
	tk.RunFunc = func(ctx context.Context, out io.Writer) error {
		return RunAgent(ctx, &ag, RunOptions{Prompt: prompt, Dir: dir, Out: out})
	}
	return tk, nil
}

// SetupTask 为单个任务创建 worktree 并组装命令（真实 agent 接入入口）：
//   - 仓库未初始化时自动初始化（幂等）；已有 .git 的自定义仓库直接复用
//   - branch 为空时自动生成 feat/<id>
//   - prompt 由 Agent 构建为命令最后一个参数
//
// 返回可直接 Add/Start 到 Runner 的任务。
func (o *Orchestrator) SetupTask(id, name, branch string, ag Agent, prompt string) (Task, error) {
	if id == "" {
		return Task{}, fmt.Errorf("engine: 任务 ID 不能为空")
	}
	if branch == "" {
		branch = "feat/" + id
	}
	specs := []TaskSpec{{ID: id, Name: name, Branch: branch, Command: ag.Command(prompt)}}
	tasks, err := o.CreateWorktrees(specs)
	if err != nil {
		return Task{}, err
	}
	tk := tasks[0]
	tk.Env = ag.Env // 真实 agent 的端点/密钥等附加环境变量注入子进程
	return tk, nil
}
