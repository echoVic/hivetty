package engine

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// sshBin 是系统的 ssh；测试里换成假的。
var sshBin = "ssh"

type sshTarget struct {
	dest string // host 或 user@host
	port string // 空表示由 ssh 配置决定
}

// args 是 ssh 命令行里指定主机的部分。
func (t sshTarget) args() []string {
	if t.port == "" {
		return []string{"--", t.dest}
	}
	return []string{"-p", t.port, "--", t.dest}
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

// sshTerminal 描述一个 SSH 终端连上之后做什么。
type sshTerminal struct {
	host    string
	dir     string // 远端目录，空表示家目录
	session string // 断线后保留的远端会话，空表示不保留

	// 以下只用于主终端。
	repo, branch string   // branch 非空时，dir 是从 repo 建出来的 worktree
	agent        string   // 显示用的名字
	agentArgv    []string // 空表示只开 shell
}

// buildSSHCommand 返回最普通的 SSH 终端的启动命令。
func buildSSHCommand(host, remoteDir string) ([]string, error) {
	return sshTerminal{host: host, dir: remoteDir}.command()
}

// command 返回启动命令：本地 sh 脚本包着 ssh，断线后重连。
func (t sshTerminal) command() ([]string, error) {
	target, err := parseSSHHost(t.host)
	if err != nil {
		return nil, err
	}
	t.dir = strings.TrimSpace(t.dir)
	for _, d := range []string{t.dir, t.repo, t.branch} {
		if strings.ContainsFunc(d, unicode.IsControl) {
			return nil, fmt.Errorf("远端目录或分支 %q 不能包含控制字符", d)
		}
	}
	mode, remote := "", ""
	if t.dir != "" || len(t.agentArgv) > 0 {
		remote = "exec " + t.startCommand()
	}
	if t.session != "" {
		mode = "keep"
		if remote == "" {
			mode = "soft" // 只是开个 shell：用户的配置里有 RemoteCommand 时听它的
		}
		remote = t.keepCommand()
	}
	argv := []string{"/bin/sh", "-c", sshWrapperScript(), "hivetty-ssh", mode, remote, sshBin, "-t"}
	return append(argv, target.args()...), nil
}

// quoteRemoteArg 给远端登录 shell 加引号。fish 的单引号里反斜杠有特殊含义，tcsh 的双引号里反斜杠
// 不转义、单引号里的 ! 会做历史展开，所以单引号挪到双引号里，反斜杠和 ! 挪到引号外转义，
// sh、zsh、fish、tcsh 读出来一致。
func quoteRemoteArg(s string) string {
	return "'" + strings.NewReplacer(`'`, `'"'"'`, `\`, `'\\'`, `!`, `'\!'`).Replace(s) + "'"
}

// remoteStartScript 在远端执行：进入目录（进不去就提示并留在家目录），需要时建 worktree、启动 Agent，
// 最后换成登录 shell。整段要写成一行，tcsh 的引号里不能换行。
//
// worktree 建过就直接进去，所以重连时再跑一遍也没关系。建不成就不启动 Agent，免得它改到主目录。
// Agent 交给登录 shell 启动，nvm 之类在配置文件里设的 PATH 才有效；前后各发一个标记，
// daemon 靠它知道另一头是不是 Agent（见 pty.Session.AgentRunning）。
// 末尾的 exit 不能省：bash 和 zsh 会用最后一条命令顶替自己，那样就没人把终端的前台交还给后面的 shell。
const remoteStartScript = `go() { d=$1; case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac; CDPATH= cd -- "$d" 2>/dev/null; }; ` +
	`say() { printf "\033[2m%s\033[0m\n" "$1" >&2; }; ` +
	`dir=$1 nodir=$2 repo=$3 branch=$4 notree=$5 agent=$6 missing=$7 back=$8 sh=${SHELL:-/bin/sh}; ` +
	`if go "$dir"; then :; ` +
	`elif tree=$d; [ -z "$branch" ] || ! go "$repo"; then say "$nodir"; agent=; ` +
	`elif mkdir -p "${tree%/*}" && ` +
	`if git show-ref --verify --quiet "refs/heads/$branch"; then git worktree add "$tree" "$branch"; else git worktree add -b "$branch" "$tree"; fi && ` +
	`go "$dir"; then :; ` +
	`else say "$notree"; agent=; fi; ` +
	`if [ -n "$agent" ]; then ` +
	`case ${sh##*/} in sh|dash|ash|bash|ksh|zsh) f=-lic e="; exit \$?" ;; fish) f=-lic e="; exit \$status" ;; csh|tcsh) f=-ic e="; exit \$status" ;; *) f=-ic e= ;; esac; ` +
	`trap : INT QUIT; "$sh" $f "$agent$e"; ec=$?; trap - INT QUIT; ` +
	`printf "\033]7501;hivetty=end\007\033]7501;state=clear\007\033[?9;1000;1002;1003;1004;1005;1006;1015;1016;2004l\033[=0;1u\033[>4;0m\033[?25h\r\n"; ` +
	`if [ "$ec" -eq 127 ]; then say "$missing"; else say "$back"; fi; fi; ` +
	`exec "$sh" -l`

// startCommand 是远端终端里执行的命令。
func (t sshTerminal) startCommand() string {
	nodir, notree := "[SSH 进不去远端目录，已留在家目录]", "[没有建成独立分支，已留在原来的目录，Agent 没有启动]"
	missing, back := "[远端没有找到 %s，装好后在这里运行就行]", "[%s 已退出 · 已回到 Shell]"
	if englishUI() {
		nodir, notree = "[SSH could not enter the remote folder; staying in the home folder]", "[Could not create the separate branch; staying in the original folder, agent not started]"
		missing, back = "[%s was not found on the remote host; install it and run it here]", "[%s exited · back in the shell]"
	}
	dir, agent := t.dir, ""
	if dir == "" {
		dir = "~"
	}
	if len(t.agentArgv) > 0 {
		agent = `printf "\033]7501;hivetty=run\007"; ` + remoteCommandLine(t.agentArgv)
		missing, back = fmt.Sprintf(missing, t.agentArgv[0]), fmt.Sprintf(back, t.agent)
		if englishUI() {
			nodir = "[SSH could not enter the remote folder; staying in the home folder, agent not started]"
		} else {
			nodir = "[SSH 进不去远端目录，已留在家目录，Agent 没有启动]"
		}
	} else {
		missing, back = "", ""
	}
	cmd := "sh -c " + quoteRemoteArg(remoteStartScript) + " hivetty"
	for _, a := range []string{dir, nodir, t.repo, t.branch, notree, agent, missing, back} {
		cmd += " " + quoteRemoteArg(a)
	}
	return cmd
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./+=:-]+$`)

// remoteCommandLine 拼出交给远端 shell 的命令行。普通的词不加引号，用户给 claude 配的别名才有效。
func remoteCommandLine(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		if words[i] = a; !plainWord.MatchString(a) {
			words[i] = quoteRemoteArg(a)
		}
	}
	return strings.Join(words, " ")
}

// remoteWorktreeDir 是独立分支在远端的目录。
func remoteWorktreeDir(repo, id string) string {
	name := path.Base(path.Clean(repo))
	if name == "." || name == "/" || name == "~" {
		name = "repo"
	}
	return "~/.hivetty/worktrees/" + name + "-" + strings.TrimPrefix(id, "ws-")
}

func sshWrapperScript() string {
	note := "[SSH 连接已断开，按回车重连，Ctrl-C 结束]"
	auto := "[SSH 没有连上，正在自动重连；远端已经开始的任务会接着跑。按回车立即重连，Ctrl-C 结束]"
	login := "[要登录才能重连，按回车继续，Ctrl-C 结束；远端已经开始的任务会接着跑]"
	if englishUI() {
		note = "[SSH disconnected. Press Enter to reconnect, Ctrl-C to quit]"
		auto = "[SSH is not connected; reconnecting automatically. Anything already running on the remote host keeps going. Press Enter to reconnect now, Ctrl-C to quit]"
		login = "[Reconnecting needs you to log in. Press Enter to continue, Ctrl-C to quit. Anything already running on the remote host keeps going]"
	}
	return strings.NewReplacer("{{note}}", note, "{{auto}}", auto, "{{login}}", login).Replace(sshWrapperTemplate)
}

// 参数：模式（空、keep、soft）、远端命令、ssh 和它的参数。keep 和 soft 表示远端任务会保留，断线后自动重连；
// soft 遇到用户自己配的 RemoteCommand 就让位，变回普通终端。
//
// 用户的配置没开保活时补上 ServerAliveInterval，没配 ControlPath 时共享连接（见 sshShareScript），查询失败就都不加。
// 查询放在脚本里，daemon 不用等它；它在 trap 之前，卡住时（比如配置里的 Match exec）Ctrl-C 能直接结束。
// ssh 自己出错（连不上、断线）时退出码是 255，其余是远端 shell 的退出码。
// ?1049l 退出全屏时会恢复保存过的光标，没进过全屏就会跳到左上角，所以先用 ESC 7 存下当前位置。
// 它连字符集和颜色一起恢复，这两样要在它之后复位。远端上报过的状态（OSC 7501）随连接一起作废。
// 在提示上粘贴多行时只认第一个回车，剩下的读掉丢弃，免得在新的远端 shell 里执行。
//
// 自动重连只用免密方式，报错收进已经删掉名字的临时文件，不打扰画面。被拒绝登录就不再试，
// 免得触发封禁；这时等用户按回车，或者等别的标签页登录好、连接可以借用。
const sshWrapperTemplate = sshShareScript + `mode=$1; cmd=$2; ssh=$3; shift 3
share=
alive=30
[ -z "$mode" ] || alive=10
if cfg=$("$ssh" -G "$@" </dev/null 2>/dev/null); then
  if [ "$mode" = soft ] && printf "%s\n" "$cfg" | grep "^remotecommand " | grep -qvx "remotecommand none"; then
    mode= cmd=
  fi
  if printf "%s" "$cfg" | grep -qx "serveraliveinterval 0"; then
    set -- -o ServerAliveInterval=$alive "$@"
  fi
  dir=$HOME/.hivetty/ssh
  if can_share "$cfg" && (umask 077; mkdir -p "$dir" && chmod 700 "$dir") 2>/dev/null; then
    share=1
    set -- -o ControlMaster=auto -o "$cp" -o ControlPersist=10m "$@"
  fi
fi
[ -z "$cmd" ] || set -- -o RemoteCommand=none "$@"
if [ -n "$mode" ] && [ -t 0 ] && log=$(mktemp "${TMPDIR:-/tmp}/hivetty-ssh.XXXXXX"); then
  exec 4>"$log" 5<"$log"
  rm -f "$log"
else
  mode=
fi
drain() {
  stty -icanon -echo min 0 time 1
  cat >/dev/null
}
pressed() {
  tty=$(stty -g) || exit 255
  stty -icanon -echo min 0 time "$1"
  n=$(dd bs=4096 count=1 2>/dev/null | wc -c)
  [ "$n" -eq 0 ] || drain
  stty "$tty"
  [ "$n" -gt 0 ]
}
auto=
wait=30
trap ':' INT
while :; do
  [ -z "$share" ] || drop_dead "$@"
  if [ -n "$auto" ]; then
    "$ssh" -o BatchMode=yes -o ConnectTimeout=10 "$@" ${cmd:+"$cmd"} 2>&4 4>&- 5<&-
    ec=$?
    err=$(cat <&5)
  else
    "$ssh" "$@" ${cmd:+"$cmd"}
    ec=$?
    err=
  fi
  [ "$ec" -eq 255 ] || exit "$ec"
  stty sane 2>/dev/null
  printf '\0337\033[?1049l'
  trap 'exit 130' INT
  printf '\033(B\017\033[0m\033]7501;state=clear\007'
  printf '\033[?9;1000;1002;1003;1004;1005;1006;1015;1016;2004l\033[=0;1u\033[>4;0m\033[?25h'
  if [ -n "$auto" ]; then
    case $err in
    *"onnection to "*" closed"* | *client_loop* | *"Timeout, server"*) auto= wait=30 ;;
    esac
  fi
  if [ -z "$mode" ]; then
    printf '\r\n\033[2m{{note}}\033[0m\r\n'
    IFS= read -r _ || exit 255
    if [ -t 0 ]; then
      tty=$(stty -g)
      drain
      stty "$tty"
    fi
  else
    [ -n "$auto" ] || printf '\r\n\033[2m{{auto}}\033[0m\r\n'
    case $err in
    *"ermission denied"* | *"verification failed"* | *"uthentication fail"*)
      printf '\r\n\033[2m{{login}}\033[0m\r\n'
      auto=
      until pressed 50; do
        if [ -n "$share" ] && "$ssh" -O check "$@" >/dev/null 2>&1 </dev/null; then
          auto=1
          break
        fi
      done
      ;;
    *)
      auto=1
      ! pressed "$wait" || auto=
      wait=$((wait * 2))
      [ "$wait" -le 250 ] || wait=250
      ;;
    esac
  fi
  trap ':' INT
done`
