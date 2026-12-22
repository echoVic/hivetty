package engine

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"log"
	"strings"
	"sync"
	"time"
)

// sshKeepHelper 在远端托住终端，断线后任务接着跑。协议和取舍见文件开头的说明。
//
//go:embed ssh_keep.py
var sshKeepHelper []byte

// sshKeepBlob 是压缩后的 sshKeepHelper，随 ssh 命令一起送到远端，不在那边安装东西。
var sshKeepBlob = sync.OnceValue(func() string {
	var buf bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	_, _ = zw.Write(sshKeepHelper)
	_ = zw.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
})

const (
	// -I：不受远端环境变量和当前目录里同名 .py 文件的影响。
	sshKeepPython = `python3 -I -c "import sys,zlib,base64;exec(zlib.decompress(base64.b64decode(sys.argv[1])))"`
	// macOS 没装命令行工具时，python3 是个会弹安装窗口的空壳。
	sshHasPython = `command -v python3 >/dev/null 2>&1 && { [ "$(uname)" != Darwin ] || xcode-select -p >/dev/null 2>&1; }`
	// 213 表示会话没能建起来（见 CANNOT_START），退回普通终端。
	remoteKeepScript = `b=$1 s=$2 lost=$3 plain=$4; shift 4; if ` + sshHasPython + `; then ` + sshKeepPython +
		` "$b" attach "$s" "$lost" "$@"; ec=$?; [ "$ec" -eq 213 ] || exit "$ec"; fi; echo "$plain"; exec "$@"`
)

// newSSHSession 给远端会话起名。同一台主机可能有几台 Mac 在用，所以要随机。
func newSSHSession() string { return strings.ToLower(rand.Text()[:16]) }

// keepCommand 把 startCommand 放进会话里运行；会话已经在就直接接上。
func (t sshTerminal) keepCommand() string {
	lost := "[没有找到之前的远端任务，可能是主机重启过，已重新开始]"
	plain := "[远端没有可用的 python3，断线后这个终端里的任务会停止]"
	if englishUI() {
		lost = "[The earlier remote session is gone, perhaps because the host restarted; started a new one]"
		plain = "[No usable python3 on the remote host; anything running in this terminal stops when the connection drops]"
	}
	return "exec sh -c " + quoteRemoteArg(remoteKeepScript) + " hivetty " + sshKeepBlob() + " " + t.session + " " +
		quoteRemoteArg(lost) + " " + quoteRemoteArg(plain) + " " + t.startCommand()
}

// endSSHSessions 在后台结束远端会话，再删掉没有改动的 worktree。连不上就算了：
// 会话没人连着时最多留 7 天，worktree 留着不丢东西。
func endSSHSessions(host string, sessions []string, repo, worktree string) {
	if len(sessions) == 0 && worktree == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := runSSHScript(ctx, host, endSSHScript(sessions, repo, worktree)); err != nil {
			log.Printf("hivettyd: 结束远端会话失败: %v", err)
		}
	}()
}

func endSSHScript(sessions []string, repo, worktree string) string {
	var sb strings.Builder
	if len(sessions) > 0 {
		sb.WriteString("if " + sshHasPython + "; then\n  for s in " + strings.Join(sessions, " ") + "; do\n    " +
			sshKeepPython + " " + sshKeepBlob() + " kill \"$s\" </dev/null\n  done\nfi\n")
	}
	if worktree != "" {
		sb.WriteString(`go() { d=$1; case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac; }
go ` + quoteRemoteArg(worktree) + `; tree=$d
go ` + quoteRemoteArg(repo) + `
[ ! -d "$tree" ] || git -C "$d" worktree remove "$tree"
`)
	}
	return sb.String()
}
