package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine/vtscreen"
)

// daemonWithReviewer 准备一个状态文件，里面有一个带 Codex 审查方的工作区。恢复它要先运行假 Codex 做检查：
// 一运行就留下 started 文件，建了 release 文件才继续。
func daemonWithReviewer(t *testing.T) (started, release string) {
	t.Helper()
	_ = vtscreen.Register() // 屏幕仿真库缓存在真的家目录里，换 HOME 之前先载入，免得重新下载
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, repo, state := filepath.Join(root, "bin"), filepath.Join(root, "repo"), filepath.Join(root, "state.json")
	started, release = filepath.Join(root, "started"), filepath.Join(root, "release")
	for _, dir := range []string{bin, repo} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	codex := fmt.Sprintf("#!/bin/sh\n: >'%s'\nn=0\nwhile [ ! -e '%s' ] && [ $n -lt 80 ]; do n=$((n+1)); sleep 0.1; done\nexit 1\n", started, release)
	saved := fmt.Sprintf(`{"version":1,"workspaces":[{"id":"w1","name":"demo","kind":"local","dir":%q,"agent":"shell","epoch":1,
"terminals":[{"id":"agent","role":"agent","title":"shell"},{"id":"t2","role":"agent","title":"审查","resume_agent":"codex","review_loop":"review-bootstrap-test"}],
"review":{"id":"review-bootstrap-test","author":"claude","reviewer":"codex","reviewer_tid":"t2","round":1,"max_rounds":3,"phase":"done","result":"passed","dir":%q}}]}`, repo, repo)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(codex), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := daemonStatePath
	daemonStatePath = func(string) string { return state }
	t.Cleanup(func() { daemonStatePath = previous })
	return started, release
}

// 端口已经有 daemon 在用时，后来的那个不能先把同一批会话再恢复一遍才发现。
func TestDaemonOnTakenPortRestoresNothing(t *testing.T) {
	for name, start := range map[string]func(addr, repo string) error{
		"常驻": runDaemonMode,
		"内嵌": func(addr, repo string) error { _, err := startEmbeddedDaemon(addr, repo); return err },
	} {
		t.Run(name, func(t *testing.T) {
			started, release := daemonWithReviewer(t)
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			if err := start(ln.Addr().String(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "address already in use") {
				t.Fatalf("端口被占用应该报错: %v", err)
			}
			if _, err := os.Stat(started); err == nil {
				t.Error("端口被占用时还恢复了会话")
			}
		})
	}
}

// 恢复要好一阵时，先连上来的界面等着就行，不会以为没有 daemon 再起一个。
func TestDaemonAcceptsConnectionsWhileRestoring(t *testing.T) {
	started, release := daemonWithReviewer(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	type result struct {
		stop func()
		err  error
	}
	ready := make(chan result, 1)
	go func() {
		stop, err := startEmbeddedDaemon(addr, t.TempDir())
		ready <- result{stop, err}
	}()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("没有开始恢复审查方")
		}
	}
	health := make(chan error, 1)
	go func() {
		_, err := client.New("http://" + addr).HealthInfo()
		health <- err
	}()
	select {
	case err := <-health:
		t.Errorf("恢复的时候就有了结果: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := <-ready
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.stop()
	select {
	case err := <-health:
		if err != nil {
			t.Errorf("恢复完要回答等着的界面: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("恢复完了还没有回答")
	}
}

// daemon 第一次启动、或者恢复的会话多时，可能要好几秒。系统服务说它还在跑，界面就接着等：
// 不等的话会在界面进程里另起一个 daemon，退出应用时会话跟着全没了。
func TestWaitDaemonUpKeepsWaitingWhileTheServiceRuns(t *testing.T) {
	const patience, limit = 40 * time.Millisecond, 400 * time.Millisecond
	start := time.Now()
	after := func(d time.Duration) func() bool { return func() bool { return time.Since(start) >= d } }
	yes, no := func() bool { return true }, func() bool { return false }
	for _, c := range []struct {
		name        string
		up, running func() bool
		want        bool
		min, max    time.Duration
	}{
		{"很快就起来", after(10 * time.Millisecond), no, true, 0, 40 * time.Millisecond},
		{"起得慢但还在跑", after(200 * time.Millisecond), yes, true, 200 * time.Millisecond, limit},
		{"没有在跑的服务", no, no, false, patience, 200 * time.Millisecond},
		{"一直在跑却不回应", no, yes, false, limit, 3 * time.Second},
	} {
		start = time.Now()
		got := waitDaemonUp(c.up, c.running, patience, limit)
		if took := time.Since(start); got != c.want || took < c.min || took > c.max+100*time.Millisecond {
			t.Errorf("%s：得到 %v，等了 %v", c.name, got, took)
		}
	}
}
