package engine

import (
	"context"
	"os/exec"
)

// 工作区终端登录后，把连接留给同一台主机的新标签和后台操作用，需要密码的主机就不用再登录一次。
// 用 ssh 自带的连接共享；用户自己配了 ControlPath 时一切按用户的来。
//
// can_share：socket 路径在 macOS 上最多 103 字节，除去目录、%C（40）和 ssh 建 socket 时加的临时后缀（17），
// 留给 HOME 的只有 32。ControlPath 里的 ${HOME} 由 ssh 展开，HOME 里有空格或 % 也没关系。
//
// drop_dead：换网络或睡眠之后，共享连接可能已经断了但 ssh 还没发现，用它会一直卡着。所以先让远端
// 开一个必然被拒绝的转发，有回音就是活的，不会启动远端 shell；5 秒没回音就不再用这条连接。
// 停用前核对进程号，免得停掉别的标签刚建好的新连接。
const sshShareScript = `cp="ControlPath=\${HOME}/.hivetty/ssh/%C"
can_share() {
  ! printf "%s\n" "$1" | grep -q "^controlpath " && [ -n "$HOME" ] && [ "$(printf %s "$HOME" | wc -c)" -le 32 ]
}
drop_dead() {
  master=$("$ssh" -O check "$@" 2>&1 </dev/null) || return 0
  "$ssh" -o BatchMode=yes -o ControlMaster=no -W 127.0.0.1:1 "$@" </dev/null >/dev/null 2>&1 &
  probe=$!
  i=0
  while kill -0 "$probe" 2>/dev/null; do
    if [ "$i" -ge 50 ]; then
      { kill "$probe"; wait "$probe"; } 2>/dev/null
      [ "$("$ssh" -O check "$@" 2>&1 </dev/null)" != "$master" ] || "$ssh" -O stop "$@" >/dev/null 2>&1 </dev/null
      return 0
    fi
    sleep 0.1
    i=$((i + 1))
  done
}
`

const sshSharedScript = sshShareScript + `ssh=$1; shift
cfg=$("$ssh" -G "$@" 2>/dev/null) && can_share "$cfg" || exit 1
set -- -o "$cp" "$@"
drop_dead "$@"
"$ssh" -O check "$@" >/dev/null 2>&1 || exit 1
printf %s "$cp"`

// sshShareOptions 返回借用终端已登录连接的 ssh 参数；没有可用的连接时为空。dest 是 ssh 的主机参数。
func sshShareOptions(ctx context.Context, dest []string) []string {
	args := append([]string{"-c", sshSharedScript, "hivetty-share", sshBin}, dest...)
	out, err := exec.CommandContext(ctx, "/bin/sh", args...).Output()
	if err != nil {
		return nil
	}
	return []string{"-o", string(out)}
}
