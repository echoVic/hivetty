package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// sshBin 是系统的 ssh；测试里换成假的。
var sshBin = "ssh"

type sshTarget struct {
	dest string // host 或 user@host
	port string // 空表示由 ssh 配置决定
}

// parseSSHHost 解析用户填的主机：host、user@host、host:port、user@host:port、[IPv6]:port。
func parseSSHHost(raw string) (sshTarget, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sshTarget{}, errors.New("请填写 SSH 主机")
	}
	invalid := fmt.Errorf("SSH 主机 %q 无效", raw)
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return sshTarget{}, invalid
	}
	user, host, port, hasPort := "", raw, "", false
	if i := strings.LastIndex(raw, "@"); i >= 0 {
		user, host = raw[:i], raw[i+1:]
		if user == "" || user[0] == '-' {
			return sshTarget{}, invalid
		}
	}
	if strings.HasPrefix(host, "[") {
		inner, rest, ok := strings.Cut(host[1:], "]")
		if !ok || (rest != "" && rest[0] != ':') {
			return sshTarget{}, invalid
		}
		host = inner
		if rest != "" {
			port, hasPort = rest[1:], true
		}
	} else if strings.Count(host, ":") == 1 {
		host, port, hasPort = strings.Cut(host, ":")
	}
	if host == "" || host[0] == '-' {
		return sshTarget{}, invalid
	}
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return sshTarget{}, invalid
		}
		port = strconv.Itoa(n)
	}
	if user != "" {
		host = user + "@" + host
	}
	return sshTarget{dest: host, port: port}, nil
}

// buildSSHCommand 返回 SSH 终端的启动命令：本地 sh 脚本包着 ssh，断线后等回车重连。
func buildSSHCommand(host, remoteDir string) ([]string, error) {
	target, err := parseSSHHost(host)
	if err != nil {
		return nil, err
	}
	remoteDir = strings.TrimSpace(remoteDir)
	if strings.ContainsFunc(remoteDir, unicode.IsControl) {
		return nil, fmt.Errorf("远端目录 %q 不能包含控制字符", remoteDir)
	}
	dest := []string{"--", target.dest}
	if target.port != "" {
		dest = append([]string{"-p", target.port}, dest...)
	}
	argv := []string{"/bin/sh", "-c", sshWrapperScript(), "hivetty-ssh", sshBin, "-t"}
	if sshLacksKeepAlive(dest) {
		argv = append(argv, "-o", "ServerAliveInterval=30")
	}
	if remoteDir != "" {
		argv = append(argv, "-o", "RemoteCommand=none")
	}
	argv = append(argv, dest...)
	if remoteDir != "" {
		argv = append(argv, remoteShellCommand(remoteDir))
	}
	return argv, nil
}

// sshLacksKeepAlive 判断用户的配置对这台主机有没有开保活；查不出来就当作有，不去覆盖。
func sshLacksKeepAlive(dest []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshBin, append([]string{"-G"}, dest...)...)
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "serveraliveinterval 0" {
			return true
		}
	}
	return false
}

// quoteRemoteArg 给远端登录 shell 加引号。fish 的单引号里反斜杠有特殊含义，tcsh 的双引号里反斜杠
// 不转义、单引号里的 ! 会做历史展开，所以单引号挪到双引号里，反斜杠和 ! 挪到引号外转义，
// sh、zsh、fish、tcsh 读出来一致。
func quoteRemoteArg(s string) string {
	return "'" + strings.NewReplacer(`'`, `'"'"'`, `\`, `'\\'`, `!`, `'\!'`).Replace(s) + "'"
}

// 这段脚本里不能有单引号和反斜杠。
const remoteDirScript = `d=$1; case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac; CDPATH= cd -- "$d" 2>/dev/null || echo "$2" >&2; exec "${SHELL:-/bin/sh}" -l`

// remoteShellCommand 是在远端执行的命令：进入目录（进不去就提示并留在家目录），再启动登录 shell。
func remoteShellCommand(dir string) string {
	note := "[SSH 进不去远端目录，已留在家目录]"
	if englishUI() {
		note = "[SSH could not enter the remote folder; staying in the home folder]"
	}
	return "exec sh -c " + quoteRemoteArg(remoteDirScript) + " hivetty " + quoteRemoteArg(dir) + " " + quoteRemoteArg(note)
}

func sshWrapperScript() string {
	note := "[SSH 连接已断开，按回车重连，Ctrl-C 结束]"
	if englishUI() {
		note = "[SSH disconnected. Press Enter to reconnect, Ctrl-C to quit]"
	}
	return strings.Replace(sshWrapperTemplate, "{{note}}", note, 1)
}

// ssh 自己出错（连不上、断线）时退出码是 255，其余是远端 shell 的退出码。
// ?1049l 退出全屏时会恢复保存过的光标，没进过全屏就会跳到左上角，所以先用 ESC 7 存下当前位置。
const sshWrapperTemplate = `trap ':' INT
while :; do
  "$@"
  ec=$?
  [ "$ec" -eq 255 ] || exit "$ec"
  stty sane 2>/dev/null
  printf '\0337\033[?1049l'
  trap - INT
  printf '\033[?9;1000;1002;1003;1004;1005;1006;1015;1016;2004l\033[=0;1u\033[>4;0m\033[?25h\r\n\033[2m{{note}}\033[0m\r\n'
  IFS= read -r _ || exit 255
  trap ':' INT
done`
