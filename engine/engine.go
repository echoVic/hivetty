// Package engine 是 hivetty 的核心编排引擎，与 UI 完全解耦：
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
	// 强制 C locale 并禁用只读命令索引锁，避免后台轮询与用户 git 操作冲突。
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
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
	if _, err := o.git(o.repoDir, "config", "user.email", "hivetty@example.com"); err != nil {
		return err
	}
	if _, err := o.git(o.repoDir, "config", "user.name", "hivetty"); err != nil {
		return err
	}

	seed := `# hivetty-demo

一个用于演示 hivetty 并行 agent 编排的最小仓库。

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
	fmt.Println("hivetty-demo:", add(1, 2))
}
`
	if err := os.WriteFile(filepath.Join(o.repoDir, "main.go"), []byte(mainGo), 0o644); err != nil {
		return err
	}

	goMod := "module hivetty-demo\n\ngo 1.21\n"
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
			args := []string{"worktree", "add", "-b", spec.Branch, dir}
			if base := strings.TrimSpace(spec.BaseBranch); base != "" {
				// 从 origin/main 开出来的新分支不要跟踪 origin/main，否则 git push 会冲着 main 去。
				if _, name, ok := splitRemoteBranch(o.repoDir, base); ok && name != spec.Branch {
					args = []string{"worktree", "add", "--no-track", "-b", spec.Branch, dir}
				}
				if !o.HasStartPoint(base) && !o.HasBranch(base) {
					return nil, fmt.Errorf("engine: 基础分支 %q 不存在", base)
				}
				args = append(args, base)
			}
			if _, err := o.git(o.repoDir, args...); err != nil {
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
	ID         string
	Name       string
	Branch     string
	BaseBranch string
	Command    []string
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

// ExpandHomePath 展开路径前缀 ~ 为当前用户主目录。
func ExpandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// DetectGitRoot 返回 dir 所在 git 仓库的根目录；dir 不在仓库内时返回 (dir, false)。
func DetectGitRoot(dir string) (string, bool) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return dir, false
	}
	cmd := exec.Command(gitBin, "-C", dir, "rev-parse", "--show-toplevel")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return dir, false
	}
	root := strings.TrimSuffix(string(out), "\n")
	if root == "" {
		return dir, false
	}
	return root, true
}

// DetectMainGitRoot 返回 dir 所属主 Git 仓库根目录（若 dir 位于某个 worktree 内，
// 会通过 --git-common-dir 解析回主仓库根目录）；不在仓库内时返回 (dir, false)。
func DetectMainGitRoot(dir string) (string, bool) {
	top, ok := DetectGitRoot(dir)
	if !ok {
		return dir, false
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return top, true
	}
	cmd := exec.Command(gitBin, "-C", top, "rev-parse", "--git-common-dir")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return top, true
	}
	common := strings.TrimSuffix(string(out), "\n")
	if common == "" {
		return top, true
	}
	if !filepath.IsAbs(common) {
		common = filepath.Clean(filepath.Join(top, common))
	} else {
		common = filepath.Clean(common)
	}
	if filepath.Base(common) == ".git" {
		parent := filepath.Dir(common)
		if st, serr := os.Stat(parent); serr == nil && st.IsDir() {
			return parent, true
		}
	}
	return top, true
}

func gitRefExists(gitBin, dir, ref string) bool {
	cmd := exec.Command(gitBin, "-C", dir, "show-ref", "--verify", "--quiet", ref)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	return cmd.Run() == nil
}

// DetectDefaultBranch 探测仓库的默认主分支（origin/HEAD -> main -> master -> 当前分支 -> main）。
func DetectDefaultBranch(dir string) string {
	if !filepath.IsAbs(dir) {
		dir = strings.TrimSpace(dir)
	}
	if dir == "" {
		return "main"
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return "main"
	}
	// 1. origin/HEAD
	cmd := exec.Command(gitBin, "-C", dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	if out, err := cmd.Output(); err == nil {
		ref := strings.TrimSpace(string(out))
		ref = strings.TrimPrefix(ref, "origin/")
		if ref != "" && gitRefExists(gitBin, dir, "refs/heads/"+ref) {
			return ref
		}
	}
	// 2. 本地 main / master
	for _, cand := range []string{"main", "master"} {
		if gitRefExists(gitBin, dir, "refs/heads/"+cand) {
			return cand
		}
	}
	// 3. 当前分支
	curCmd := exec.Command(gitBin, "-C", dir, "branch", "--show-current")
	curCmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	if out, err := curCmd.Output(); err == nil {
		if cur := strings.TrimSpace(string(out)); cur != "" {
			return cur
		}
	}
	return "main"
}

// HasBranch 报告本地是否存在分支 refs/heads/<branch>。
func (o *Orchestrator) HasBranch(branch string) bool {
	branch = strings.TrimSpace(branch)
	if branch == "" || o == nil {
		return false
	}
	return gitRefExists(o.gitBin, o.repoDir, "refs/heads/"+branch)
}

// HasStartPoint 报告 ref（本地分支、origin/* 远端分支、tag 或 commit）是否可作为 git worktree add 的有效起点。
func (o *Orchestrator) HasStartPoint(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" || o == nil || o.gitBin == "" {
		return false
	}
	cmd := exec.Command(o.gitBin, "-C", o.repoDir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	return cmd.Run() == nil
}

// ListBaseBranches 列出仓库可选的 worktree 基础分支列表（本地 + 远端分支），
// 并返回探测到的默认主分支（origin/HEAD -> main -> master -> 当前分支）与当前检出分支。
// 排序优先级：默认主分支 -> 当前分支 -> 其余本地分支 -> 远端分支（按最近提交时间排序）。
func ListBaseBranches(dir string) (branches []string, defaultBranch string, currentBranch string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, "main", ""
	}
	defaultBranch = DetectDefaultBranch(dir)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return []string{defaultBranch}, defaultBranch, ""
	}

	curCmd := exec.Command(gitBin, "-C", dir, "branch", "--show-current")
	curCmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	if out, cerr := curCmd.Output(); cerr == nil {
		currentBranch = strings.TrimSpace(string(out))
	}

	refCmd := exec.Command(gitBin, "-C", dir, "for-each-ref", "--sort=-committerdate", "--format=%(refname)", "refs/heads", "refs/remotes")
	refCmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	out, rerr := refCmd.Output()

	var locals, remotes []string
	if rerr == nil {
		for _, line := range strings.Split(string(out), "\n") {
			full := strings.TrimSpace(strings.TrimRight(line, "\r"))
			if full == "" {
				continue
			}
			switch {
			case strings.HasPrefix(full, "refs/heads/"):
				name := strings.TrimPrefix(full, "refs/heads/")
				if name != "" {
					locals = append(locals, name)
				}
			case strings.HasPrefix(full, "refs/remotes/"):
				name := strings.TrimPrefix(full, "refs/remotes/")
				if name != "" && name != "HEAD" && !strings.HasSuffix(name, "/HEAD") {
					remotes = append(remotes, name)
				}
			}
		}
	}

	const maxBranches = 80
	seen := make(map[string]bool)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || len(branches) >= maxBranches {
			return
		}
		seen[name] = true
		branches = append(branches, name)
	}

	// 若默认主分支存在于本地或远端，或整个仓库尚未提交任何分支，都保证默认项位于首位。
	if len(locals) > 0 || len(remotes) > 0 {
		for _, n := range locals {
			if n == defaultBranch {
				add(defaultBranch)
				break
			}
		}
		if !seen[defaultBranch] {
			for _, n := range remotes {
				if n == defaultBranch || n == "origin/"+defaultBranch {
					add(defaultBranch)
					break
				}
			}
		}
	} else {
		add(defaultBranch)
	}
	if currentBranch != "" {
		add(currentBranch)
	}
	for _, n := range locals {
		add(n)
	}
	for _, n := range remotes {
		add(n)
	}
	if len(branches) == 0 {
		add(defaultBranch)
	}
	return branches, defaultBranch, currentBranch
}

// DefaultBranch 返回主仓库的默认主分支名（如 main 或 master）。
func (o *Orchestrator) DefaultBranch() string {
	if o == nil {
		return "main"
	}
	return DetectDefaultBranch(o.repoDir)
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
	// 用户可能设了 status.showUntrackedFiles=no，这里总要看到新文件：归档、合并都靠它判断会不会丢东西。
	out, err := o.git(dir, "status", "--porcelain", "--untracked-files=normal")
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

// MergeDir 把 dir 里 branch 的改动合并回默认主分支（title 用于自动提交说明）。
func (o *Orchestrator) MergeDir(dir, branch, title string) (string, error) {
	return o.MergeBranchTo(Task{Dir: dir, Branch: branch, Name: title}, "")
}

// MergeDirTo 把 dir 里 branch 的改动合并回指定的 baseBranch（空则自动探测默认主分支）。
func (o *Orchestrator) MergeDirTo(dir, branch, baseBranch, title string) (string, error) {
	return o.MergeBranchTo(Task{Dir: dir, Branch: branch, Name: title}, baseBranch)
}
