// Package vtscreen 为 engine/pty 提供基于 libghostty-vt 的无头服务端屏幕仿真器，
// 使客户端 GUI 重连时能够直接恢复与服务端完全一致的网格、scrollback 与终端模式。
package vtscreen

import (
	"io"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"

	"github.com/echoVic/hivetty/engine/pty"
)

// noopConn 满足 terminal.Options.Conn 接口，使 Terminal 处于纯被动 Feed/Snapshot 模式。
type noopConn struct {
	once sync.Once
	done chan struct{}
}

func newNoopConn() *noopConn {
	return &noopConn{done: make(chan struct{})}
}

func (c *noopConn) Read(_ []byte) (int, error) {
	<-c.done
	return 0, io.EOF
}

func (c *noopConn) Write(p []byte) (int, error) {
	return len(p), nil
}

func (c *noopConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

type vtScreen struct {
	term      *terminal.Terminal
	closeOnce sync.Once
}

// New 创建一个指定列/行数的无头 libghostty-vt 屏幕仿真器。
func New(cols, rows int) (pty.ScreenEmulator, error) {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	term, err := terminal.New(terminal.Options{
		Conn:             newNoopConn(),
		NoExitMessage:    true,
		NoClipboardWrite: true,
		ClipboardRead:    terminal.ClipboardDeny,
		Scrollback:       4 << 20,
		ImageLimit:       -1,
	})
	if err != nil {
		return nil, err
	}
	term.Resize(cols, rows)
	return &vtScreen{term: term}, nil
}

type vtMirror struct {
	m *terminal.Mirror
}

func (m *vtMirror) Frame() ([]byte, bool) { return m.m.Frame() }
func (m *vtMirror) Close()                { m.m.Close() }

func (s *vtScreen) Write(p []byte)        { s.term.Feed(p) }
func (s *vtScreen) Resize(cols, rows int) { s.term.Resize(cols, rows) }
func (s *vtScreen) Snapshot() []byte      { return s.term.Snapshot() }
func (s *vtScreen) Text() string          { return s.term.Text() }
func (s *vtScreen) ClearScreen() bool     { return s.term.ClearScreen() }

func (s *vtScreen) NewMirror() (pty.ScreenMirror, error) {
	m, err := s.term.NewMirror()
	if err != nil {
		return nil, err
	}
	return &vtMirror{m: m}, nil
}

func (s *vtScreen) Close() error {
	var err error
	s.closeOnce.Do(func() {
		err = s.term.Close()
	})
	return err
}

// Register 加载 libghostty-vt 并向 pty 注册无头屏幕工厂；若运行环境缺少该库，
// 返回加载错误而不阻塞进程启动（调用方自动保留 raw scrollback 回退）。
func Register() error {
	if err := terminal.Load(); err != nil {
		return err
	}
	pty.SetScreenFactory(New)
	return nil
}
