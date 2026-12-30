// Package pty 是 hivetty 的 PTY 会话托管：
// 基于 creack/pty 起一个交互式 agent 进程，输出写入环形缓冲并广播给多个订阅者。
// 订阅者（GUI / CLI）attach 时先拿到 scrollback 回放，再接实时流。
package pty

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// ScreenMirror 表示服务端虚拟屏幕的增量镜像句柄（对应 mygo terminal.Mirror），
// 为客户端输出逐帧最小化的 VT 同步序列。
type ScreenMirror interface {
	Frame() (frame []byte, due bool)
	Close()
}

// ScreenEmulator 为 daemon 持有的服务端终端屏幕仿真器，用于在 WS 重连时直接导出
// 精确的 VT 状态快照（含 scrollback、软换行、样式、光标、备用屏与模式），避免原始字节回放错乱。
type ScreenEmulator interface {
	Write(p []byte)
	Resize(cols, rows int)
	Snapshot() []byte
	// Text 返回渲染后的屏幕与回滚区文字（不含控制序列）。
	Text() string
	ClearScreen() bool
	NewMirror() (ScreenMirror, error)
	Close() error
}

var (
	screenFactoryMu sync.RWMutex
	screenFactory   func(cols, rows int) (ScreenEmulator, error)
)

// SetScreenFactory 注册服务端终端仿真器构造工厂；传 nil 可关闭屏幕快照（测试/降级）。
func SetScreenFactory(fn func(cols, rows int) (ScreenEmulator, error)) {
	screenFactoryMu.Lock()
	screenFactory = fn
	screenFactoryMu.Unlock()
}

func newScreen(cols, rows int) ScreenEmulator {
	screenFactoryMu.RLock()
	fn := screenFactory
	screenFactoryMu.RUnlock()
	if fn == nil {
		return nil
	}
	scr, err := fn(cols, rows)
	if err != nil {
		return nil
	}
	return scr
}

// StreamEvent 表示服务端有序终端流事件：要么是一段 PTY 字节（Data），
// 要么是一次尺寸变更通知（Cols/Rows > 0），保证重连与实时订阅中字节与尺寸严格同序。
type StreamEvent struct {
	Data []byte
	Cols int
	Rows int
}

// Session 是一个由 daemon 持有的 PTY 会话。
type Session struct {
	mu           sync.Mutex
	ptmx         *os.File
	proc         *os.Process
	pid          int
	waitExit     func() int // 等子进程退出并返回退出码
	pollable     bool       // ptmx 已是非阻塞并进了 runtime poller，读循环可以被 Freeze 干净地停下
	frozen       bool       // Freeze 之后为 true：读循环不再从 ptmx 读
	stopping     bool       // 正在停止：写入期限已经定下，不再改
	loopDone     chan struct{}
	cols         int
	rows         int
	cwd          string
	title        string
	osc          oscParser
	scroll       *ringBuf
	screen       ScreenEmulator
	screenClosed bool
	subs         map[chan []byte]struct{}
	streamSubs   map[chan StreamEvent]struct{}
	mirrorSubs   map[chan struct{}]struct{}
	ctrlSubs     map[chan CtrlMsg]struct{}
	exited       bool
	exitCode     int
	done         chan struct{}
	cleanupDir   string

	// totalWritten / lastOutputAt / lastInputAt 与 OSC 133/7501 状态记录输出与命令/程序活跃度。
	totalWritten  int64
	lastOutputAt  time.Time
	lastInputAt   time.Time
	cmdRunning    bool
	cmdStartedAt  time.Time
	lastCmdDoneAt time.Time
	lastCmdDur    time.Duration
	lastCmdExit   int
	hasCmdDone    bool

	progStatus   *ProgramStatus
	progLast     *ProgramStatus // 上一次被清掉的根状态，用来认出重连后重放的
	agentRunning bool
	setup        SetupProgress
	runMark      int64 // 报告 Agent 启动时已经输出了多少字节，见 WaitForReady
	progSubTasks map[string]ProgramStatus
	progRevision uint64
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
	merged := mergeEnv(os.Environ(), env)
	wantFallbackZsh := hasEnvFlag(env, "HIVETTY_PREPARE_ZSH")
	finalEnv, cleanupDir := prepareZshIntegration(merged, argv, wantFallbackZsh)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = finalEnv

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		if cleanupDir != "" {
			_ = os.RemoveAll(cleanupDir)
		}
		return nil, fmt.Errorf("pty.Start: %w", err)
	}
	ptmx, pollable := makePollable(ptmx)
	s := &Session{
		ptmx: ptmx,
		proc: cmd.Process,
		pid:  cmd.Process.Pid,
		waitExit: func() int {
			if err := cmd.Wait(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					return ee.ExitCode()
				}
				return -1
			}
			return 0
		},
		pollable:   pollable,
		loopDone:   make(chan struct{}),
		cols:       cols,
		rows:       rows,
		cwd:        dir,
		scroll:     newRingBuf(1 << 20),
		screen:     newScreen(cols, rows),
		subs:       make(map[chan []byte]struct{}),
		streamSubs: make(map[chan StreamEvent]struct{}),
		mirrorSubs: make(map[chan struct{}]struct{}),
		ctrlSubs:   make(map[chan CtrlMsg]struct{}),
		done:       make(chan struct{}),
		cleanupDir: cleanupDir,
	}
	go s.copyLoop()
	go s.waitLoop()
	return s, nil
}

func hasEnvFlag(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix) != ""
		}
	}
	return false
}

// isForeignTerminalEnv 识别并隔离父终端复用器（如 cmux / ghostty / herdr / orca / tmux）
// 以及父 Agent 会话（如 Claude Code）继承下来的上下文变量，避免子 PTY 里的 CLI wrapper
// 误接入宿主终端会话、子 claude 误判为子会话而关闭 transcript 保存。
// 只剔除会话身份类标记，CLAUDE_CODE_USE_BEDROCK / CLAUDE_CONFIG_DIR 等用户配置原样保留。
func isForeignTerminalEnv(k, v string) bool {
	if strings.HasPrefix(k, "CMUX_") || strings.HasPrefix(k, "GHOSTTY_") || strings.HasPrefix(k, "HERDR_") ||
		strings.HasPrefix(k, "CODEX_COMPANION_") {
		return true
	}
	switch k {
	case "ORCA_WORKTREE_ID", "ORCA_TAB_ID", "ORCA_PANE_KEY", "ORCA_AGENT_HOOK_PORT",
		"TMUX", "TMUX_PANE", "TERM_PROGRAM_VERSION":
		return true
	case "CLAUDECODE", "CLAUDE_PID", "CLAUDE_PLUGIN_DATA",
		"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_SESSION_ATTENDED",
		"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_CHILD_NOTES_DIR", "CLAUDE_CODE_EXECPATH",
		"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_AUTO_MODE_SERVER":
		return true
	case "TERMINFO":
		low := strings.ToLower(filepath.ToSlash(v))
		return strings.Contains(low, "cmux.app") || strings.Contains(low, "ghostty.app")
	}
	return false
}

func isForeignShimPathDir(dir string) bool {
	norm := strings.TrimRight(strings.ToLower(filepath.ToSlash(strings.TrimSpace(dir))), "/")
	if norm == "" {
		return false
	}
	return strings.Contains(norm, "/cmux-cli-shims") ||
		strings.Contains(norm, "/.cmuxterm/") ||
		strings.HasSuffix(norm, "/.cmuxterm") ||
		strings.HasSuffix(norm, "/cmux.app/contents/resources/bin")
}

func stripForeignShimPaths(pathEnv string) string {
	parts := strings.Split(pathEnv, string(os.PathListSeparator))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || isForeignShimPathDir(p) {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// mergeEnv 以 KEY=VAL 去重覆盖方式合并环境变量，并设置终端常用默认值（移除内部控制键 HIVETTY_PREPARE_ZSH）。
func mergeEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra)+5)
	idx := make(map[string]int, len(base)+len(extra)+5)
	set := func(kv string) {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" || k == "HIVETTY_PREPARE_ZSH" {
			return
		}
		if pos, exists := idx[k]; exists {
			out[pos] = kv
			return
		}
		idx[k] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || isForeignTerminalEnv(k, v) {
			continue
		}
		if k == "PATH" {
			kv = "PATH=" + stripForeignShimPaths(v)
		}
		set(kv)
	}
	set("TERM=xterm-256color")
	set("COLORTERM=truecolor")
	set("TERM_PROGRAM=hivetty")
	set("GIT_PAGER=cat")
	for _, kv := range extra {
		set(kv)
	}
	if _, hasLang := idx["LANG"]; !hasLang {
		if _, hasAll := idx["LC_ALL"]; !hasAll {
			if _, hasCtype := idx["LC_CTYPE"]; !hasCtype {
				set("LANG=en_US.UTF-8")
			}
		}
	}
	if binDir, ok := getEnvKey(out, "HIVETTY_BIN_DIR"); ok && strings.TrimSpace(binDir) != "" {
		curPath, _ := getEnvKey(out, "PATH")
		set("PATH=" + prependPathList(curPath, binDir))
	}
	return out
}

func prependPathList(pathEnv, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return pathEnv
	}
	parts := strings.Split(pathEnv, string(os.PathListSeparator))
	out := make([]string, 0, len(parts)+1)
	out = append(out, dir)
	for _, p := range parts {
		if p == "" || p == dir {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

func setEnvKey(env []string, kv string) []string {
	k, _, _ := strings.Cut(kv, "=")
	prefix := k + "="
	out := append([]string(nil), env...)
	for i, e := range out {
		if strings.HasPrefix(e, prefix) {
			out[i] = kv
			return out
		}
	}
	return append(out, kv)
}

func getEnvKey(env []string, k string) (string, bool) {
	prefix := k + "="
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, prefix); ok {
			return v, true
		}
	}
	return "", false
}

const hivettyZshEnv = `if (( ${+HIVETTY_ORIG_ZDOTDIR} )); then
  export ZDOTDIR=$HIVETTY_ORIG_ZDOTDIR
  unset HIVETTY_ORIG_ZDOTDIR
else
  unset ZDOTDIR
fi
[[ ! -r ${ZDOTDIR-$HOME}/.zshenv ]] || source -- "${ZDOTDIR-$HOME}/.zshenv"
[[ -o interactive ]] || return

typeset -gi __p9k_force_term_shell_integration=1

_hivetty_osc7() {
  emulate -L zsh
  local p=$PWD out="" i c hex
  for (( i = 1; i <= ${#p}; i++ )); do
    c=${p[i]}
    case $c in
      ('%'|' '|'#'|'?')
        printf -v hex '%%%02X' "'$c"
        out+=$hex
        ;;
      *)
        out+=$c
        ;;
    esac
  done
  printf '\e]7;file://%s%s\a' "${HOST:-localhost}" "$out"
}

_hivetty_mark_prompt() {
  local code=$?
  emulate -L zsh
  if ! zle; then
    printf '\e]133;D;%d\a' $code
  fi
  _hivetty_osc7
  [[ -o promptpercent ]] || return
  local start=$'%{\e]133;A\a%}' input=$'%{\e]133;B\a%}'
  local continuation=$'%{\e]133;P;k=s\a%}'
  if [[ $PS1 != *$'\e]133;'* ]]; then
    PS1=$start${PS1//$'\n'/$'\n'$continuation}$input
  fi
  [[ $PS2 == *$'\e]133;'* ]] || PS2=$continuation$PS2$input
}

_hivetty_command_start() {
  printf '\e]133;C\a'
}

_hivetty_install_marks() {
  emulate -L zsh
  if [[ -n ${HIVETTY_BIN_DIR:-} && -d $HIVETTY_BIN_DIR ]]; then
    path=("$HIVETTY_BIN_DIR" ${path:#$HIVETTY_BIN_DIR})
    export PATH
  fi
  autoload -Uz add-zsh-hook
  add-zsh-hook -d precmd _hivetty_install_marks
  add-zsh-hook precmd _hivetty_mark_prompt
  add-zsh-hook preexec _hivetty_command_start
  _hivetty_mark_prompt
}

typeset -ga precmd_functions
precmd_functions+=(_hivetty_install_marks)
`

// prepareZshIntegration 为直接启动的 zsh 或退出后回落 zsh 的 agent 会话准备无侵入的 OSC 133/OSC 7 集成。
func prepareZshIntegration(env []string, argv []string, wantFallbackZsh bool) ([]string, string) {
	directZsh := len(argv) > 0 && filepath.Base(argv[0]) == "zsh"
	if !directZsh && !wantFallbackZsh {
		return env, ""
	}
	dir, err := os.MkdirTemp("", "hivetty-zsh-")
	if err != nil {
		return env, ""
	}
	if err := os.WriteFile(filepath.Join(dir, ".zshenv"), []byte(hivettyZshEnv), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return env, ""
	}
	if directZsh {
		out := env
		if orig, ok := getEnvKey(out, "ZDOTDIR"); ok {
			out = setEnvKey(out, "HIVETTY_ORIG_ZDOTDIR="+orig)
		}
		out = setEnvKey(out, "ZDOTDIR="+dir)
		return out, dir
	}
	return setEnvKey(env, "HIVETTY_FALLBACK_ZDOTDIR="+dir), dir
}

// copyLoop 把 PTY master 的输出写入 scrollback 并广播给订阅者。
// 订阅 channel 满了就断开这个订阅者（不丢中间字节）。
func (s *Session) copyLoop() {
	defer close(s.loopDone)
	buf := make([]byte, 4096)
	reply := func() {
		// 能力探测回包直接写底层 ptmx，避免伪造 lastInputAt 干扰状态检测。
		_, _ = s.ptmx.Write([]byte(OSC7501CapabilityReply))
	}
	rc, err := s.ptmx.SyscallConn()
	if !s.pollable || err != nil {
		// 阻塞式读：读和记账不在同一把锁里，这样的会话不能交接（Freeze 会拒绝）。
		for {
			n, err := s.ptmx.Read(buf)
			if n > 0 {
				s.mu.Lock()
				reply7501 := s.recordLocked(append([]byte(nil), buf[:n]...), time.Now())
				s.mu.Unlock()
				if reply7501 {
					reply()
				}
			}
			if err != nil {
				return
			}
		}
	}
	for {
		var (
			n         int
			rerr      error
			stop      bool
			reply7501 bool
		)
		// 等到可读再进回调；「检查是否冻结 → 读 → 记账」在同一把锁里完成，
		// 所以 Freeze 拿到锁之后，不会再有读到手却没记进 scrollback 的字节。
		werr := rc.Read(func(fd uintptr) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.frozen {
				stop = true
				return true
			}
			for {
				n, rerr = syscall.Read(int(fd), buf)
				if rerr != syscall.EINTR {
					break
				}
			}
			if rerr == syscall.EAGAIN {
				n, rerr = 0, nil
				return false
			}
			if n > 0 {
				reply7501 = s.recordLocked(append([]byte(nil), buf[:n]...), time.Now())
			}
			return true
		})
		if reply7501 {
			reply()
		}
		if stop || werr != nil || rerr != nil || n <= 0 {
			return
		}
	}
}

// recordLocked 把一段 PTY 输出记进 scrollback 和屏幕仿真器、更新活跃度与 OSC 状态并广播给订阅者；
// 调用方持有 s.mu。scrollback 写入、活跃度记录与广播在同一把锁内完成，
// 使 Subscribe 的「快照 + 实时流」原子且不重不漏。返回是否需要回 OSC 7501 能力探测。
func (s *Session) recordLocked(data []byte, now time.Time) (reply7501 bool) {
	n := len(data)
	s.scroll.Write(data)
	if s.screen != nil && !s.screenClosed {
		s.screen.Write(data)
		s.notifyMirrorsLocked()
	}
	s.totalWritten += int64(n)
	s.lastOutputAt = now
	if cwd, title, osc133s, osc7501s := s.osc.feed(data); cwd != "" || title != "" || len(osc133s) > 0 || len(osc7501s) > 0 {
		if cwd != "" {
			s.cwd = cwd
		}
		if title != "" {
			s.title = title
		}
		for _, ev := range osc133s {
			switch {
			case ev == "C" || strings.HasPrefix(ev, "C;"):
				s.cmdRunning = true
				s.cmdStartedAt = now
			case ev == "D" || strings.HasPrefix(ev, "D;"):
				code := 0
				if rest, ok := strings.CutPrefix(ev, "D;"); ok {
					codeStr, _, _ := strings.Cut(rest, ";")
					code, _ = strconv.Atoi(strings.TrimSpace(codeStr))
				}
				s.cmdRunning = false
				s.hasCmdDone = true
				s.lastCmdDoneAt = now
				s.lastCmdExit = code
				if !s.cmdStartedAt.IsZero() {
					s.lastCmdDur = now.Sub(s.cmdStartedAt)
				} else {
					s.lastCmdDur = 0
				}
			}
		}
		for _, raw7501 := range osc7501s {
			if mark, ok := strings.CutPrefix(raw7501, "hivetty="); ok {
				s.applyLaunchMarkLocked(mark, data, now)
				continue
			}
			st, isClear, isQuery, ok := parseOSC7501(raw7501, now)
			if isQuery {
				reply7501 = true
				continue
			}
			if !ok {
				continue
			}
			s.applyOSC7501Locked(st, isClear)
		}
	}
	for ch := range s.subs {
		select {
		case ch <- data:
		default:
			close(ch)
			delete(s.subs, ch)
		}
	}
	ev := StreamEvent{Data: data}
	for ch := range s.streamSubs {
		select {
		case ch <- ev:
		default:
			close(ch)
			delete(s.streamSubs, ch)
		}
	}
	return reply7501
}

// waitLoop 等进程退出，记录退出码并关闭所有订阅者。
func (s *Session) waitLoop() {
	code := s.waitExit()
	s.mu.Lock()
	s.exited = true
	s.exitCode = code
	for ch := range s.subs {
		close(ch)
		delete(s.subs, ch)
	}
	for ch := range s.streamSubs {
		close(ch)
		delete(s.streamSubs, ch)
	}
	for ch := range s.mirrorSubs {
		close(ch)
		delete(s.mirrorSubs, ch)
	}
	for ch := range s.ctrlSubs {
		close(ch)
		delete(s.ctrlSubs, ch)
	}
	s.mu.Unlock()
	if s.cleanupDir != "" {
		_ = os.RemoveAll(s.cleanupDir)
	}
	close(s.done)
}

// Write 向 PTY 写入。
func (s *Session) Write(p []byte) (int, error) {
	n, err := s.ptmx.Write(p)
	if n > 0 {
		s.mu.Lock()
		s.lastInputAt = time.Now()
		s.mu.Unlock()
	}
	return n, err
}

// LimitWrites 让这个终端的写入最多再等 d，超时返回 os.ErrDeadlineExceeded（可能已经写进去一部分）；
// 调用返回的函数解除限制。限制期间对所有写这个终端的人都有效，但只有没人读输入时才碰得到。
// ptmx 没进 runtime poller 时不支持期限，这个方法不起作用。停止会话之后它也不再改期限。
func (s *Session) LimitWrites(d time.Duration) (lift func()) {
	s.setWriteDeadline(time.Now().Add(d))
	return func() { s.setWriteDeadline(time.Time{}) }
}

func (s *Session) setWriteDeadline(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping {
		_ = s.ptmx.SetWriteDeadline(t)
	}
}

// Resize 设置终端尺寸，同步更新服务端屏幕仿真器、有序流订阅者与 ctrl 订阅者。
func (s *Session) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	if s.screen != nil && !s.screenClosed {
		s.screen.Resize(cols, rows)
		s.notifyMirrorsLocked()
	}
	if !s.exited {
		ev := StreamEvent{Cols: cols, Rows: rows}
		for ch := range s.streamSubs {
			select {
			case ch <- ev:
			default:
				close(ch)
				delete(s.streamSubs, ch)
			}
		}
	}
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

// ClearScreen 同步清理服务端屏幕仿真器与环形 scrollback。
func (s *Session) ClearScreen() {
	s.mu.Lock()
	if s.screen != nil && !s.screenClosed {
		if s.screen.ClearScreen() {
			s.notifyMirrorsLocked()
		}
	}
	if s.scroll != nil {
		s.scroll.Reset()
	}
	s.mu.Unlock()
}

func (s *Session) notifyMirrorsLocked() {
	for ch := range s.mirrorSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SubscribeMirror 订阅基于 ScreenMirror 的增量帧流：返回镜像句柄、当前行列尺寸、
// 变更通知 channel、清理函数，以及是否成功（未加载 vtscreen 时返回 ok=false）。
func (s *Session) SubscribeMirror() (m ScreenMirror, cols, rows int, notify <-chan struct{}, unsub func(), ok bool) {
	s.mu.Lock()
	if s.screen == nil || s.screenClosed {
		s.mu.Unlock()
		return nil, 0, 0, nil, nil, false
	}
	m, err := s.screen.NewMirror()
	if err != nil || m == nil {
		s.mu.Unlock()
		return nil, 0, 0, nil, nil, false
	}
	cols, rows = s.cols, s.rows
	ch := make(chan struct{}, 1)
	if s.exited {
		close(ch)
		s.mu.Unlock()
		return m, cols, rows, ch, func() { m.Close() }, true
	}
	s.mirrorSubs[ch] = struct{}{}
	s.mu.Unlock()
	unsub = func() {
		s.mu.Lock()
		delete(s.mirrorSubs, ch)
		s.mu.Unlock()
		m.Close()
	}
	return m, cols, rows, ch, unsub, true
}

// MirrorFrame 在同一把会话锁内读取下一帧镜像 VT 序列及匹配的当前行列尺寸。
func (s *Session) MirrorFrame(m ScreenMirror) (frame []byte, cols, rows int, due bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cols, rows = s.cols, s.rows
	if m == nil || s.screen == nil || s.screenClosed {
		return nil, cols, rows, false
	}
	frame, due = m.Frame()
	return frame, cols, rows, due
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

// SubscribeStream 在同一把锁内原子地返回：
//   - snapshot（format=="snapshot" 时为完整 VT 状态快照，format=="raw" 时为环形 scrollback）
//   - cols/rows（拍摄该快照时刻服务端 PTY 的精确尺寸）
//   - format（"snapshot" | "raw"）
//   - ch（后续与快照严格连续且按序交织 Data/Resize 的实时事件流）
//   - unsub（取消订阅清理函数，不关闭 channel 避免与退出/满队关闭竞争）
func (s *Session) SubscribeStream() (snapshot []byte, cols, rows int, format string, ch <-chan StreamEvent, unsub func()) {
	out := make(chan StreamEvent, 256)
	s.mu.Lock()
	cols, rows = s.cols, s.rows
	if s.screen != nil && !s.screenClosed {
		format = "snapshot"
		if s.totalWritten > 0 {
			snap := s.screen.Snapshot()
			if s.title != "" {
				oscTitle := "\x1b]2;" + sanitizeOSCTitle(s.title) + "\x07"
				buf := make([]byte, 0, len(snap)+len(oscTitle))
				buf = append(buf, snap...)
				buf = append(buf, oscTitle...)
				snapshot = buf
			} else if len(snap) > 0 {
				snapshot = append([]byte(nil), snap...)
			}
		}
	} else {
		format = "raw"
		if s.scroll != nil {
			raw, wrapped := s.scroll.BytesWithWrapped()
			if wrapped {
				snapshot = TrimWrappedRawScrollback(raw)
			} else {
				snapshot = raw
			}
		}
	}
	if s.exited {
		close(out)
		s.mu.Unlock()
		return snapshot, cols, rows, format, out, func() {}
	}
	s.streamSubs[out] = struct{}{}
	s.mu.Unlock()
	unsub = func() {
		s.mu.Lock()
		delete(s.streamSubs, out)
		s.mu.Unlock()
	}
	return snapshot, cols, rows, format, out, unsub
}

func sanitizeOSCTitle(title string) string {
	var b strings.Builder
	b.Grow(len(title))
	for i := 0; i < len(title); i++ {
		c := title[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// TrimWrappedRawScrollback 对已发生环形覆盖的 raw scrollback 裁剪开头残缺字节：
// 优先跳过到首个 '\n'（4KB 内），若无换行则跳过残留 UTF-8 续字节或残缺 CSI/OSC 序列，
// 并补齐 "\x1b[0m" 复位属性，避免重连回放时被半截 ESC/UTF-8 污染。
func TrimWrappedRawScrollback(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	const reset = "\x1b[0m"
	scanLimit := min(len(raw), 4096)
	start := -1
	if idx := bytes.IndexByte(raw[:scanLimit], '\n'); idx >= 0 {
		start = idx + 1
	} else {
		i := 0
		for i < len(raw) && raw[i] >= 0x80 && raw[i] <= 0xBF {
			i++
		}
		for i < scanLimit {
			b := raw[i]
			if b == 0x1b {
				start = i
				break
			}
			// 若开头像未闭合的 CSI 参数段（例如 "38;2;...m"）则继续跳过直到参数终结字节。
			if i == 0 || (b >= '0' && b <= '9') || b == ';' || b == '?' {
				i++
				continue
			}
			if b >= 0x40 && b <= 0x7e && i > 0 {
				start = i + 1
				break
			}
			start = i
			break
		}
		if start < 0 {
			start = i
		}
	}
	if start >= len(raw) {
		return []byte(reset)
	}
	out := make([]byte, len(reset)+len(raw)-start)
	copy(out, reset)
	copy(out[len(reset):], raw[start:])
	return out
}

func (s *Session) closeScreen() {
	s.mu.Lock()
	scr := s.screen
	s.screen = nil
	s.screenClosed = true
	s.mu.Unlock()
	if scr != nil {
		_ = scr.Close()
	}
}

// Close 终止进程。
func (s *Session) Close() error {
	if s.proc != nil {
		_ = s.proc.Kill()
	}
	err := s.ptmx.Close()
	s.closeScreen()
	return err
}

// WaitForReady 等待终端就绪：首次有输出后，连续 quiet 没有新输出视为就绪。
// 启动脚本报告过 Agent 启动的，从那以后才算。
// 进程已退出时立即返回 false。
func (s *Session) WaitForReady(quiet, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		exited := s.exited
		seen := s.totalWritten > s.runMark // 启动脚本自己的输出不算
		last := s.lastOutputAt
		s.mu.Unlock()
		if exited {
			return false
		}
		if seen && time.Since(last) >= quiet {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// LastOutputAt 返回最近一次有输出的时刻（尚无输出返回零值）。
func (s *Session) LastOutputAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastOutputAt
}

// LastInputAt 返回最近一次向 PTY 写入输入的时刻（尚无输入返回零值）。
func (s *Session) LastInputAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastInputAt
}

// CommandState 返回基于 OSC 133 语义标记记录的命令运行/完成状态。
func (s *Session) CommandState() (running bool, hasDone bool, exitCode int, doneAt time.Time, dur time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmdRunning, s.hasCmdDone, s.lastCmdExit, s.lastCmdDoneAt, s.lastCmdDur
}

func (s *Session) dropProgStatusLocked() {
	if s.progStatus != nil {
		s.progLast, s.progStatus = s.progStatus, nil
	}
}

func (s *Session) applyOSC7501Locked(st ProgramStatus, isClear bool) {
	s.progRevision++
	if isClear {
		if st.ID == "" {
			s.dropProgStatusLocked()
			s.progSubTasks = nil
			return
		}
		if s.progSubTasks != nil {
			delete(s.progSubTasks, st.ID)
			prefix := st.ID + "/"
			for k := range s.progSubTasks {
				if strings.HasPrefix(k, prefix) {
					delete(s.progSubTasks, k)
				}
			}
		}
		return
	}
	if st.ID == "" {
		cp := st.clone()
		// 刚启动的终端没见过断线前的状态，重放的一律当作见过：那是重启之前的事。
		cp.Replayed = cp.replay && (s.progLast == nil || s.progLast.sameReport(cp))
		s.progStatus = &cp
		return
	}
	if s.progSubTasks == nil {
		s.progSubTasks = make(map[string]ProgramStatus)
	}
	if _, exists := s.progSubTasks[st.ID]; !exists && len(s.progSubTasks) >= maxOSC7501SubTasks {
		oldestKey := ""
		var oldestAt time.Time
		for k, v := range s.progSubTasks {
			if oldestKey == "" || v.UpdatedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.UpdatedAt
			}
		}
		if oldestKey != "" {
			delete(s.progSubTasks, oldestKey)
		}
	}
	s.progSubTasks[st.ID] = st.clone()
}

// ProgramStatus 返回进程经 OSC 7501 上报的根状态与按 ID 排序的子任务状态切片（深拷贝）。
func (s *Session) ProgramStatus() (*ProgramStatus, []ProgramStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var root *ProgramStatus
	if s.progStatus != nil {
		cp := s.progStatus.clone()
		root = &cp
	}
	var subs []ProgramStatus
	if len(s.progSubTasks) > 0 {
		subs = make([]ProgramStatus, 0, len(s.progSubTasks))
		for _, v := range s.progSubTasks {
			subs = append(subs, v.clone())
		}
		sort.Slice(subs, func(i, j int) bool {
			return subs[i].ID < subs[j].ID
		})
	}
	return root, subs
}

// ProgramStatusRevision 返回 OSC 7501 状态变更单调版本号。
func (s *Session) ProgramStatusRevision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.progRevision
}

// ClearProgramStatus 清理 OSC 7501 缓存状态；若传入 states，则仅当根状态匹配其一时才清理根状态。
func (s *Session) ClearProgramStatus(states ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(states) == 0 {
		if s.progStatus != nil || len(s.progSubTasks) > 0 {
			s.dropProgStatusLocked()
			s.progSubTasks = nil
			s.progRevision++
		}
		return
	}
	if s.progStatus == nil {
		return
	}
	for _, st := range states {
		if s.progStatus.State == st {
			s.dropProgStatusLocked()
			s.progRevision++
			return
		}
	}
}

// AgentRunning 表示启动脚本报告 Agent 正在运行（OSC 7501 的 hivetty=run）。
func (s *Session) AgentRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentRunning
}

// 启动脚本在 Agent 之前要做的事走到了哪一步。
const (
	SetupAsking  = "asking"  // 等用户确认要不要运行
	SetupRunning = "running" // 正在运行第 Step 条
	SetupFailed  = "failed"  // 第 Step 条没有成功，Agent 没有启动
)

// SetupProgress 是启动脚本经 OSC 7501 的 hivetty=setup… 报告的进度，零值表示没有 setup 或已经结束。
type SetupProgress struct {
	Phase string    `json:"phase,omitempty"`
	Step  int       `json:"step,omitempty"`
	Total int       `json:"total,omitempty"`
	Code  int       `json:"code,omitempty"`
	At    time.Time `json:"at,omitzero"`
	// Approved 表示用户在终端里同意了运行这些命令。
	Approved bool `json:"approved,omitempty"`
}

// Setup 返回启动脚本报告的 setup 进度。
func (s *Session) Setup() SetupProgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setup
}

// applyLaunchMarkLocked 处理启动脚本自己的标记：
//
//	run / end                  Agent 启动了 / 退出了
//	setup-ask                  正在问用户要不要运行 setup
//	setup-yes                  用户同意了
//	setup;步;总数              开始运行第几条
//	setup-failed;步;总数;退出码  这一条没有成功
func (s *Session) applyLaunchMarkLocked(mark string, data []byte, now time.Time) {
	name, rest, _ := strings.Cut(mark, ";")
	var n [3]int
	for i, f := range strings.SplitN(rest, ";", 3) {
		n[i], _ = strconv.Atoi(f)
	}
	approved := s.setup.Approved
	s.agentRunning = name == "run"
	switch name {
	case "setup-ask":
		s.setup = SetupProgress{Phase: SetupAsking, At: now}
	case "setup-yes":
		s.setup = SetupProgress{Phase: SetupRunning, At: now, Approved: true}
	case "setup":
		s.setup = SetupProgress{Phase: SetupRunning, Step: n[0], Total: n[1], At: now, Approved: approved}
	case "setup-failed":
		s.setup = SetupProgress{Phase: SetupFailed, Step: n[0], Total: n[1], Code: n[2], At: now, Approved: approved}
	case "run":
		s.setup = SetupProgress{Approved: approved}
		s.runMark = s.totalWritten
		if i := bytes.LastIndex(data, []byte(runMarkBody)); i >= 0 { // 同一段里标记后面可能已经是 Agent 的输出
			s.runMark -= int64(len(data) - i - len(runMarkBody) - 1)
		}
	}
}

const runMarkBody = "7501;hivetty=run"

// Cwd 返回进程经 OSC 7 上报的最新工作目录（初始为 Spawn 传入的 dir）。
func (s *Session) Cwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cwd
}

// Title 返回进程经 OSC 0/2 上报的最新标题。
func (s *Session) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// Pid 返回底层主进程 PID（已无效时返回 0）。
func (s *Session) Pid() int {
	return s.pid
}

// oscParser 增量识别跨 Read 边界的 OSC 0/2（标题）、OSC 7（CWD）、OSC 133 与 OSC 7501（Program Status）序列。
type oscParser struct {
	state   byte
	code    [4]byte
	codeLen byte
	kind    string
	body    []byte
}

func (p *oscParser) reset() {
	p.state, p.codeLen, p.kind = 0, 0, ""
	p.body = p.body[:0]
}

func (p *oscParser) feed(data []byte) (cwd, title string, osc133, osc7501 []string) {
	commit := func() {
		raw := string(p.body)
		switch p.kind {
		case "7":
			if dir := parseOSC7FileURL(raw); dir != "" {
				cwd = dir
			}
		case "0", "2":
			title = raw
		case "133":
			if raw != "" {
				osc133 = append(osc133, raw)
			}
		case "7501":
			if raw != "" {
				osc7501 = append(osc7501, raw)
			}
		}
		p.reset()
	}
	for _, b := range data {
		if b == 0x18 || b == 0x1a {
			p.reset()
			continue
		}
		switch p.state {
		case 0:
			if b == 0x1b {
				p.state = 1
			}
		case 1:
			if b == ']' {
				p.state, p.codeLen, p.kind = 2, 0, ""
			} else if b == 0x1b {
				p.state = 1
			} else {
				p.state = 0
			}
		case 2:
			switch {
			case b >= '0' && b <= '9':
				if int(p.codeLen) < len(p.code) {
					p.code[p.codeLen] = b
					p.codeLen++
				} else {
					p.reset()
				}
			case b == ';' && p.codeLen > 0:
				code := string(p.code[:p.codeLen])
				switch code {
				case "0", "2", "7", "133", "7501":
					p.kind = code
					p.state = 3
					p.body = p.body[:0]
				default:
					p.reset()
				}
			case b == 0x1b:
				p.reset()
				p.state = 1
			default:
				p.reset()
			}
		case 3:
			switch b {
			case 0x07:
				commit()
			case 0x1b:
				p.state = 4
			default:
				if len(p.body) < 4096 {
					p.body = append(p.body, b)
				} else {
					p.reset()
				}
			}
		case 4:
			switch b {
			case '\\':
				commit()
			case ']':
				p.reset()
				p.state = 2
			case 0x1b:
				p.reset()
				p.state = 1
			default:
				p.reset()
			}
		}
	}
	return cwd, title, osc133, osc7501
}

func parseOSC7FileURL(raw string) string {
	rest, ok := strings.CutPrefix(raw, "file://")
	if !ok {
		return ""
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return ""
	}
	unescaped, err := url.PathUnescape(rest[slash:])
	if err != nil || !filepath.IsAbs(unescaped) {
		return ""
	}
	return filepath.Clean(unescaped)
}

// Tail 返回 scrollback 末尾最多 maxBytes 字节（状态检测用，避免拷贝整个缓冲）。
func (s *Session) Tail(maxBytes int) []byte {
	return s.scroll.Tail(maxBytes)
}

// ScreenText 返回无头屏幕仿真器渲染后的屏幕与回滚区文字；未加载仿真器时 ok=false。
func (s *Session) ScreenText() (text string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.screen == nil || s.screenClosed {
		return "", false
	}
	return s.screen.Text(), true
}

// Interrupt 向 PTY 写入 Ctrl-C。
func (s *Session) Interrupt() error {
	_, err := s.Write([]byte{0x03})
	return err
}

// StopGraceful 依次尝试：Ctrl-C×2 → SIGHUP → SIGTERM → SIGKILL（均发给整个进程组），
// 每一级给进程一小段退出时间；最后关闭 PTY master 并释放屏幕仿真器。timeout 为第一级（Ctrl-C）的等待上限。
func (s *Session) StopGraceful(timeout time.Duration) error {
	return s.stop(timeout, true)
}

// Hangup 和 StopGraceful 一样，但不发 Ctrl-C：另一头的程序还要接着跑。
func (s *Session) Hangup() error {
	return s.stop(0, false)
}

// stopWriteLimit 是停止会话时写入最多再等多久。要长过两次 Ctrl-C 的间隔（150 毫秒），正常的会话两次都能收到。
const stopWriteLimit = 500 * time.Millisecond

func (s *Session) stop(timeout time.Duration, interrupt bool) error {
	// 程序不读输入时写会一直卡着，Ctrl-C 也排在它后面。先给写入定下期限，之后不再解除。
	s.mu.Lock()
	s.stopping = true
	_ = s.ptmx.SetWriteDeadline(time.Now().Add(stopWriteLimit))
	s.mu.Unlock()
	if exited, _ := s.Exited(); exited {
		err := s.ptmx.Close()
		s.closeScreen()
		return err
	}
	waitDone := func(d time.Duration) bool {
		select {
		case <-s.done:
			return true
		case <-time.After(d):
			return false
		}
	}
	if interrupt {
		_ = s.Interrupt()
	}
	if interrupt && !waitDone(150*time.Millisecond) {
		_ = s.Interrupt()
		if timeout > 600*time.Millisecond {
			timeout = 600 * time.Millisecond
		}
		waitDone(timeout)
	}
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM, syscall.SIGKILL} {
		if exited, _ := s.Exited(); exited {
			break
		}
		s.signalGroup(sig)
		if waitDone(500 * time.Millisecond) {
			break
		}
	}
	err := s.ptmx.Close()
	s.closeScreen()
	return err
}

func (s *Session) signalGroup(sig syscall.Signal) {
	if s.proc == nil {
		return
	}
	if err := syscall.Kill(-s.pid, sig); err != nil {
		_ = s.proc.Signal(sig)
	}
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

// Tail 返回最后最多 n 字节。
func (r *ringBuf) Tail(n int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	size := r.pos
	if r.full {
		size = r.max
	}
	if n > size {
		n = size
	}
	if n <= 0 {
		return nil
	}
	out := make([]byte, n)
	start := r.pos - n
	if start >= 0 {
		copy(out, r.buf[start:r.pos])
	} else {
		copy(out, r.buf[r.max+start:])
		copy(out[-start:], r.buf[:r.pos])
	}
	return out
}

func (r *ringBuf) Bytes() []byte {
	out, _ := r.BytesWithWrapped()
	return out
}

func (r *ringBuf) BytesWithWrapped() ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return append([]byte(nil), r.buf[:r.pos]...), false
	}
	out := make([]byte, 0, r.max)
	out = append(out, r.buf[r.pos:]...)
	out = append(out, r.buf[:r.pos]...)
	return out, true
}

func (r *ringBuf) Reset() {
	r.mu.Lock()
	r.pos = 0
	r.full = false
	r.mu.Unlock()
}
