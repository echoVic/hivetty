package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// sshDiffScript 一次连接取回 Diff 需要的全部 git 输出。基线的选法和 DetectDefaultBranch 一样；
// 开发机上常常没有本地的 main，这时用 origin 上的。每段最多 8 MB，未跟踪文件最多 200 个、每个 1 MB。
const sshDiffScript = `dir=$1
case $dir in "") dir=$HOME ;; "~") dir=$HOME ;; "~/"*) dir=$HOME/${dir#"~/"} ;; esac
say() { printf 'HIVETTY:%s\n' "$*"; }
CDPATH= cd -- "$dir" 2>/dev/null || { say nodir; exit 0; }
command -v git >/dev/null 2>&1 || { say nogit; exit 0; }
export GIT_PAGER=cat LC_ALL=C GIT_OPTIONAL_LOCKS=0
root=$(git rev-parse --show-toplevel 2>/dev/null) || { say norepo; exit 0; }
cd "$root" || exit 1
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

// SSHDiff 采集 host 上 remoteDir 所在仓库的改动，只读。
func SSHDiff(ctx context.Context, host, remoteDir string) (DiffResult, error) {
	var res DiffResult
	// 目录放进位置参数，脚本本身不拼接用户输入。
	out, err := runSSHScript(ctx, host, "set -- "+quoteRemoteArg(strings.TrimSpace(remoteDir))+"\n"+sshDiffScript)
	if err != nil {
		return res, err
	}
	shown := strings.TrimSpace(remoteDir)
	if shown == "" {
		shown = "~"
	}
	parts, files := map[string]string{}, map[string][]byte{}
	file, ended := "", false
	for _, l := range out {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "nodir":
			return res, fmt.Errorf("%s 上没有目录 %s", host, shown)
		case "nogit":
			return res, fmt.Errorf("%s 上没有安装 git", host)
		case "norepo":
			return res, fmt.Errorf("%s 上的 %s 不是 Git 仓库。Diff 看的是新建工作区时填的远端目录", host, shown)
		case "end":
			ended = true
			continue
		}
		data, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			return res, err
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
		return res, errors.New("远端 Diff 没有取完整")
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
	return assembleDiff(parts["branch"], parts["base"], run, func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}), nil
}
