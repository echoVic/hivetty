package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ArchivePreview 说明归档一个 worktree 工作区会删掉什么，给人确认时看。
type ArchivePreview struct {
	Dir          string   `json:"dir"`
	Dirty        []string `json:"dirty,omitempty"`         // 没提交的改动；有就不能归档
	Ignored      []string `json:"ignored,omitempty"`       // 被 git 忽略、会跟着目录一起删掉的文件，最多列 maxIgnoredShown 项
	IgnoredCount int      `json:"ignored_count,omitempty"` // 一共多少项，整个被忽略的目录算一项
	Terminals    int      `json:"terminals"`               // 会结束几个终端
	Working      int      `json:"working"`                 // 其中几个 Agent 正在干活

	Branch     string `json:"branch,omitempty"` // 能顺手删掉的分支，不能删时为空
	Head       string `json:"head,omitempty"`   // Branch 现在指向的提交，删除时带上它
	BaseBranch string `json:"base_branch,omitempty"`
	MergedInto string `json:"merged_into,omitempty"` // Branch 的改动已经在哪条分支里
	Unmerged   int    `json:"unmerged,omitempty"`    // 没合并时，还有几个提交不在基准分支里
	Unpushed   int    `json:"unpushed,omitempty"`    // 其中几个从没推送过

	KeptBranch string `json:"kept_branch,omitempty"` // Worktree 里检出的是别的分支，它会留下
	Orphans    int    `json:"orphans,omitempty"`     // 不在任何分支上的提交，归档后找不回来

	FetchError string `json:"fetch_error,omitempty"`
}

const maxIgnoredShown = 6

// ArchiveOptions 控制归档时顺带做什么。
type ArchiveOptions struct {
	KeepWorktree   bool   // 只关闭工作区，目录和分支都留着
	DeleteBranchAt string // 同时删除工作区的分支。值是预览里的 Head，分支又有了新提交就不归档
}

// ArchiveResult 是归档之后的情况。
type ArchiveResult struct {
	DeletedBranch string `json:"deleted_branch,omitempty"`
	BranchError   string `json:"branch_error,omitempty"` // 目录已经删掉，但分支没删成
}

// ErrBranchMoved 表示确认之后分支又有了新提交。
var ErrBranchMoved = errors.New("分支刚刚有了新的提交，请重新确认后再归档")

// PreviewArchive 查出归档 wid 会删掉什么。fetch 为真时先从远端获取最新提交，刚在网页上合并的 PR 才认得出来。
func (m *WorkspaceManager) PreviewArchive(ctx context.Context, wid string, fetch bool) (ArchivePreview, error) {
	s, err := m.Get(wid)
	if err != nil {
		return ArchivePreview{}, err
	}
	if s.Kind != WorkspaceKindWorktree {
		return ArchivePreview{}, fmt.Errorf("只有 Worktree 工作区归档时会删除目录")
	}
	wsOrch := s.orch
	if wsOrch == nil {
		wsOrch = m.orch
	}
	p := ArchivePreview{Dir: s.Dir, BaseBranch: s.BaseBranch}
	if p.BaseBranch == "" {
		p.BaseBranch = wsOrch.DefaultBranch()
	}
	if p.Dirty, err = wsOrch.DirtyFiles(s.Dir); err != nil {
		return ArchivePreview{}, err
	}
	for _, t := range s.Terminals() {
		if exited, _ := t.PTY.Exited(); exited {
			continue
		}
		p.Terminals++
		if state, _ := s.DetectTerminalState(t); state == AgentStateWorking {
			p.Working++
		}
	}
	if out, err := gitOutput(s.Dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "--no-empty-directory", "-z"); err == nil {
		for _, name := range strings.Split(out, "\x00") {
			if name == "" {
				continue
			}
			p.IgnoredCount++
			if len(p.Ignored) < maxIgnoredShown {
				p.Ignored = append(p.Ignored, name)
			}
		}
	}
	if fetch {
		if _, err := FetchForBase(ctx, wsOrch.repoDir, p.BaseBranch); err != nil {
			p.FetchError = err.Error()
		}
	}

	current, _ := gitOutput(s.Dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if current == "" {
		p.Orphans = countCommits(s.Dir, "HEAD", "--not", "--branches", "--remotes", "--tags")
	}
	if current != s.Branch {
		p.KeptBranch = current
	}
	head, err := gitOutput(s.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+s.Branch+"^{commit}")
	if s.Branch == "" || err != nil || s.Branch == p.BaseBranch {
		return p, nil
	}
	if current != s.Branch {
		// 分支在别的目录里检出着就删不掉。
		if where, _ := gitOutput(s.Dir, "for-each-ref", "--format=%(worktreepath)", "refs/heads/"+s.Branch); where != "" {
			return p, nil
		}
	}
	targets := mergeTargets(s.Dir, p.BaseBranch, wsOrch.DefaultBranch(), s.Branch)
	if len(targets) == 0 {
		return p, nil
	}
	p.Branch, p.Head = s.Branch, head
	if p.MergedInto = mergedInto(ctx, s.Dir, head, targets); p.MergedInto == "" {
		p.Unmerged = countCommits(s.Dir, append([]string{head, "--not"}, targets...)...)
		p.Unpushed = countCommits(s.Dir, head, "--not", "--remotes")
	}
	return p, nil
}

func countCommits(dir string, args ...string) int {
	out, err := gitOutput(dir, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(out)
	return n
}

// mergeTargets 列出算「已合并」时要看的分支：基准分支、默认分支，以及它们在远端的样子。
func mergeTargets(dir, base, def, self string) []string {
	var out []string
	seen := map[string]bool{"": true, self: true}
	add := func(ref string) {
		if seen[ref] {
			return
		}
		seen[ref] = true
		if _, err := gitOutput(dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}"); err == nil {
			out = append(out, ref)
		}
	}
	for _, b := range []string{base, BaseBranchName(dir, base), def} {
		add(b)
		add(CompareUpstream(dir, b).Upstream)
	}
	return out
}

// mergedInto 找出 head 的改动已经进了 targets 里的哪一条，都没有则为空。
// 除了普通合并，也认得 GitHub 上的 Squash and merge 和 Rebase and merge。
func mergedInto(ctx context.Context, dir, head string, targets []string) string {
	for _, target := range targets {
		if _, err := gitOutput(dir, "merge-base", "--is-ancestor", head, target); err == nil {
			return target
		}
	}
	// 落后很多的分支比对起来慢，超时就当没合并。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, target := range targets {
		// 分支里有合并提交时，解决冲突的改动不在 git cherry 的比对里，只能拿总的改动去比。
		linear := countCommits(dir, "--merges", head, "--not", target) == 0
		if linear && samePatches(ctx, dir, nil, target, head) || squashMerged(ctx, dir, target, head) {
			return target
		}
	}
	return ""
}

// samePatches 报告 head 独有的每个提交是不是都有一个改动相同的提交在 target 里。
func samePatches(ctx context.Context, dir string, env []string, target, head string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "cherry", target, head)
	cmd.Env = append(append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0"), env...)
	out, err := cmd.Output()
	lines := strings.Fields(strings.ReplaceAll(string(out), "\n", " "))
	if err != nil || len(lines) == 0 {
		return false
	}
	for i := 0; i < len(lines); i += 2 {
		if lines[i] != "-" {
			return false
		}
	}
	return true
}

// squashMerged 把 head 的全部改动压成一个提交，再看 target 里有没有改动相同的提交。
// 压出来的提交写在临时目录里，不往用户的仓库里添东西。
func squashMerged(ctx context.Context, dir, target, head string) bool {
	base, err := gitOutput(dir, "merge-base", target, head)
	if err != nil || base == "" {
		return false
	}
	objects, err := gitOutput(dir, "rev-parse", "--git-path", "objects")
	if err != nil {
		return false
	}
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(dir, objects)
	}
	tmp, err := os.MkdirTemp("", "hivetty-squash-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(tmp)
	env := []string{"GIT_OBJECT_DIRECTORY=" + tmp, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strconv.Quote(objects),
		"GIT_AUTHOR_NAME=hivetty", "GIT_AUTHOR_EMAIL=hivetty@localhost", "GIT_COMMITTER_NAME=hivetty", "GIT_COMMITTER_EMAIL=hivetty@localhost"}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "commit-tree", head+"^{tree}", "-p", base, "-m", "squash")
	cmd.Env = append(append(os.Environ(), "LC_ALL=C"), env...)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return samePatches(ctx, dir, env, target, strings.TrimSpace(string(out)))
}

// checkBranchHead 确认工作区的分支还停在 head。
func (s *Workspace) checkBranchHead(head string) error {
	if s.Kind != WorkspaceKindWorktree || s.Branch == "" {
		return fmt.Errorf("这个工作区没有可以删除的独立分支")
	}
	now, err := gitOutput(s.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+s.Branch)
	if err != nil {
		return fmt.Errorf("分支 %s 已经不在了，请重新确认后再归档", s.Branch)
	}
	if now != head {
		return ErrBranchMoved
	}
	return nil
}

// deleteBranch 删除已经没有 Worktree 用着的分支，分支不在 head 上就不删。
func (o *Orchestrator) deleteBranch(branch, head string) error {
	now, err := gitOutput(o.repoDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("分支 %s 已经不在了", branch)
	}
	if now != head {
		return ErrBranchMoved
	}
	_, err = o.git(o.repoDir, "branch", "-D", "--", branch)
	return err
}
