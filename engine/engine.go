// Package engine 是 agentor 的核心编排引擎，与 UI 完全解耦：
// 初始化演示仓库、创建并行 git worktree、为每个 worktree 编排一个 agent 任务。
// 后续 headless daemon（REST/WebSocket API）可直接复用本包。
package engine

import (
	"fmt"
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
	// Agent 是跑这个任务的 agent 注册表名（GUI 徽标展示用，仅记录不控制行为）。
	Agent string `json:"agent,omitempty"`
	// Env 是本任务 agent 进程的附加环境变量（"K=V"），叠加在 daemon 进程环境之上。
	// 真实 agent 用它们直连自定义端点：ANTHROPIC_BASE_URL+ANTHROPIC_API_KEY（claude）、
	// OPENAI_BASE_URL+OPENAI_API_KEY（codex/opencode 等）。
	Env []string `json:"env,omitempty"`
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
	tk.Agent = ag.Name
	return tk, nil
}

// DirtyWorktreeError 表示 worktree 里有未提交改动，拒绝删除（绝不强删）。
type DirtyWorktreeError struct {
	Dir   string
	Files []string
}

func (e *DirtyWorktreeError) Error() string {
	n := len(e.Files)
	preview := e.Files
	if n > 5 {
		preview = e.Files[:5]
	}
	return fmt.Sprintf("engine: worktree %s 有 %d 个未提交改动（%s），请先在终端里提交或丢弃", e.Dir, n, strings.Join(preview, ", "))
}

// DetectGitRoot 返回 dir 所在 git 仓库的根目录；dir 不在仓库内时返回 (dir, false)。
func DetectGitRoot(dir string) (string, bool) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return dir, false
	}
	cmd := exec.Command(gitBin, "-C", dir, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return dir, false
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return dir, false
	}
	return root, true
}

// IsGitRepo 报告主仓库目录是否已是 git 仓库（.git 可以是目录，也可以是 worktree 的文件）。
func (o *Orchestrator) IsGitRepo() bool {
	_, err := os.Stat(filepath.Join(o.repoDir, ".git"))
	return err == nil
}

// CurrentBranch 返回 dir 当前所在分支；游离 HEAD 或非仓库返回空串。
func (o *Orchestrator) CurrentBranch(dir string) string {
	out, err := o.git(dir, "branch", "--show-current")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// BranchStatus 一次执行 git status --porcelain=v1 -b 同时返回当前分支名和是否存在未提交改动（含未跟踪文件）。
func (o *Orchestrator) BranchStatus(dir string) (branch string, dirty bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	out, err := o.git(dir, "status", "--porcelain=v1", "-b")
	if err != nil {
		return "", false
	}
	return parseGitStatusPorcelainB(out)
}

func parseGitStatusPorcelainB(out string) (branch string, dirty bool) {
	for i, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if i == 0 && strings.HasPrefix(line, "## ") {
			head := strings.TrimPrefix(line, "## ")
			switch {
			case strings.HasPrefix(head, "HEAD (no branch)"):
				branch = ""
			case strings.HasPrefix(head, "No commits yet on "):
				branch = strings.TrimSpace(strings.TrimPrefix(head, "No commits yet on "))
			case strings.HasPrefix(head, "Initial commit on "):
				branch = strings.TrimSpace(strings.TrimPrefix(head, "Initial commit on "))
			default:
				if br, _, ok := strings.Cut(head, "..."); ok {
					branch = strings.TrimSpace(br)
				} else {
					branch = strings.TrimSpace(head)
				}
			}
			continue
		}
		if strings.TrimSpace(line) != "" {
			dirty = true
			break
		}
	}
	return branch, dirty
}

// DirtyFiles 返回 dir 内未提交（含未跟踪）改动的文件列表；干净时为空。
func (o *Orchestrator) DirtyFiles(dir string) ([]string, error) {
	out, err := o.git(dir, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 4 {
			continue
		}
		files = append(files, strings.Trim(line[3:], `"`))
	}
	return files, nil
}

// RemoveWorktree 删除一个 worktree。有未提交改动时返回 *DirtyWorktreeError，绝不强删。
func (o *Orchestrator) RemoveWorktree(dir string) error {
	files, err := o.DirtyFiles(dir)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		return &DirtyWorktreeError{Dir: dir, Files: files}
	}
	_, err = o.git(o.repoDir, "worktree", "remove", dir)
	return err
}

// MergeDir 把 dir 里 branch 的改动合并回 main（title 用于自动提交说明）。
func (o *Orchestrator) MergeDir(dir, branch, title string) (string, error) {
	return o.MergeBranch(Task{Dir: dir, Branch: branch, Name: title})
}
