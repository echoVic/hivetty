package engine

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSSHListeningPorts(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	for _, c := range []struct {
		tool, out string
		want      []SSHPort
	}{
		{"ss", `State  Recv-Q Send-Q Local Address:Port  Peer Address:PortProcess
LISTEN 0 128 0.0.0.0:22 0.0.0.0:*
LISTEN 0 128 0.0.0.0:80 0.0.0.0:*
LISTEN 0 511 [::1]:5173 [::]:* users:(("node",pid=9,fd=20))
LISTEN 0 511 *:3000 *:* users:(("next-server (v1",pid=8,fd=20))
LISTEN 0 511 10.0.0.5:9000 0.0.0.0:* users:(("x",pid=7,fd=3))
LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:*`, []SSHPort{{3000, "next-server (v1"}, {5173, "node"}, {53, ""}, {80, ""}}},
		{"lsof", `COMMAND PID USER FD TYPE DEVICE SIZE/OFF NODE NAME
node 9 me 20u IPv6 0x1 0t0 TCP [::1]:5173 (LISTEN)
python 8 me 3u IPv4 0x1 0t0 TCP *:8000 (LISTEN)`, []SSHPort{{5173, "node"}, {8000, "python"}}},
		{"netstat", `Active Internet connections (only servers)
Proto Recv-Q Send-Q Local Address Foreign Address State
tcp 0 0 0.0.0.0:8080 0.0.0.0:* LISTEN
tcp6 0 0 :::8080 :::* LISTEN`, []SSHPort{{8080, ""}}},
	} {
		// 只留这一种工具，加上脚本要用的几个命令。
		bin := filepath.Join(home, "bin-"+c.tool)
		writeRemote(t, bin, c.tool, "#!/bin/sh\ncat <<'X'\n"+c.out+"\nX\n", 0o755)
		for _, name := range []string{"cat", "awk", "sed"} {
			p, err := exec.LookPath(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(p, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
		script := strings.Replace(sshPortsScript, "PATH=$PATH:/usr/sbin:/sbin", "PATH="+bin, 1)
		out, err := exec.Command("/bin/sh", "-c", script).Output()
		if err != nil {
			t.Fatal(err)
		}
		useFakeSSH(t, "cat >/dev/null; cat <<'X'\n"+string(out)+"X")
		got, err := SSHListeningPorts(context.Background(), "dev")
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v %v, want %+v", c.tool, got, err, c.want)
		}
	}
}

func alive(pid int) bool { return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil }

func TestSSHForward(t *testing.T) {
	dir := t.TempDir()
	// 假 ssh 只负责在 -L 指定的本机端口上监听。
	useFakeSSH(t, `echo "$*" >> `+dir+`/args
[ "$1" = -O ] && exit 0
while [ "$1" != -L ]; do shift; done
port=${2#127.0.0.1:}; port=${port%%:*}
echo $$ > `+dir+`/pid
exec /usr/bin/python3 -c "
import socket,sys
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(('127.0.0.1',$port)); s.listen(5)
while True: s.accept()[0].close()"`)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	remote := busy.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f, err := StartSSHForward(ctx, "me@dev:2222", remote, 0)
	if err != nil {
		t.Fatal(err)
	}
	if f.LocalPort == remote || f.RemotePort != remote {
		t.Errorf("本机端口被占用时应换一个: %+v", f)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(mustRead(t, dir+"/pid")))
	if !alive(pid) {
		t.Fatal("隧道没有在跑")
	}
	f.Close()
	f.Close()
	select {
	case <-f.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后隧道没有结束")
	}
	if alive(pid) {
		t.Error("ssh 还在运行")
	}
	args := mustRead(t, dir+"/args")
	spec := fmt.Sprintf("-L 127.0.0.1:%d:localhost:%d -p 2222 -- me@dev", f.LocalPort, remote)
	if !strings.Contains(args, "BatchMode=yes") || !strings.Contains(args, spec) || !strings.Contains(args, "-O cancel "+spec) {
		t.Errorf("ssh 参数: %s", args)
	}

	again, err := StartSSHForward(ctx, "me@dev:2222", remote, f.LocalPort)
	if err != nil || again.LocalPort != f.LocalPort {
		t.Fatalf("重连应用回原来的本机端口: %+v %v", again, err)
	}
	again.Close()
	<-again.Done
	if _, err := StartSSHForward(ctx, "me@dev:2222", remote, remote); err == nil || !strings.Contains(err.Error(), "被占用") {
		t.Errorf("指定的本机端口被占用时应报错: %v", err)
	}

	useFakeSSH(t, "echo 'Permission denied (publickey).' >&2; exit 255")
	if _, err := StartSSHForward(ctx, "dev", remote, 0); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("连不上时应说明原因: %v", err)
	}
	if _, err := StartSSHForward(ctx, "dev", 70000, 0); err == nil {
		t.Error("无效端口应拒绝")
	}
}

func TestSSHForwardFallsBackToSharedConnection(t *testing.T) {
	home, args := useShareSSH(t, "", `case "$*" in
  *"-W 127.0.0.1:1"*|*"-O cancel"*) exit 0 ;;
  *ControlPath=*) ;;
  *) echo "Permission denied (password)." >&2; exit 255 ;;
esac
while [ "$1" != -L ]; do shift; done
port=${2#127.0.0.1:}; port=${port%%:*}
/usr/bin/python3 -c "
import socket
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(('127.0.0.1',$port)); s.listen(5)
while True: s.accept()[0].close()" </dev/null & p=$!
trap 'kill $p' TERM
cat; kill $p`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := StartSSHForward(ctx, "dev", 3000, 0); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("终端没登录时应报错: %v", err)
	}
	writeRemote(t, home, "master", "Master running (pid=1)\n", 0o600)
	f, err := StartSSHForward(ctx, "dev", 3000, 0)
	if err != nil {
		t.Fatal(err)
	}
	spec := fmt.Sprintf("-L 127.0.0.1:%d:localhost:3000 ", f.LocalPort)
	// 开着远端会话才能留住共享连接，所以不能带 -N。
	if got := lastLine(mustRead(t, args)); !strings.HasSuffix(got, spec+shareOpt+" -- dev exec cat") || strings.Contains(got, "-N") {
		t.Errorf("ssh 参数 = %q", got)
	}
	f.Close()
	select {
	case <-f.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后隧道没有结束")
	}
	if got := lastLine(mustRead(t, args)); got != "-O cancel "+spec+shareOpt+" -- dev" {
		t.Errorf("应从共享连接上取消转发: %q", got)
	}
}
