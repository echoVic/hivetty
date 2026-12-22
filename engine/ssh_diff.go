package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
)

// sshDiffScript 一次连接取回 Diff 需要的全部 git 输出。基线的选法和 DetectDefaultBranch 一样；
// 开发机上常常没有本地的 main，这时用 origin 上的。每段最多 8 MB，未跟踪文件最多 200 个、每个 1 MB。
const sshDiffScript = `export GIT_PAGER=cat LC_ALL=C GIT_OPTIONAL_LOCKS=0
has() { git show-ref --verify --quiet "$1"; }
branch=$(git branch --show-current)
head=$(git symbolic-ref --quiet --short refs/remotes/origin/HEAD)
head=${head#origin/}
base=
for b in "$head" main master; do
  [ -n "$b" ] || continue
  if has "refs/heads/$b"; then base=$b; break; fi
  if has "refs/remotes/origin/$b"; then base=origin/$b; break; fi
done
[ -n "$base" ] || base=${branch:-main}
send() { k=$1; shift; printf 'HIVETTY:%s ' "$k"; "$@" 2>/dev/null | head -c 8388608 | base64 | tr -d '\n'; echo; }
g() { git -c core.quotePath=false "$@"; }
[ -z "$1" ] || say "state $(fingerprint)"
if git rev-parse --verify --quiet HEAD >/dev/null; then say head; fi
if [ -n "$(git status --porcelain)" ]; then say dirty; fi
if command -v gh >/dev/null 2>&1; then say gh; fi
send root printf %s "$root"
send origin git remote get-url --push origin
send branch printf %s "$branch"
send base printf %s "$base"
send work-stat g diff --numstat
send work g diff
send staged-stat g diff --cached --numstat
send staged g diff --cached
send commits-stat g diff "$base...HEAD" --numstat
send commits g diff "$base...HEAD"
send untracked g ls-files --others --exclude-standard
g ls-files --others --exclude-standard | head -n 200 | while IFS= read -r f; do
  [ -f "$f" ] && [ "$(wc -c < "$f")" -le 1048576 ] || continue
  send file printf %s "$f"
  send content cat -- "$f"
done
say end
`

// SSHGitState 是采集 Diff 那一刻远端仓库的状态。
type SSHGitState struct {
	// Fingerprint 概括分支、HEAD、origin 和全部未提交的内容。它在内容之前采集，
	// 所以采集途中有变化时，后面拿它去提交只会被拒绝，不会提交没看过的东西。
	Fingerprint           string
	Root, Origin, Branch  string
	HasHead, Dirty, HasGH bool
}

// SSHDiff 采集 host 上 remoteDir 所在仓库的改动，只读。
func SSHDiff(ctx context.Context, host, remoteDir string) (DiffResult, error) {
	res, _, err := sshDiff(ctx, host, remoteDir, "")
	return res, err
}

// SSHDiffWithState 还会算 Fingerprint。它要读完所有未跟踪的文件，大仓库里比较慢，用得上时才算。
func SSHDiffWithState(ctx context.Context, host, remoteDir string) (DiffResult, SSHGitState, error) {
	return sshDiff(ctx, host, remoteDir, "state")
}

func sshDiff(ctx context.Context, host, remoteDir, withState string) (DiffResult, SSHGitState, error) {
	var res DiffResult
	var state SSHGitState
	out, err := runSSHRepoScript(ctx, host, remoteDir, sshDiffScript, withState)
	if err != nil {
		return res, state, err
	}
	parts, files := map[string]string{}, map[string][]byte{}
	file, ended := "", false
	for _, l := range out {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "end":
			ended = true
			continue
		case "state":
			state.Fingerprint = val
			continue
		case "head":
			state.HasHead = true
			continue
		case "dirty":
			state.Dirty = true
			continue
		case "gh":
			state.HasGH = true
			continue
		}
		data, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			return res, state, err
		}
		switch key {
		case "file":
			file = string(data)
		case "content":
			files[file] = data
		default:
			parts[key] = string(data)
		}
	}
	if !ended {
		return res, state, errors.New("远端 Diff 没有取完整")
	}
	run := func(args ...string) (string, error) {
		stat := ""
		if args[len(args)-1] == "--numstat" {
			stat = "-stat"
			args = args[:len(args)-1]
		}
		switch strings.Join(args, " ") {
		case "diff":
			return parts["work"+stat], nil
		case "diff --cached":
			return parts["staged"+stat], nil
		case "ls-files --others --exclude-standard":
			return parts["untracked"], nil
		}
		return parts["commits"+stat], nil
	}
	state.Root, state.Origin, state.Branch = parts["root"], strings.TrimSpace(parts["origin"]), parts["branch"]
	return assembleDiff(parts["branch"], parts["base"], run, func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}), state, nil
}
