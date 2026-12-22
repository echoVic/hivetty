package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// sshRepoPrelude 进入 $1 所在仓库的根目录，再把 $1 移走，后面的脚本从自己的参数开始数。
// 脚本是从标准输入读的，所以会跑 hook 或外部程序的命令都要接 </dev/null，免得把后面的脚本吃掉。
// 非登录 shell 的 PATH 里常常没有 gh，所以补上几个常见的安装位置。
const sshRepoPrelude = `dir=$1; shift
case $dir in "") dir=$HOME ;; "~") dir=$HOME ;; "~/"*) dir=$HOME/${dir#"~/"} ;; esac
say() { printf 'HIVETTY:%s\n' "$*"; }
fail() { say "fail $1 $(printf %s "$2" | tail -c 2000 | base64 | tr -d '\n')"; exit 0; }
fingerprint() (
  export LC_ALL=C GIT_OPTIONAL_LOCKS=0
  {
    git rev-parse HEAD; git symbolic-ref HEAD; git remote get-url --push origin
    git status --porcelain --untracked-files=all
    git diff --no-ext-diff --no-textconv --binary
    git diff --cached --no-ext-diff --no-textconv --binary
    git ls-files --others --exclude-standard -z | xargs -0 cksum
  } 2>/dev/null </dev/null | git hash-object --stdin
)
same_state() { [ "$(fingerprint)" = "$1" ] || { say changed; exit 0; }; }
same_branch() { [ "$(git branch --show-current)" = "$1" ] || { say moved; exit 0; }; }
CDPATH= cd -- "$dir" 2>/dev/null || { say nodir; exit 0; }
command -v git >/dev/null 2>&1 || { say nogit; exit 0; }
root=$(git rev-parse --show-toplevel 2>/dev/null) || { say norepo; exit 0; }
cd "$root" || exit 1
PATH=$PATH:$HOME/.local/bin:$HOME/bin:/usr/local/bin:/opt/homebrew/bin:/home/linuxbrew/.linuxbrew/bin
export PATH GIT_TERMINAL_PROMPT=0 GH_PROMPT_DISABLED=1
`

// 远端仓库和看 Diff 时不一样了，没有执行。
var (
	ErrSSHBranchMoved  = errors.New("远端已经切换了分支，请刷新 Diff 后重试")
	ErrSSHFilesChanged = errors.New("远端的文件已经变了，请刷新 Diff 后重试")
)

// runSSHRepoScript 在 host 上 remoteDir 所在仓库的根目录执行 script，args 是它的位置参数。
// 用户输入只放进位置参数，不拼进脚本。
func runSSHRepoScript(ctx context.Context, host, remoteDir, script string, args ...string) ([]string, error) {
	remoteDir = strings.TrimSpace(remoteDir)
	set := "set -- " + quoteRemoteArg(remoteDir)
	for _, a := range args {
		set += " " + quoteRemoteArg(a)
	}
	out, err := runSSHScript(ctx, host, set+"\n"+sshRepoPrelude+script)
	if err != nil {
		return nil, err
	}
	if remoteDir == "" {
		remoteDir = "~"
	}
	for _, l := range out {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "nodir":
			return nil, fmt.Errorf("%s 上没有目录 %s", host, remoteDir)
		case "nogit":
			return nil, fmt.Errorf("%s 上没有安装 git", host)
		case "norepo":
			return nil, fmt.Errorf("%s 上的 %s 不是 Git 仓库。Diff 看的是新建工作区时填的远端目录", host, remoteDir)
		case "moved":
			return nil, ErrSSHBranchMoved
		case "changed":
			return nil, ErrSSHFilesChanged
		case "nochange":
			return nil, errors.New("当前没有可提交的改动")
		case "nogh":
			return nil, fmt.Errorf("%s 上没有 gh，请先在上面安装并运行 gh auth login", host)
		case "fail":
			step, enc, _ := strings.Cut(val, " ")
			detail, _ := base64.StdEncoding.DecodeString(enc)
			msg := strings.TrimSpace(strings.ToValidUTF8(string(detail), ""))
			switch step {
			case "add":
				return nil, fmt.Errorf("git add 失败: %s", msg)
			case "commit":
				return nil, fmt.Errorf("git commit 失败: %s", msg)
			case "push":
				return nil, fmt.Errorf("git push 失败: %s", msg)
			case "prlist":
				return nil, fmt.Errorf("查询 GitHub PR 失败，请检查 %s 上的 gh 登录: %s", host, msg)
			case "pr":
				return nil, fmt.Errorf("分支已推送，但 gh pr create 失败: %s", msg)
			}
			return nil, fmt.Errorf("还原改动块失败: %s", msg)
		}
	}
	return out, nil
}

const sshCommitScript = `if [ -n "$3" ]; then same_state "$3"; else same_branch "$2"; fi
out=$(git add -A 2>&1 </dev/null) || fail add "$out"
out=$(git diff --cached --quiet 2>&1 </dev/null)
case $? in 0) say nochange; exit 0 ;; 1) ;; *) fail commit "$out" ;; esac
out=$(git commit -m "$1" 2>&1 </dev/null) || fail commit "$out"
say "hash $(git rev-parse --short HEAD)"
`

// SSHCommit 暂存并提交远端仓库的全部改动，返回短 hash。branch 是 Diff 里看到的分支，变了就不提交。
func SSHCommit(ctx context.Context, host, remoteDir, branch, message string) (string, error) {
	return sshCommit(ctx, host, remoteDir, branch, "", message)
}

// SSHCommitReviewed 只在远端仓库仍是 fingerprint 那一刻的样子时提交，保证提交的就是看过的。
func SSHCommitReviewed(ctx context.Context, host, remoteDir, fingerprint, message string) (string, error) {
	if fingerprint == "" {
		return "", ErrSSHFilesChanged
	}
	return sshCommit(ctx, host, remoteDir, "", fingerprint, message)
}

func sshCommit(ctx context.Context, host, remoteDir, branch, fingerprint, message string) (string, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return "", errors.New("提交说明不能为空")
	}
	out, err := runSSHRepoScript(ctx, host, remoteDir, sshCommitScript, message, branch, fingerprint)
	if err != nil {
		return "", err
	}
	for _, l := range out {
		if hash, ok := strings.CutPrefix(l, "hash "); ok {
			return hash, nil
		}
	}
	return "", fmt.Errorf("%s 没有返回提交结果，请刷新 Diff 查看", host)
}

// 未跟踪的新文件没有旧内容可还原，直接删除；删之前确认内容还是 Diff 里看到的那些。
const sshRevertScript = `if [ -n "$2" ] && ! git ls-files --error-unmatch -- "$2" >/dev/null 2>&1; then
  [ -f "$2" ] && [ ! -L "$2" ] && [ "$(cat < "$2")" = "$3" ] || { say changed; exit 0; }
  out=$(rm -f -- "$2" 2>&1) || fail revert "$out"
  say reverted; exit 0
fi
out=$(printf %s "$1" | git apply --reverse --whitespace=nowarn - 2>&1) ||
  out=$(printf %s "$1" | git apply --reverse --whitespace=nowarn --unidiff-zero - 2>&1) || fail revert "$out"
say reverted
`

// SSHRevertHunk 在远端仓库里反向应用一个改动块。
func SSHRevertHunk(ctx context.Context, host, remoteDir, patch string) error {
	if strings.TrimSpace(patch) == "" {
		return errors.New("patch 内容不能为空")
	}
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}
	added, content := newFileInPatch(patch), ""
	if added != "" {
		var lines []string
		_, hunk, _ := strings.Cut(patch, "\n@@ ") // 跳过文件头，它也以 + 开头
		for _, l := range strings.Split(hunk, "\n") {
			if strings.HasPrefix(l, "+") {
				lines = append(lines, l[1:])
			}
		}
		content = strings.TrimRight(strings.Join(lines, "\n"), "\n") // $(...) 也会去掉结尾的换行
	}
	out, err := runSSHRepoScript(ctx, host, remoteDir, sshRevertScript, patch, added, content)
	if err == nil && !containsLine(out, "reverted") {
		err = fmt.Errorf("%s 没有返回还原结果，请刷新 Diff 查看", host)
	}
	return err
}

func containsLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// 带 $6（GitHub 仓库）时创建草稿，并先找这个分支已有的 PR。
const sshPullRequestScript = `if [ -n "$5" ]; then same_state "$5"; else same_branch "$1"; fi
command -v gh >/dev/null 2>&1 || { say nogh; exit 0; }
branch=$1 base=$4 repo=$6
if [ -n "$repo" ]; then
  out=$(gh pr list --repo "github.com/$repo" --head "$branch" --base "$base" --state open --json url,isCrossRepository \
    --jq '.[] | select(.isCrossRepository | not) | .url' 2>&1 </dev/null) || fail prlist "$out"
  if [ -n "$out" ]; then say "existing $(printf %s "$out" | base64 | tr -d '\n')"; exit 0; fi
fi
set -- --title "$2" --body "$3"
[ -z "$base" ] || set -- "$@" --base "$base"
[ -z "$repo" ] || set -- "$@" --draft --head "$branch" --repo "github.com/$repo"
out=$(git push -u origin HEAD 2>&1 </dev/null) || fail push "$out"
out=$(gh pr create "$@" 2>&1 </dev/null) || fail pr "$out"
say "pr $(printf %s "$out" | base64 | tr -d '\n')"
`

// 远端可能用的是 GitHub Enterprise，不限定域名。
var sshPRURL = regexp.MustCompile(`https://\S+/pull/(\d+)`)

// SSHCreatePullRequest 在远端推送 branch，并用远端的 gh 创建 PR。
func SSHCreatePullRequest(ctx context.Context, host, remoteDir, branch, title, body, base string) (*PRStatus, error) {
	pr, _, err := sshCreatePullRequest(ctx, host, remoteDir, branch, "", title, body, base, "")
	return pr, err
}

// SSHCreateDraftPullRequest 只在远端仓库仍是 state 那一刻的样子时推送，并在 GitHub 仓库 repo 创建草稿 PR。
// 这个分支已有打开的 PR 时直接返回它，existing 为 true。
func SSHCreateDraftPullRequest(ctx context.Context, host, remoteDir string, state SSHGitState, title, body, base, repo string) (pr *PRStatus, existing bool, err error) {
	if state.Fingerprint == "" || repo == "" {
		return nil, false, ErrSSHFilesChanged
	}
	return sshCreatePullRequest(ctx, host, remoteDir, state.Branch, state.Fingerprint, title, body, base, repo)
}

func sshCreatePullRequest(ctx context.Context, host, remoteDir, branch, fingerprint, title, body, base, repo string) (*PRStatus, bool, error) {
	title = strings.TrimSpace(title)
	base = strings.TrimPrefix(strings.TrimSpace(base), "origin/")
	if title == "" {
		return nil, false, errors.New("PR 标题不能为空")
	}
	if branch == "" || branch == base {
		return nil, false, fmt.Errorf("请先切出独立开发分支再创建 PR（当前分支 %s）", branch)
	}
	out, err := runSSHRepoScript(ctx, host, remoteDir, sshPullRequestScript, branch, title, strings.TrimSpace(body), base, fingerprint, repo)
	if err != nil {
		return nil, false, err
	}
	for _, l := range out {
		key, enc, _ := strings.Cut(l, " ")
		if key != "pr" && key != "existing" {
			continue
		}
		text, _ := base64.StdEncoding.DecodeString(enc)
		pr := &PRStatus{State: "OPEN", Title: title, IsDraft: repo != ""}
		if m := sshPRURL.FindStringSubmatch(string(text)); m != nil {
			pr.URL = m[0]
			_, _ = fmt.Sscan(m[1], &pr.Number)
		}
		return pr, key == "existing", nil
	}
	return nil, false, fmt.Errorf("%s 没有返回 PR 结果，请在 GitHub 上查看", host)
}

// ErrNoRemoteAgent 表示远端主终端里没有能收批注的 agent。
var ErrNoRemoteAgent = errors.New("没有检测到远端 Agent，或它正在等确认，批注没有发送")

// remoteAgentReady 判断 SSH 终端的另一头是不是一个能收消息的 agent。
// 停在 shell 时，贴过去的文字会被当成命令执行；停在确认框时，回车会变成同意。
func (s *Workspace) remoteAgentReady(t *WorkspaceTerminal) bool {
	state, reason := s.DetectTerminalState(t)
	if reason.Source != "osc7501" || (state != AgentStateIdle && state != AgentStateWorking && state != AgentStateDone) {
		return false
	}
	root, _ := t.PTY.ProgramStatus()
	return root != nil && sshAgentTitles[root.App] != ""
}
