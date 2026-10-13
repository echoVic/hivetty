package pty

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSpawnSh(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Close()

	if _, err := s.Write([]byte("echo hello-pty\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("等待 hello-pty 超时，scrollback=%q", s.Scrollback())
		case <-time.After(50 * time.Millisecond):
			if bytes.Contains(s.Scrollback(), []byte("hello-pty")) {
				goto ok
			}
		}
	}
ok:
	s.Write([]byte("exit\n"))
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("sh 退出超时")
	}
	exited, code := s.Exited()
	if !exited || code != 0 {
		t.Errorf("期望 exited=true code=0，实际 %v code=%d", exited, code)
	}
}

// TestSubscribeNoDuplicate：订阅后收到的字节序列应等于进程完整输出，不重复。
func TestSubscribeNoDuplicate(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	time.Sleep(200 * time.Millisecond)

	snap, ch := s.Subscribe()
	s.Write([]byte("echo marker-123\n"))

	var received []byte
	received = append(received, snap...)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("未收到 marker-123")
		case b, ok := <-ch:
			if !ok {
				t.Fatal("channel 意外关闭")
			}
			received = append(received, b...)
			if bytes.Contains(received, []byte("marker-123")) {
				if n := bytes.Count(received, []byte("marker-123")); n != 1 {
					t.Errorf("marker-123 出现 %d 次，期望 1", n)
				}
				return
			}
		}
	}
}

// TestResize 验证 Resize 更新尺寸。
func TestResize(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Resize(200, 50); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	cols, rows := s.Size()
	if cols != 200 || rows != 50 {
		t.Errorf("期望 200x50，实际 %dx%d", cols, rows)
	}
}

// TestResizeBroadcast：resize_echo 应广播给所有 ctrl 订阅者。
func TestResizeBroadcast(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c1 := s.SubscribeCtrl()
	c2 := s.SubscribeCtrl()
	s.Resize(100, 40)
	for i, ch := range []<-chan CtrlMsg{c1, c2} {
		select {
		case msg := <-ch:
			if msg.Type != "resize_echo" || msg.Cols != 100 || msg.Rows != 40 {
				t.Errorf("订阅者 %d 收到 %+v，期望 resize_echo 100x40", i, msg)
			}
		case <-time.After(time.Second):
			t.Fatalf("订阅者 %d 未收到 resize_echo", i)
		}
	}
}

func TestRingBufOverflow(t *testing.T) {
	r := newRingBuf(16)
	r.Write([]byte("0123456789ABCDEF"))
	if got := string(r.Bytes()); got != "0123456789ABCDEF" {
		t.Errorf("满前应原样返回，实际 %q", got)
	}
	r.Write([]byte("XY"))
	got := string(r.Bytes())
	if !strings.Contains(got, "23456789ABCDEFXY") {
		t.Errorf("溢出后应是 23456789ABCDEF+XY，实际 %q", got)
	}
}
