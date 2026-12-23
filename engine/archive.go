package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	Unpushed   int    `json:"unpushed,omitempty"`    // 其中几个远端没有，只在这台电脑上

	BaseOf     string `json:"base_of,omitempty"`     // 这个工作区以分支为基准，所以分支不能删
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
func (m *WorkspaceManager) PreviewArchive(ctx context.Context, wid string, fetch bool) (p ArchivePreview, err error) {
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
	p = ArchivePreview{Dir: s.Dir, BaseBranch: s.BaseBranch}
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
	ignored := make(chan string, 1) // 装满依赖的目录列起来慢，和后面的一起跑
	go func() {
		out, _ := gitOutput(s.Dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "--no-empty-directory", "-z")
		ignored <- out
	}()
	defer func() {
		for _, name := range strings.Split(<-ignored, "\x00") {
			if name == "" {
				continue
			}
			p.IgnoredCount++
			if len(p.Ignored) < maxIgnoredShown {
				p.Ignored = append(p.Ignored, name)
			}
		}
	}()
	remote := ""
	if fetch {
		if remote, err = FetchForBase(ctx, wsOrch.repoDir, p.BaseBranch); err != nil {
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
	if s.Branch == "" || err != nil || s.Branch == p.BaseBranch || s.Branch == wsOrch.DefaultBranch() {
		return p, nil
	}
	if p.BaseOf = m.basedOn(s); p.BaseOf != "" {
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
		if fetch && p.FetchError == "" && p.Unpushed < p.Unmerged {
			gone, err := goneRemoteBranches(ctx, s.Dir, remote, s.Branch)
			if err != nil {
				p.FetchError = err.Error()
			} else if len(gone) > 0 {
				args := []string{head, "--not"}
				for _, ref := range gone {
					args = append(args, "--exclude="+ref)
				}
				p.Unpushed = countCommits(s.Dir, append(args, "--remotes")...)
			}
		}
	}
	return p, nil
}

// basedOn 返回以 s 的分支为基准的另一个工作区的名字。分支删了，那个工作区的 Diff 就没有可以比的了。
func (m *WorkspaceManager) basedOn(s *Workspace) string {
	for _, o := range m.List() {
		if o.ID != s.ID && s.Branch != "" && o.BaseBranch == s.Branch && o.RepoRoot == s.RepoRoot {
			return o.Info().Name
		}
	}
	return ""
}

func countCommits(dir string, args ...string) int {
	out, err := gitOutput(dir, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(out)
	return n
}

// mergeTargets 列出算「已合并」时要看的分支：基准分支、默认分支，以及它们在远端的样子，都是完整的引用名。
// self 自己推送到远端的那条不算：推送过不等于合并了。
func mergeTargets(dir, base, def, self string) []string {
	upstream := map[string]string{} // 仓库里所有的分支，和本地分支设的 upstream
	refs, _ := gitOutput(dir, "for-each-ref", "--format=%(refname) %(upstream)", "refs/heads/", "refs/remotes/")
	for _, line := range strings.Split(refs, "\n") {
		ref, up, _ := strings.Cut(line, " ")
		upstream[ref] = up
	}
	remotes, _ := gitOutput(dir, "remote")
	remoteBranch := func(ref string) string { // refs/remotes/origin/main 返回 main
		for _, name := range strings.Fields(remotes) {
			if b, ok := strings.CutPrefix(ref, remoteRefs+name+"/"); ok {
				return b
			}
		}
		return ""
	}
	var out []string
	add := func(ref string) {
		if _, ok := upstream[ref]; ok && ref != localRefs+self && remoteBranch(ref) != self && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	addBranch := func(b string) {
		up, ok := upstream[localRefs+b]
		if !ok {
			add(remoteRefs + b)
			return
		}
		add(localRefs + b)
		if !strings.HasPrefix(up, remoteRefs) {
			up = remoteRefs + "origin/" + b
		}
		add(up)
	}
	addBranch(base)
	if _, local := upstream[localRefs+base]; !local {
		if b := remoteBranch(remoteRefs + base); b != "" {
			addBranch(b)
		} else if _, err := gitOutput(dir, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}"); err == nil {
			out = append(out, base) // 基准是标签或者某个提交
		}
	}
	addBranch(def)
	return out
}

const localRefs, remoteRefs = "refs/heads/", "refs/remotes/"

// mergedInto 找出 head 的改动已经进了 targets 里的哪一条，都没有则为空。
// 除了普通合并，也认得 GitHub 上的 Squash and merge 和 Rebase and merge。
func mergedInto(ctx context.Context, dir, head string, targets []string) string {
	short := func(ref string) string {
		return strings.TrimPrefix(strings.TrimPrefix(ref, localRefs), remoteRefs)
	}
	for _, target := range targets {
		if _, err := gitOutput(dir, "merge-base", "--is-ancestor", head, target); err == nil {
			return short(target)
		}
	}
	// 本地 main 落后于 origin/main 时，只用比 origin/main。
	if len(targets) > 1 {
		if out, err := gitOutput(dir, append([]string{"merge-base", "--independent"}, targets...)...); err == nil {
			tips := strings.Fields(out)
			targets = slices.DeleteFunc(slices.Clone(targets), func(ref string) bool {
				tip, err := gitOutput(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
				i := slices.Index(tips, tip)
				if i >= 0 {
					tips = slices.Delete(tips, i, i+1)
				}
				return err == nil && i < 0
			})
		}
	}
	// 落后很多的分支比对起来慢，超时就当没合并。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, target := range targets {
		// 分支里有合并提交时，解决冲突的改动不在逐个提交的比对里，只能拿总的改动去比。
		linear := countCommits(dir, "--merges", head, "--not", target) == 0
		if linear && samePatches(ctx, dir, nil, target, head) {
			return short(target)
		}
		// 只有一个提交时，总的改动就是它，刚才已经比过了。
		if linear && countCommits(dir, head, "--not", target) == 1 {
			continue
		}
		if squashMerged(ctx, dir, target, head) {
			return short(target)
		}
	}
	return ""
}

// samePatches 报告 head 独有的每个提交是不是都有一个改动一模一样的提交在 target 里。
// git 找相同改动时不看空白，只改了缩进的提交也会被当成已经有了，所以找出来以后再逐字比一遍。
func samePatches(ctx context.Context, dir string, env []string, target, head string) bool {
	git := func(stdin string, args ...string) (string, bool) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0"), env...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		return string(out), err == nil
	}
	// 每行一个提交，在另一边有相同改动的以 = 开头。
	marked := func(side string) (same []string, all bool) {
		out, ok := git("", "rev-list", "--no-merges", "--cherry-mark", side, head+"..."+target)
		lines := strings.Fields(out)
		for _, line := range lines {
			if commit, found := strings.CutPrefix(line, "="); found {
				same = append(same, commit)
			}
		}
		return same, ok && len(same) > 0 && len(same) == len(lines)
	}
	// 没有改动的提交算不出 id，不会出现在结果里。
	patchIDs := func(commits []string) (map[string]string, bool) {
		patches, ok := git(strings.Join(commits, "\n")+"\n", "diff-tree", "--stdin", "--root", "-r", "-p", "--full-index",
			"--no-color", "--no-renames", "--no-ext-diff", "--no-textconv")
		if !ok {
			return nil, false
		}
		out, ok := git(patches, "patch-id", "--verbatim") // git 2.39 才有；更旧的一律当没合并
		ids := map[string]string{}
		for _, line := range strings.Split(out, "\n") {
			if id, commit, found := strings.Cut(line, " "); found {
				ids[commit] = id
			}
		}
		return ids, ok
	}

	mine, all := marked("--left-only")
	if !all {
		return false
	}
	theirs, _ := marked("--right-only")
	want, ok := patchIDs(mine)
	if !ok || len(want) != len(mine) {
		return false
	}
	have, ok := patchIDs(theirs)
	if !ok {
		return false
	}
	known := map[string]bool{}
	for _, id := range have {
		known[id] = true
	}
	for _, id := range want {
		if !known[id] {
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
