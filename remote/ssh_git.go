package remote

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// sshDiff 连到远端采集。手机等 15 秒就报超时，得赶在它之前给出结果。
func (b *EngineBackend) sshDiff(ws *engine.Workspace) DiffView {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	info := ws.Info()
	res, state, err := engine.SSHDiffWithState(ctx, info.SSHHost, info.RemoteDir)
	if err != nil {
		res.Err = err.Error()
	}
	view := newDiffView(res)
	view.ReadOnly = err != nil // 没看到改动，谈不上评审
	view.NoMerge = true
	if err == nil {
		view.Git = sshGitView(res, state)
	}
	return view
}

func sshGitView(res engine.DiffResult, state engine.SSHGitState) *GitView {
	base := strings.TrimPrefix(res.BaseBranch, "origin/")
	repo := githubRepo(state.Origin)
	return &GitView{
		Target: state.Fingerprint, Repo: path.Base(state.Root), GitHub: repo, Branch: state.Branch, Base: base,
		CanCommit: state.Branch != "" && state.Dirty && state.Fingerprint != "",
		CanPR:     state.Branch != "" && state.Branch != base && state.HasHead && repo != "" && state.HasGH && state.Fingerprint != "",
	}
}

// sshGitErr 把「远端变了」换成手机认得的错误，页面会让用户刷新后再试。
func sshGitErr(err error) error {
	if errors.Is(err, engine.ErrSSHFilesChanged) || errors.Is(err, engine.ErrSSHBranchMoved) {
		return ErrGitTargetMoved
	}
	return err
}

func (b *EngineBackend) sshCommit(ctx context.Context, ws *engine.Workspace, expected, message string) (CommitResult, error) {
	info := ws.Info()
	hash, err := engine.SSHCommitReviewed(ctx, info.SSHHost, info.RemoteDir, expected, message)
	return CommitResult{Hash: hash}, sshGitErr(err)
}

func (b *EngineBackend) sshPullRequest(ctx context.Context, ws *engine.Workspace, expected, title, body, base string) (PullRequestResult, error) {
	info := ws.Info()
	res, state, err := engine.SSHDiffWithState(ctx, info.SSHHost, info.RemoteDir)
	if err != nil {
		return PullRequestResult{}, err
	}
	git := sshGitView(res, state)
	if git.Target != expected {
		return PullRequestResult{}, ErrGitTargetMoved
	}
	if !git.CanPR {
		return PullRequestResult{}, errors.New("创建 PR 需要独立开发分支、GitHub origin 和已安装的 gh CLI")
	}
	if base == "" {
		base = git.Base
	}
	if base == git.Branch {
		return PullRequestResult{}, errors.New("PR 目标分支必须与当前分支不同")
	}
	pr, existing, err := engine.SSHCreateDraftPullRequest(ctx, info.SSHHost, info.RemoteDir, state, title, body, base, git.GitHub)
	if err != nil {
		return PullRequestResult{}, sshGitErr(err)
	}
	return PullRequestResult{URL: pr.URL, Existing: existing}, nil
}
