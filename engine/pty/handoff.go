package pty

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// ── 会话交接 ──
//
// daemon 升级时不重启子进程：旧 daemon 把每个会话冻结（Freeze），带着 PTY master 的 fd
// 直接 exec 成新版本的自己，新 daemon 再把这些 fd 接回来（Adopt）。exec 不换进程号，
// 所以子进程还是它的孩子，退出照样能等到；冻结期间子进程的输出留在内核的 PTY 缓冲里，
// 接回来之后接着读，不丢也不重。

// Handoff 是一个冻结了的会话交给下一个 daemon 进程的全部内容。
type Handoff struct {
	FD         int    `json:"fd"`  // PTY master，exec 之后仍然打开
	PID        int    `json:"pid"` // 子进程（会话组长）
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title,omitempty"`
	CleanupDir string `json:"cleanup_dir,omitempty"`
	// Scrollback 是原始输出的环形缓冲，Screen 是屏幕仿真器导出的精确快照（没有仿真器时为空）。
	Scrollback []byte `json:"scrollback,omitempty"`
	Screen     []byte `json:"screen,omitempty"`

	TotalWritten  int64                    `json:"total_written,omitempty"`
	LastOutputAt  time.Time                `json:"last_output_at,omitempty"`
	LastInputAt   time.Time                `json:"last_input_at,omitempty"`
	CmdRunning    bool                     `json:"cmd_running,omitempty"`
	CmdStartedAt  time.Time                `json:"cmd_started_at,omitempty"`
	LastCmdDoneAt time.Time                `json:"last_cmd_done_at,omitempty"`
	LastCmdDur    time.Duration            `json:"last_cmd_dur,omitempty"`
	LastCmdExit   int                      `json:"last_cmd_exit,omitempty"`
	HasCmdDone    bool                     `json:"has_cmd_done,omitempty"`
	ProgStatus    *ProgramStatus           `json:"prog_status,omitempty"`
	ProgSubTasks  map[string]ProgramStatus `json:"prog_sub_tasks,omitempty"`
	AgentRunning  bool                     `json:"agent_running,omitempty"`
	RunMark       int64                    `json:"run_mark,omitempty"`
	Setup         SetupProgress            `json:"setup,omitzero"`
}

var (
	// ErrExited 表示会话的进程已经退出，没有可交接的东西。
	ErrExited = errors.New("pty: 会话已退出")
	// ErrNotTransferable 表示这个会话的 PTY 没能进 runtime poller，读循环停不干净，不能交接。
	ErrNotTransferable = errors.New("pty: 会话不支持交接")
)

// makePollable 把 creack/pty 打开的阻塞式 master 换成非阻塞、进了 runtime poller 的同一个文件。
// 这样读循环平时停在 poller 里而不是 read(2) 里，Freeze 才能在「读到手」和「记进 scrollback」之间
// 不留空档。换不成时原样返回，会话照常工作，只是不能交接。
func makePollable(f *os.File) (*os.File, bool) {
	rc, err := f.SyscallConn()
	if err != nil {
		return f, false
	}
	nfd := -1
	var derr error
	// 和 fork 互斥：dup 出来的 fd 在设上 CLOEXEC 之前不能被别处的 exec 带走。
	syscall.ForkLock.RLock()
	cerr := rc.Control(func(fd uintptr) {
		if nfd, derr = syscall.Dup(int(fd)); derr == nil {
			syscall.CloseOnExec(nfd)
		}
	})
	syscall.ForkLock.RUnlock()
	if cerr != nil || derr != nil {
		return f, false
	}
	nf, ok := pollableFile(nfd, f.Name())
	if !ok {
		return f, false
	}
	_ = f.Close()
	return nf, true
}

// pollableFile 把 fd 包成进了 runtime poller 的 *os.File；不行时关掉 fd。
func pollableFile(fd int, name string) (*os.File, bool) {
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return nil, false
	}
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		_ = syscall.Close(fd)
		return nil, false
	}
	// 只有进了 poller 的文件才支持 deadline，借它确认。
	if err := f.SetReadDeadline(time.Time{}); err != nil {
		_ = f.Close()
		return nil, false
	}
	return f, true
}

// Freeze 停下读循环并导出交接内容。返回之后这个会话不再从 PTY 读，
// 子进程的输出留在内核缓冲里；交接没成时用 Thaw 恢复。
func (s *Session) Freeze() (*Handoff, error) {
	s.mu.Lock()
	switch {
	case s.exited:
		s.mu.Unlock()
		return nil, ErrExited
	case !s.pollable:
		s.mu.Unlock()
		return nil, ErrNotTransferable
	case s.frozen:
		s.mu.Unlock()
		return nil, fmt.Errorf("pty: 会话已经冻结")
	}
	s.frozen = true
	h := &Handoff{
		FD:            -1,
		PID:           s.pid,
		Cols:          s.cols,
		Rows:          s.rows,
		Cwd:           s.cwd,
		Title:         s.title,
		CleanupDir:    s.cleanupDir,
		Scrollback:    s.scroll.Bytes(),
		TotalWritten:  s.totalWritten,
		LastOutputAt:  s.lastOutputAt,
		LastInputAt:   s.lastInputAt,
		CmdRunning:    s.cmdRunning,
		CmdStartedAt:  s.cmdStartedAt,
		LastCmdDoneAt: s.lastCmdDoneAt,
		LastCmdDur:    s.lastCmdDur,
		LastCmdExit:   s.lastCmdExit,
		HasCmdDone:    s.hasCmdDone,
		AgentRunning:  s.agentRunning,
		RunMark:       s.runMark,
		Setup:         s.setup,
	}
	if s.progStatus != nil {
		ps := *s.progStatus
		h.ProgStatus = &ps
	}
	if len(s.progSubTasks) > 0 {
		h.ProgSubTasks = make(map[string]ProgramStatus, len(s.progSubTasks))
		for k, v := range s.progSubTasks {
			h.ProgSubTasks[k] = v
		}
	}
	if s.screen != nil && !s.screenClosed {
		h.Screen = s.screen.Snapshot()
	}
	loopDone := s.loopDone
	s.mu.Unlock()

	// 读循环多半停在 poller 里等数据，用一个已过期的 deadline 把它叫醒，等它退出。
	_ = s.ptmx.SetReadDeadline(time.Now())
	<-loopDone

	rc, err := s.ptmx.SyscallConn()
	if err == nil {
		err = rc.Control(func(fd uintptr) { h.FD = int(fd) })
	}
	if err != nil || h.FD < 0 {
		s.Thaw()
		return nil, fmt.Errorf("pty: 取不到 PTY 的 fd: %v", err)
	}
	return h, nil
}

// Thaw 让冻结了的会话接着读。没冻结时什么都不做。
func (s *Session) Thaw() {
	s.mu.Lock()
	if !s.frozen {
		s.mu.Unlock()
		return
	}
	s.frozen = false
	s.loopDone = make(chan struct{})
	s.mu.Unlock()
	_ = s.ptmx.SetReadDeadline(time.Time{})
	go s.copyLoop()
}

// KeepOnExec 设置 PTY master 在 exec 之后是否保持打开。交接前对每个冻结的会话设 true，
// exec 没成要设回 false。
func (s *Session) KeepOnExec(keep bool) error {
	rc, err := s.ptmx.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	cerr := rc.Control(func(fd uintptr) {
		flags, _, e := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
		if e != 0 {
			ferr = e
			return
		}
		if keep {
			flags &^= syscall.FD_CLOEXEC
		} else {
			flags |= syscall.FD_CLOEXEC
		}
		if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, flags); e != 0 {
			ferr = e
		}
	})
	if cerr != nil {
		return cerr
	}
	return ferr
}

// Adopt 把上一个 daemon 进程交过来的会话接回来：h.FD 是继承下来的 PTY master，
// h.PID 是仍在运行的子进程（exec 不换进程号，它还是本进程的孩子）。
func Adopt(h Handoff) (*Session, error) {
	if h.FD < 0 || h.PID <= 0 || h.Cols <= 0 || h.Rows <= 0 {
		return nil, fmt.Errorf("pty: 交接内容不完整（fd=%d pid=%d %dx%d）", h.FD, h.PID, h.Cols, h.Rows)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(h.FD, &st); err != nil {
		return nil, fmt.Errorf("pty: 交接来的 fd %d 不可用: %w", h.FD, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFCHR {
		return nil, fmt.Errorf("pty: 交接来的 fd %d 不是终端设备", h.FD)
	}
	syscall.CloseOnExec(h.FD)
	ptmx, ok := pollableFile(h.FD, "/dev/ptmx")
	if !ok {
		return nil, fmt.Errorf("pty: 交接来的 fd %d 进不了 poller", h.FD)
	}
	proc, err := os.FindProcess(h.PID)
	if err != nil {
		_ = ptmx.Close()
		return nil, err
	}
	s := &Session{
		ptmx: ptmx,
		proc: proc,
		pid:  h.PID,
		waitExit: func() int {
			st, err := proc.Wait()
			if err != nil || st == nil {
				return -1
			}
			return st.ExitCode()
		},
		pollable:      true,
		loopDone:      make(chan struct{}),
		cols:          h.Cols,
		rows:          h.Rows,
		cwd:           h.Cwd,
		title:         h.Title,
		scroll:        newRingBuf(1 << 20),
		screen:        newScreen(h.Cols, h.Rows),
		subs:          make(map[chan []byte]struct{}),
		streamSubs:    make(map[chan StreamEvent]struct{}),
		mirrorSubs:    make(map[chan struct{}]struct{}),
		ctrlSubs:      make(map[chan CtrlMsg]struct{}),
		done:          make(chan struct{}),
		cleanupDir:    h.CleanupDir,
		totalWritten:  h.TotalWritten,
		lastOutputAt:  h.LastOutputAt,
		lastInputAt:   h.LastInputAt,
		cmdRunning:    h.CmdRunning,
		cmdStartedAt:  h.CmdStartedAt,
		lastCmdDoneAt: h.LastCmdDoneAt,
		lastCmdDur:    h.LastCmdDur,
		lastCmdExit:   h.LastCmdExit,
		hasCmdDone:    h.HasCmdDone,
		progStatus:    h.ProgStatus,
		progSubTasks:  h.ProgSubTasks,
		agentRunning:  h.AgentRunning,
		runMark:       h.RunMark,
		setup:         h.Setup,
	}
	_, _ = s.scroll.Write(h.Scrollback)
	if s.screen != nil {
		// 有精确快照就用快照重建屏幕，否则回放原始输出（可能从半个转义序列开始，先修剪）。
		if len(h.Screen) > 0 {
			s.screen.Write(h.Screen)
		} else if len(h.Scrollback) > 0 {
			s.screen.Write(TrimWrappedRawScrollback(h.Scrollback))
		}
	}
	go s.copyLoop()
	go s.waitLoop()
	return s, nil
}
