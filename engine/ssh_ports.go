package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SSHPort 是远端正在监听的一个 TCP 端口。
type SSHPort struct {
	Port    int
	Process string // 只看得到自己的进程；别人的（包括 Docker）为空
}

// 三种工具的第 4 列都是监听地址。
const sshPortsScript = `PATH=$PATH:/usr/sbin:/sbin
{ if command -v ss >/dev/null 2>&1; then ss -ltnp
elif command -v lsof >/dev/null 2>&1; then lsof -nP -iTCP -sTCP:LISTEN | awk 'NR > 1 { print "- - -", $(NF-1), "((\"" $1 "\"" }'
else netstat -ltn; fi; } 2>/dev/null </dev/null | sed 's/^/HIVETTY:port /'
echo HIVETTY:end
`

var ssProcess = regexp.MustCompile(`\(\("([^"]+)"`)

// SSHListeningPorts 列出 host 上能从 localhost 连到的监听端口，自己的进程在前。
func SSHListeningPorts(ctx context.Context, host string) ([]SSHPort, error) {
	out, err := runSSHScript(ctx, host, sshPortsScript)
	if err != nil {
		return nil, err
	}
	if !containsLine(out, "end") {
		return nil, fmt.Errorf("没有取到 %s 的端口", host)
	}
	found := map[int]string{}
	for _, l := range out {
		rest, ok := strings.CutPrefix(l, "port ")
		fields := strings.Fields(rest)
		if !ok || len(fields) < 4 {
			continue
		}
		i := strings.LastIndexByte(fields[3], ':')
		if i < 0 {
			continue
		}
		addr, _, _ := strings.Cut(strings.Trim(fields[3][:i], "[]"), "%")
		port, err := strconv.Atoi(fields[3][i+1:])
		if err != nil || port < 1 || port > 65535 || port == 22 {
			continue
		}
		if ip := net.ParseIP(addr); addr != "*" && addr != "" && (ip == nil || !ip.IsLoopback() && !ip.IsUnspecified()) {
			continue
		}
		if m := ssProcess.FindStringSubmatch(rest); m != nil {
			found[port] = m[1]
		} else if _, ok := found[port]; !ok {
			found[port] = ""
		}
	}
	ports := make([]SSHPort, 0, len(found))
	for p, name := range found {
		ports = append(ports, SSHPort{p, name})
	}
	slices.SortFunc(ports, func(a, b SSHPort) int {
		if (a.Process == "") != (b.Process == "") {
			if a.Process != "" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Port, b.Port)
	})
	return ports, nil
}

// SSHForward 是一条把远端端口接到本机的隧道。
type SSHForward struct {
	Host       string
	RemotePort int
	LocalPort  int
	Done       <-chan struct{} // 隧道结束后关闭

	stdin  io.Closer
	cancel func()
}

// 隧道跟着 Hivetty 的界面走：标准输入一关（包括界面崩溃），就结束 ssh。标准输入里不会有内容，
// 同时接给 ssh，借用终端连接时远端的 cat 靠它一直等着。
const sshForwardWrapper = `exec 3<&0
"$@" <&3 3<&- & p=$!
{ cat <&3; kill "$p"; } >/dev/null 2>&1 &
exec 3<&-
wait "$p"`

// StartSSHForward 建立到 host 上 remotePort 的隧道，连通后才返回。本机优先用同一个端口号，
// 被占用时换一个空闲的；localPort 不为 0 时只用它（重连时已经打开的网页还指着它）。只监听 127.0.0.1。
// 能自己登录就单独连一条，不和终端抢带宽；登录不了再借用终端的连接。
func StartSSHForward(ctx context.Context, host string, remotePort, localPort int) (*SSHForward, error) {
	target, err := parseSSHHost(host)
	if err != nil {
		return nil, err
	}
	if remotePort < 1 || remotePort > 65535 {
		return nil, fmt.Errorf("端口 %d 无效", remotePort)
	}
	want := localPort
	if want == 0 {
		want = remotePort
	}
	local, err := pickLocalPort(want)
	if err != nil {
		return nil, err
	}
	if localPort != 0 && local != localPort {
		return nil, fmt.Errorf("本机端口 %d 被占用", localPort)
	}
	dest := target.args()
	f, err := startSSHForward(ctx, host, dest, nil, remotePort, local)
	if err != nil && ctx.Err() == nil {
		if share := sshShareOptions(ctx, dest); share != nil {
			return startSSHForward(ctx, host, dest, share, remotePort, local)
		}
	}
	return f, err
}

func startSSHForward(ctx context.Context, host string, dest, share []string, remotePort, local int) (*SSHForward, error) {
	spec := fmt.Sprintf("127.0.0.1:%d:localhost:%d", local, remotePort)
	// 用户配置里的 LocalForward 可能已经被交互会话占着，所以不能设 ExitOnForwardFailure。
	args := []string{"-c", sshForwardWrapper, "hivetty-forward", sshBin, "-T", "-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-o", "ExitOnForwardFailure=no", "-o", "RemoteCommand=none", "-o", "ControlMaster=no", "-L", spec}
	target := append(share, dest...)
	if share == nil {
		args = append(append(args, "-N"), target...)
	} else {
		// 只有转发时，共享连接会在终端全关之后退出；开着一个会话才能留住它。
		args = append(append(args, target...), "exec cat")
	}
	cmd := exec.Command("/bin/sh", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	f := &SSHForward{Host: host, RemotePort: remotePort, LocalPort: local, Done: done, stdin: stdin}
	f.cancel = func() {
		// 复用连接时，转发挂在主连接上，结束 ssh 并不会取消它。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, sshBin, append([]string{"-O", "cancel", "-L", spec}, target...)...).Run()
	}
	for {
		select {
		case <-done:
			return nil, sshLoginError(host, stderr.String())
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("连接 %s 超时或已取消", host)
		case <-time.After(50 * time.Millisecond):
		}
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", local), time.Second); err == nil {
			_ = c.Close()
			return f, nil
		}
	}
}

// Close 断开隧道，可以重复调用。
func (f *SSHForward) Close() {
	_ = f.stdin.Close()
	if f.cancel != nil {
		f.cancel()
	}
}

func pickLocalPort(want int) (int, error) {
	// 本机服务可能只监听 0.0.0.0 或 ::1，绑 127.0.0.1 仍会成功，浏览器访问 localhost 却到了那边。
	free := want >= 1024
	for _, addr := range []string{"127.0.0.1", "[::1]"} {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", addr, want), 300*time.Millisecond); err == nil {
			_ = c.Close()
			free = false
		}
	}
	for _, p := range []int{want, 0} {
		if p != 0 && !free {
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		return port, nil
	}
	return 0, errors.New("本机没有空闲端口")
}
