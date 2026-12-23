package remote

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine"
)

var errGitBusy = errors.New("另一项 Git 操作正在进行，请稍后再试")
var githubOrigin = regexp.MustCompile(`(?i)^(?:https://github\.com/|ssh://git@github\.com/|git@github\.com:)([a-z0-9_-]+/[a-z0-9_.-]+)$`)

func githubRepo(origin string) string {
	if match := githubOrigin.FindStringSubmatch(origin); len(match) > 0 {
		return strings.TrimSuffix(match[1], ".git")
	}
	return ""
}

type gitTarget struct {
	GitView
	root, head, origin string
}

func gitRead(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return strings.TrimSuffix(string(out), "\n"), err
}

func hashGitChanges(ctx context.Context, root string, digest hash.Hash) error {
	for _, mode := range [][]string{nil, {"--cached"}} {
		args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--binary", "--ignore-submodules=none"}, mode...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		cmd.Stdout = digest
		if err := cmd.Run(); err != nil {
			return err
		}
		digest.Write([]byte{0})
	}
	paths, err := gitRead(ctx, root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	for rel := range strings.SplitSeq(strings.TrimSuffix(paths, "\x00"), "\x00") {
		if rel == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(root, rel)
		if err := hashUntrackedGitPath(ctx, path, rel, digest); err != nil {
			return err
		}
	}
	return nil
}

func hashUntrackedGitPath(ctx context.Context, path, rel string, digest hash.Hash) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	fmt.Fprintf(digest, "%s\x00%o\x00%d\x00", rel, fi.Mode(), fi.Size())
	switch {
	case fi.Mode().IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(digest, &gitSnapshotReader{ctx: ctx, Reader: f})
		return err
	case fi.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(path)
		io.WriteString(digest, link)
		return err
	case fi.IsDir():
		head, err := gitRead(ctx, path, "rev-parse", "--verify", "HEAD")
		io.WriteString(digest, head)
		return err
	default:
		return fmt.Errorf("unexpected file type at %q", rel)
	}
}

type gitSnapshotReader struct {
	ctx context.Context
	io.Reader
}

func (r *gitSnapshotReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func inspectGitTarget(ctx context.Context, ws *engine.Workspace) *gitTarget {
	if ws.RequireLocal() != nil {
		return nil
	}
	dir := ws.EffectiveDir()
	root, err := gitRead(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || root == "" {
		return nil
	}
	status, err := gitRead(ctx, root, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none", "-z")
	if err != nil {
		return nil
	}
	ref, _ := gitRead(ctx, root, "symbolic-ref", "--quiet", "HEAD")
	branch, _ := strings.CutPrefix(ref, "refs/heads/")
	head, _ := gitRead(ctx, root, "rev-parse", "--verify", "HEAD")
	origin, _ := gitRead(ctx, root, "remote", "get-url", "--all", "--push", "origin")
	base := engine.BaseBranchName(root, ws.BaseBranch)
	if ws.Kind == engine.WorkspaceKindLocal || base == "" {
		remoteHead, _ := gitRead(ctx, root, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
		base = strings.TrimPrefix(remoteHead, "refs/remotes/origin/")
		if base == "" {
			base = engine.DetectDefaultBranch(root)
		}
	}
	repo := githubRepo(origin)
	_, ghErr := exec.LookPath("gh")
	// A review can outlive a local terminal's CWD, a branch switch, or a local commit.
	digest := sha256.New()
	io.WriteString(digest, strings.Join([]string{ws.ID, root, branch, head, origin, base, status, ""}, "\x00"))
	canCommit := branch != "" && status != "" && hashGitChanges(ctx, root, digest) == nil
	return &gitTarget{root: root, head: head, origin: origin, GitView: GitView{
		Target: fmt.Sprintf("%x", digest.Sum(nil)), Repo: filepath.Base(root),
		GitHub: repo, Branch: branch, Base: base, CanCommit: canCommit,
		CanPR: branch != "" && branch != base && head != "" && repo != "" && ghErr == nil,
	}}
}

func (b *EngineBackend) checkedGitTarget(ctx context.Context, wid, expected string) (*engine.Workspace, *gitTarget, error) {
	ws, err := b.get(wid)
	if err != nil {
		return nil, nil, err
	}
	if err := ws.RequireLocal(); err != nil {
		return nil, nil, err
	}
	target := inspectGitTarget(ctx, ws)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if target == nil || target.Target != expected {
		return nil, nil, ErrGitTargetMoved
	}
	return ws, target, nil
}

func (b *EngineBackend) Commit(ctx context.Context, wid, expected, message string) (CommitResult, error) {
	if !b.gitMu.TryLock() {
		return CommitResult{}, errGitBusy
	}
	defer b.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if ws, err := b.get(wid); err == nil && ws.Kind == engine.WorkspaceKindSSH {
		return b.sshCommit(ctx, ws, expected, message)
	}
	ws, target, err := b.checkedGitTarget(ctx, wid, expected)
	if err != nil {
		return CommitResult{}, err
	}
	if !target.CanCommit {
		return CommitResult{}, errors.New("当前分支没有可提交的改动")
	}
	hash, err := engine.CommitWorkspaceChangesContext(ctx, target.root, message, target.Branch, target.head)
	// git add may have succeeded even when a commit hook rejected the commit.
	ws.InvalidateDiffStat()
	b.wm.PublishEvent(engine.Event{Type: engine.EventWorkspaceUpdated, WorkspaceID: wid, At: time.Now()})
	return CommitResult{Hash: hash}, err
}

func existingGitHubPR(ctx context.Context, target *gitTarget, base string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "list", "--repo", "github.com/"+target.GitHub,
		"--head="+target.Branch, "--base="+base, "--state", "open", "--json", "url,isCrossRepository")
	cmd.Dir = target.root
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("无法查询 GitHub PR，请在 Mac 上检查 gh 登录和仓库访问权限")
	}
	var prs []struct {
		URL               string `json:"url"`
		IsCrossRepository bool   `json:"isCrossRepository"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return "", fmt.Errorf("读取 GitHub PR 列表失败: %w", err)
	}
	for _, pr := range prs {
		if !pr.IsCrossRepository && pr.URL != "" {
			return pr.URL, nil
		}
	}
	return "", nil
}

func (b *EngineBackend) PullRequest(ctx context.Context, wid, expected, title, body, base string) (PullRequestResult, error) {
	if !b.gitMu.TryLock() {
		return PullRequestResult{}, errGitBusy
	}
	defer b.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	if ws, err := b.get(wid); err == nil && ws.Kind == engine.WorkspaceKindSSH {
		return b.sshPullRequest(ctx, ws, expected, title, body, base)
	}
	_, target, err := b.checkedGitTarget(ctx, wid, expected)
	if err != nil {
		return PullRequestResult{}, err
	}
	if !target.CanPR {
		return PullRequestResult{}, errors.New("创建 PR 需要独立开发分支、GitHub origin 和已安装的 gh CLI")
	}
	if base == "" {
		base = target.Base
	}
	if base == target.Branch {
		return PullRequestResult{}, errors.New("PR 目标分支必须与当前分支不同")
	}
	if _, err := gitRead(ctx, target.root, "check-ref-format", "refs/heads/"+base); err != nil {
		return PullRequestResult{}, fmt.Errorf("%w: PR 目标分支无效", ErrBadParams)
	}
	if existing, err := existingGitHubPR(ctx, target, base); err != nil || existing != "" {
		return PullRequestResult{URL: existing, Existing: existing != ""}, err
	}
	if _, _, err := b.checkedGitTarget(ctx, wid, expected); err != nil {
		return PullRequestResult{}, err
	}
	pr, err := engine.CreateDraftPullRequest(ctx, target.root, title, body, base, engine.DraftPullRequestSource{
		Branch: target.Branch, Commit: target.head, Origin: target.origin, Repo: target.GitHub,
	})
	if err != nil {
		if existing, _ := existingGitHubPR(ctx, target, base); existing != "" {
			return PullRequestResult{URL: existing, Existing: true}, nil
		}
		return PullRequestResult{}, err
	}
	return PullRequestResult{URL: pr.URL}, nil
}
