package main

import (
	"io"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
)

// TestDaemonConnFeed 验证 Conn 模式下终端能通过 Feed 渲染文本
// （GUI 右侧内容区的核心机制：daemon 输出 → Feed → 终端渲染）。
func TestDaemonConnFeed(t *testing.T) {
	term, err := terminal.New(terminal.Options{
		Conn: &daemonConn{closed: make(chan struct{})},
		Font: terminal.Font{Size: 13},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()

	term.Feed([]byte("hello from daemon\n"))
	term.Feed([]byte("second line\n"))

	got := term.Text()
	if got == "" {
		t.Fatalf("Feed 后终端应有内容，实际为空")
	}
	if !contains(got, "hello from daemon") {
		t.Fatalf("终端缺少第一行: %q", got)
	}
	if !contains(got, "second line") {
		t.Fatalf("终端缺少第二行: %q", got)
	}
}

// TestDaemonConnBlockingRead 验证 daemonConn 的 Read 会阻塞而不是立即 EOF
// （否则终端会立即显示 [Disconnected]）。
func TestDaemonConnBlockingRead(t *testing.T) {
	conn := &daemonConn{closed: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		_, _ = conn.Read(make([]byte, 8))
		close(done)
	}()
	select {
	case <-done:
		t.Fatalf("Read 不应立即返回（应阻塞等待 Close）")
	default:
	}
	_ = conn.Close()
	select {
	case <-done:
		// Close 后 Read 返回 EOF，符合预期
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("Close 后 Read 应解除阻塞")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

var _ io.ReadWriteCloser = (*daemonConn)(nil)
