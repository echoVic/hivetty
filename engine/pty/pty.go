// Package pty 是 agentor 的 PTY 会话托管：
// 基于 creack/pty 起一个交互式 agent 进程，输出写入环形缓冲并广播给多个订阅者。
// 订阅者（GUI / CLI）attach 时先拿到 scrollback 回放，再接实时流。
package pty

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/creack/pty"
)

// Session 是一个由 daemon 持有的 PTY 会话。
type Session struct {
	mu       sync.Mutex
	ptmx     *os.File
	cmd      *exec.Cmd
	cols     int
	rows     int
	scroll   *ringBuf
	subs     map[chan []byte]struct{}
	ctrlSubs map[chan CtrlMsg]struct{}
	exited   bool
	exitCode int
	done     chan struct{}
}

// CtrlMsg 是广播给所有订阅者的控制消息（resize_echo 等）。
type CtrlMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
	Code int    `json:"code,omitempty"`
}

// Spawn 在 dir 下用 argv 启动一个交互式 PTY 进程。
// env 追加到 os.Environ 之上；cols/rows 为初始终端尺寸。
func Spawn(dir string, env []string, cols, rows int, argv []string) (*Session, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("pty: argv 为空")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "GIT_PAGER=cat")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, fmt.Errorf("pty.Start: %w", err)
	}
	s := &Session{
		ptmx:     ptmx,
		cmd:      cmd,
		cols:     cols,
		rows:     rows,
		scroll:   newRingBuf(1 << 20),
		subs:     make(map[chan []byte]struct{}),
		ctrlSubs: make(map[chan CtrlMsg]struct{}),
		done:     make(chan struct{}),
	}
	go s.copyLoop()
	go s.waitLoop()
	return s, nil
}

// copyLoop 把 PTY master 的输出写入 scrollback 并广播给订阅者。
// 订阅 channel 满了就断开这个订阅者（不丢中间字节）。
func (s *Session) copyLoop() {
	buf := make([]byte, 4096)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			s.scroll.Write(data)
			s.mu.Lock()
			for ch := range s.subs {
				select {
				case ch <- data:
				default:
					close(ch)
					delete(s.subs, ch)
				}
			}
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// waitLoop 等进程退出，记录退出码并关闭所有订阅者。
func (s *Session) waitLoop() {
	err := s.cmd.Wait()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	s.exited = true
	s.exitCode = code
	for ch := range s.subs {
		close(ch)
		delete(s.subs, ch)
	}
	for ch := range s.ctrlSubs {
		close(ch)
		delete(s.ctrlSubs, ch)
	}
	s.mu.Unlock()
	close(s.done)
}

// Write 向 PTY 写入。
func (s *Session) Write(p []byte) (int, error) {
	return s.ptmx.Write(p)
}

// Resize 设置终端尺寸，并广播 resize_echo。
func (s *Session) Resize(cols, rows int) error {
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	subs := make([]chan CtrlMsg, 0, len(s.ctrlSubs))
	for ch := range s.ctrlSubs {
		subs = append(subs, ch)
	}
	s.mu.Unlock()
	err := pty.Setsize(s.ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err == nil {
		msg := CtrlMsg{Type: "resize_echo", Cols: cols, Rows: rows}
		for _, ch := range subs {
			select {
			case ch <- msg:
			default:
			}
		}
	}
	return err
}

// Size 返回当前终端尺寸。
func (s *Session) Size() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cols, s.rows
}

// Scrollback 返回当前累积的全部输出。
func (s *Session) Scrollback() []byte {
	return s.scroll.Bytes()
}

// Subscribe 在同一把锁内原子地返回「当前 scrollback 快照 + 后续实时 channel」。
// 调用方先把 snapshot 写出去，再从 ch 读实时流；ch 关闭表示进程退出。
func (s *Session) Subscribe() (snapshot []byte, ch <-chan []byte) {
	out := make(chan []byte, 256)
	s.mu.Lock()
	snap := s.scroll.Bytes()
	if s.exited {
		close(out)
		s.mu.Unlock()
		return snap, out
	}
	s.subs[out] = struct{}{}
	s.mu.Unlock()
	return snap, out
}

// SubscribeCtrl 订阅控制消息（resize_echo 等）。
func (s *Session) SubscribeCtrl() <-chan CtrlMsg {
	ch := make(chan CtrlMsg, 32)
	s.mu.Lock()
	if s.exited {
		close(ch)
	} else {
		s.ctrlSubs[ch] = struct{}{}
	}
	s.mu.Unlock()
	return ch
}

// Done 返回进程退出的信号。
func (s *Session) Done() <-chan struct{} { return s.done }

// Exited 返回是否已退出及退出码。
func (s *Session) Exited() (bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited, s.exitCode
}

// Close 终止进程。
func (s *Session) Close() error {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	return s.ptmx.Close()
}

// WaitForReady 等待终端就绪：首次有输出后，连续 quiet 没有新输出视为就绪。
func (s *Session) WaitForReady(quiet, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	lastOut := time.Now()
	seenOutput := false
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := len(s.scroll.Bytes())
		s.mu.Unlock()
		if n > 0 {
			seenOutput = true
			lastOut = time.Now()
		}
		if seenOutput && time.Since(lastOut) > quiet {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// ringBuf 是线程安全的固定容量环形字节缓冲。
type ringBuf struct {
	mu   sync.Mutex
	buf  []byte
	max  int
	pos  int
	full bool
}

func newRingBuf(max int) *ringBuf {
	return &ringBuf{buf: make([]byte, max), max: max}
}

func (r *ringBuf) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range p {
		r.buf[r.pos] = b
		r.pos++
		if r.pos == r.max {
			r.pos = 0
			r.full = true
		}
	}
	return len(p), nil
}

func (r *ringBuf) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return append([]byte(nil), r.buf[:r.pos]...)
	}
	out := make([]byte, 0, r.max)
	out = append(out, r.buf[r.pos:]...)
	out = append(out, r.buf[:r.pos]...)
	return out
}
