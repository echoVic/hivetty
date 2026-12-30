package pty

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

// spawnRaw 启动一个切到 raw 模式后执行 then 的会话；then 不读输入时，写多了就会卡住。
func spawnRaw(t *testing.T, then string) *Session {
	t.Helper()
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"/bin/sh", "-c", "stty raw -echo; echo ready; " + then})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.signalGroup(9) // 停不下来时也不留进程
		_ = s.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	for !bytes.Contains(s.Scrollback(), []byte("ready")) {
		if time.Now().After(deadline) {
			t.Fatalf("没起好: %q", s.Scrollback())
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s
}

// bigWrite 在后台写 64 KB，返回写完后的错误。
func bigWrite(s *Session) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.Write(bytes.Repeat([]byte("x"), 64<<10))
		done <- err
	}()
	return done
}

func stillBlocked(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("应该卡住: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

func within(t *testing.T, done <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal(what + " 卡住了")
		return nil
	}
}

func stopping(s *Session) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.StopGraceful(time.Second) }()
	return done
}

// 程序不读输入时写会卡住；停掉会话不能跟着卡。
func TestStopDoesNotWaitForStuckWrite(t *testing.T) {
	s := spawnRaw(t, "exec sleep 60")
	write := bigWrite(s)
	stillBlocked(t, write)
	stop := stopping(s)
	within(t, stop, "StopGraceful")
	if err := within(t, write, "Write"); err == nil {
		t.Error("卡住的写入应返回错误")
	}
	if exited, _ := s.Exited(); !exited {
		t.Error("进程应已结束")
	}
}

// 停止过程中别人再设或解除期限，都不能让停止卡住。
func TestStopKeepsItsWriteDeadline(t *testing.T) {
	s := spawnRaw(t, "exec sleep 60")
	write := bigWrite(s)
	stillBlocked(t, write)
	stop := stopping(s)
	time.Sleep(50 * time.Millisecond)
	s.LimitWrites(time.Minute)()
	s.LimitWrites(time.Minute)
	within(t, write, "Write")
	within(t, stop, "StopGraceful")
}

func TestLimitWrites(t *testing.T) {
	s := spawnRaw(t, "sleep 1; exec cat >/dev/null")
	lift := s.LimitWrites(200 * time.Millisecond)
	if err := within(t, bigWrite(s), "Write"); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("应超时: %v", err)
	}
	lift()
	if err := within(t, bigWrite(s), "解除限制后的 Write"); err != nil {
		t.Errorf("解除后应能写完: %v", err)
	}
}
