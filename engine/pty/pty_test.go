package pty

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	// 使用 printf 避免 PTY 回显包含目标字面量，同时覆盖订阅前快照与订阅后实时流
	if _, err := s.Write([]byte("printf 'pre-%s\\n' 111\n")); err != nil {
		t.Fatal(err)
	}
	waitPre := time.After(3 * time.Second)
	for !bytes.Contains(s.Scrollback(), []byte("pre-111")) {
		select {
		case <-waitPre:
			t.Fatalf("等待 pre-111 超时，scrollback=%q", s.Scrollback())
		case <-time.After(20 * time.Millisecond):
		}
	}

	snap, ch := s.Subscribe()
	if _, err := s.Write([]byte("printf 'marker-%s\\n' 123\nexit\n")); err != nil {
		t.Fatal(err)
	}

	var received []byte
	received = append(received, snap...)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("等待订阅结束超时，received=%q", received)
		case b, ok := <-ch:
			if !ok {
				if n := bytes.Count(received, []byte("pre-111")); n != 1 {
					t.Errorf("pre-111 出现 %d 次，期望 1（received=%q）", n, received)
				}
				if n := bytes.Count(received, []byte("marker-123")); n != 1 {
					t.Errorf("marker-123 出现 %d 次，期望 1（received=%q）", n, received)
				}
				return
			}
			received = append(received, b...)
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

// TestWaitForReady：命令输出后静默，应在远小于 timeout 时返回 true；无输出则超时 false。
func TestWaitForReady(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "echo hi; sleep 5"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now()
	if !s.WaitForReady(300*time.Millisecond, 5*time.Second) {
		t.Fatal("有输出后静默应判定就绪")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("就绪判定过慢: %v", d)
	}

	silent, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "sleep 5"})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	if silent.WaitForReady(100*time.Millisecond, 500*time.Millisecond) {
		t.Fatal("从未输出不应判定就绪")
	}
}

func TestLastOutputAndTail(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "printf 0123456789ABCDEF; sleep 5"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.WaitForReady(200*time.Millisecond, 5*time.Second) {
		t.Fatal("应就绪")
	}
	if s.LastOutputAt().IsZero() {
		t.Fatal("LastOutputAt 应非零")
	}
	if got := string(s.Tail(6)); got != "ABCDEF" {
		t.Fatalf("Tail(6)=%q", got)
	}
	if got := string(s.Tail(1 << 20)); !strings.Contains(got, "0123456789ABCDEF") {
		t.Fatalf("Tail(大值)=%q", got)
	}
	r := newRingBuf(8)
	r.Write([]byte("0123456789"))
	if got := string(r.Tail(5)); got != "56789" {
		t.Fatalf("环形回绕 Tail=%q", got)
	}
	if r.Tail(0) != nil {
		t.Fatal("Tail(0) 应为 nil")
	}
}

func TestStopGraceful(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.StopGraceful(time.Second); err != nil {
		t.Logf("StopGraceful: %v", err)
	}
	if exited, _ := s.Exited(); !exited {
		select {
		case <-s.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("StopGraceful 后进程应已退出")
		}
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("优雅停止过慢: %v", d)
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

func TestMergeEnvAndZshIntegration(t *testing.T) {
	merged := mergeEnv(
		[]string{"PATH=/usr/local/bin:/usr/bin:/opt/shims", "TERM=vt100", "FOO=bar"},
		[]string{"TERM=screen-256color", "HIVETTY_PREPARE_ZSH=1", "HIVETTY_BIN_DIR=/opt/shims", "BAZ=qux"},
	)
	if got, ok := getEnvKey(merged, "PATH"); !ok || got != "/opt/shims:/usr/local/bin:/usr/bin" {
		t.Fatalf("HIVETTY_BIN_DIR 应去重置于 PATH 最前面，实际 ok=%v val=%q", ok, got)
	}
	if got, ok := getEnvKey(merged, "TERM"); !ok || got != "screen-256color" {
		t.Fatalf("TERM 应被 extra 覆盖，实际 ok=%v val=%q", ok, got)
	}
	if got, ok := getEnvKey(merged, "TERM_PROGRAM"); !ok || got != "hivetty" {
		t.Fatalf("TERM_PROGRAM 应为 hivetty，实际 ok=%v val=%q", ok, got)
	}
	if got, ok := getEnvKey(merged, "COLORTERM"); !ok || got != "truecolor" {
		t.Fatalf("COLORTERM 应为 truecolor，实际 ok=%v val=%q", ok, got)
	}
	if _, ok := getEnvKey(merged, "HIVETTY_PREPARE_ZSH"); ok {
		t.Fatal("HIVETTY_PREPARE_ZSH 不应透传到子进程环境")
	}
	if got, ok := getEnvKey(merged, "LANG"); !ok || got == "" {
		t.Fatalf("未设置 locale 时应补 LANG，实际 ok=%v val=%q", ok, got)
	}

	// 验证 HIVETTY_PREPARE_ZSH=1 生成 fallback 目录而不改 ZDOTDIR，退出后自动清理。
	s, err := Spawn(t.TempDir(), []string{"HIVETTY_PREPARE_ZSH=1"}, 80, 24,
		[]string{"/bin/sh", "-c", `printf "FALLBACK=%s|ZDOT=%s\n" "${HIVETTY_FALLBACK_ZDOTDIR:-}" "${ZDOTDIR:-}"; exit 0`})
	if err != nil {
		t.Fatalf("Spawn fallback env: %v", err)
	}
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("等待进程退出超时")
	}
	out := string(s.Scrollback())
	idx := strings.Index(out, "FALLBACK=")
	if idx < 0 {
		t.Fatalf("输出缺少 FALLBACK=: %q", out)
	}
	line := out[idx:]
	if nl := strings.IndexAny(line, "\r\n"); nl >= 0 {
		line = line[:nl]
	}
	parts := strings.SplitN(line, "|", 2)
	fallbackDir := strings.TrimPrefix(parts[0], "FALLBACK=")
	if fallbackDir == "" || !strings.Contains(filepath.Base(fallbackDir), "hivetty-zsh-") {
		t.Fatalf("期望生成 hivetty-zsh-* fallback 目录，实际 %q (line=%q)", fallbackDir, line)
	}
	// waitLoop 会在 close(done) 前清掉临时目录
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(fallbackDir); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("进程退出后应自动清理临时 ZDOTDIR %s", fallbackDir)
}

func TestOSC7CwdTracking(t *testing.T) {
	var p oscParser
	// 跨两次 feed 的 BEL 终结 + 空格转义
	if cwd, _, _, _ := p.feed([]byte("\x1b]7;file://macbook/Users/dev/my")); cwd != "" {
		t.Fatalf("未闭合序列不应提前产出: %q", cwd)
	}
	if cwd, _, _, _ := p.feed([]byte("%20repo\x07trailing")); cwd != "/Users/dev/my repo" {
		t.Fatalf("期望 /Users/dev/my repo，实际 %q", cwd)
	}
	// OSC 0 / OSC 2 标题识别（BEL 与 ST）
	if cwd, title, _, _ := p.feed([]byte("\x1b]0;agy --conversation=abc\x07")); cwd != "" || title != "agy --conversation=abc" {
		t.Fatalf("OSC 0 标题解析异常: cwd=%q title=%q", cwd, title)
	}
	if _, title, _, _ := p.feed([]byte("\x1b]2;claude\x1b\\")); title != "claude" {
		t.Fatalf("OSC 2 (ST) 标题解析异常: title=%q", title)
	}
	// ST (\x1b\\) 终结 OSC 7
	if cwd, _, _, _ := p.feed([]byte("\x1b]7;file://localhost/tmp/work/\x1b\\")); cwd != "/tmp/work" {
		t.Fatalf("ST 终结解析失败，实际 %q", cwd)
	}
	// OSC 133 C/D 命令边界解析
	if _, _, evs, _ := p.feed([]byte("\x1b]133;C\x07output\x1b]133;D;2\x07")); len(evs) != 2 || evs[0] != "C" || evs[1] != "D;2" {
		t.Fatalf("OSC 133 解析异常: %v", evs)
	}
	// OSC 7501 序列识别
	if _, _, _, ev7501 := p.feed([]byte("\x1b]7501;state=working:progress=42\x1b\\")); len(ev7501) != 1 || ev7501[0] != "state=working:progress=42" {
		t.Fatalf("OSC 7501 识别异常: %v", ev7501)
	}
}

func TestOSC7501ParsingLimitsAndCapabilityQuery(t *testing.T) {
	now := time.Unix(1700000000, 0)

	// 1. 合法能力查询与状态报文
	if _, _, isQuery, ok := parseOSC7501("?", now); !ok || !isQuery {
		t.Fatalf("? 应识别为能力查询: isQuery=%v ok=%v", isQuery, ok)
	}

	b64Title := base64.StdEncoding.EncodeToString([]byte("需要工具授权"))
	b64Msg := base64.StdEncoding.EncodeToString([]byte("Allow Bash(go test ./...)?"))
	st, isClear, isQuery, ok := parseOSC7501(
		"state=blocked:kind=permission:app=claude:progress=65:title="+b64Title+":msg="+b64Msg+":ignored=foo",
		now,
	)
	if !ok || isClear || isQuery {
		t.Fatalf("合法 blocked 报文解析失败: ok=%v clear=%v query=%v", ok, isClear, isQuery)
	}
	if st.State != "blocked" || st.Kind != "permission" || st.App != "claude" || st.Progress == nil || *st.Progress != 65 ||
		st.Title != "需要工具授权" || st.Message != "Allow Bash(go test ./...)? "[:len("Allow Bash(go test ./...)?")] {
		t.Fatalf("parsed ProgramStatus 字段不符合预期: %+v", st)
	}

	// 2. 无效字段与越界长度必须整条丢弃
	invalids := []string{
		"",
		"app=claude",                           // 缺少 state
		"state=bogus",                          // 非法 state
		"state=blocked:kind=weird",             // 非法 kind
		"state=working:progress=101",           // 越界进度
		"state=working:progress=-1",            // 负进度
		"state=working:id=bad/seg/with spaces", // id 含非法字符
		"state=working:id=a/b/c/d/e/f/g/h/i",   // id 超过 8 层
		"state=working:app=invalid app!",       // app 含非法字符
		"state=working:title=***notbase64***",  // title 非法 base64
		"state=working:title=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 200)), // title 解码超 192B
		"state=working:msg=" + strings.Repeat("A", 2800),                                           // msg 编码超 2732B
		strings.Repeat("x", maxOSC7501RawLen+1),                                                    // 总长超限
	}
	for _, raw := range invalids {
		if _, _, _, valid := parseOSC7501(raw, now); valid {
			t.Fatalf("非法 OSC 7501 报文应被丢弃: %q", raw)
		}
	}

	// 3. Session 子任务存储、前缀清理与 clear
	s := &Session{scroll: newRingBuf(64)}
	sub1, _, _, ok1 := parseOSC7501("state=working:id=build/lint:app=make:progress=20", now)
	sub2, _, _, ok2 := parseOSC7501("state=done:id=build/unit:app=go", now.Add(time.Second))
	sub3, _, _, ok3 := parseOSC7501("state=error:id=deploy:app=tf", now.Add(2*time.Second))
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("子任务解析失败")
	}
	s.applyOSC7501Locked(st, false)
	s.applyOSC7501Locked(sub1, false)
	s.applyOSC7501Locked(sub2, false)
	s.applyOSC7501Locked(sub3, false)

	root, subs := s.ProgramStatus()
	if root == nil || root.State != "blocked" || len(subs) != 3 || subs[0].ID != "build/lint" {
		t.Fatalf("ProgramStatus 返回异常: root=%+v subs=%+v", root, subs)
	}
	// 按父路径 build 清理应同时移除 build/lint 与 build/unit，保留 deploy
	clrSub, clrFlag, _, okClr := parseOSC7501("state=clear:id=build", now)
	if !okClr || !clrFlag {
		t.Fatal("sub clear 解析失败")
	}
	s.applyOSC7501Locked(clrSub, true)
	_, subs = s.ProgramStatus()
	if len(subs) != 1 || subs[0].ID != "deploy" {
		t.Fatalf("前缀清理后应只剩 deploy，实际 %+v", subs)
	}

	// 4. 真实 PTY：发出 ESC ] 7501 ; ? BEL 后能收到 CapabilityReply 且不修改 LastInputAt
	probeScript := fmt.Sprintf(
		`stty raw -echo; printf '\033]7501;?\007'; printf 'CAP='; dd bs=1 count=%d 2>/dev/null; exit 0`,
		len(OSC7501CapabilityReply),
	)
	ps, err := Spawn(t.TempDir(), nil, 80, 24, []string{"/bin/sh", "-c", probeScript})
	if err != nil {
		t.Fatalf("Spawn capability probe: %v", err)
	}
	defer ps.Close()
	select {
	case <-ps.Done():
	case <-time.After(4 * time.Second):
		t.Fatalf("等待能力探测退出超时，scrollback=%q", ps.Scrollback())
	}
	if !bytes.Contains(ps.Scrollback(), []byte("CAP="+OSC7501CapabilityReply)) {
		t.Fatalf("PTY 应收到 OSC 7501 能力回包，scrollback=%q", ps.Scrollback())
	}
	if !ps.LastInputAt().IsZero() {
		t.Fatalf("能力探测回包不应修改 LastInputAt，实际 %v", ps.LastInputAt())
	}
}

func TestMergeEnvStripsForeignTerminalShimsAndVars(t *testing.T) {
	base := []string{
		"HOME=/Users/u",
		"PATH=/Users/u/.cmuxterm/cmux-cli-shims/ABC:/Applications/cmux.app/Contents/Resources/bin:/Users/u/.local/bin:/usr/bin",
		"CMUX_SURFACE_ID=surf-1",
		"CMUX_CLAUDE_WRAPPER_SHIM=/Users/u/.cmuxterm/cmux-cli-shims/ABC/claude",
		"GHOSTTY_RESOURCES_DIR=/Applications/cmux.app/Contents/Resources/ghostty",
		"TERMINFO=/Applications/cmux.app/Contents/Resources/terminfo",
		"TMUX=/tmp/tmux-1000/default",
		"TERM_PROGRAM_VERSION=1.3.2",
	}
	extra := []string{
		"HIVETTY_BIN_DIR=/tmp/hv-shims",
	}
	merged := mergeEnv(base, extra)
	got := make(map[string]string, len(merged))
	for _, kv := range merged {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			got[k] = v
		}
	}
	for _, forbidden := range []string{
		"CMUX_SURFACE_ID", "CMUX_CLAUDE_WRAPPER_SHIM", "GHOSTTY_RESOURCES_DIR",
		"TERMINFO", "TMUX", "TERM_PROGRAM_VERSION",
	} {
		if v, exists := got[forbidden]; exists {
			t.Fatalf("mergeEnv 应剔除污染变量 %s，实际保留 %q", forbidden, v)
		}
	}
	wantPath := "/tmp/hv-shims:/Users/u/.local/bin:/usr/bin"
	if got["PATH"] != wantPath {
		t.Fatalf("mergeEnv PATH = %q, want %q", got["PATH"], wantPath)
	}
	if got["TERM_PROGRAM"] != "hivetty" {
		t.Fatalf("TERM_PROGRAM = %q, want hivetty", got["TERM_PROGRAM"])
	}
}

// 从 Claude Code 等 Agent 会话里启动 Hivetty 时，父会话的身份标记不能传进子 PTY：
// 否则子 claude 会认定自己是子会话并关闭 transcript 保存（"inherited CLAUDE_CODE_CHILD_SESSION marker"）。
func TestMergeEnvStripsParentAgentSessionMarkers(t *testing.T) {
	base := []string{
		"HOME=/Users/u",
		"PATH=/usr/bin",
		"CLAUDECODE=1",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		"CLAUDE_CODE_SESSION_ID=448063dc-6b4a-4855-865f-6afa0512157e",
		"CLAUDE_CODE_CHILD_SESSION=1",
		"CLAUDE_CODE_CHILD_NOTES_DIR=/tmp/notes",
		"CLAUDE_CODE_EXECPATH=/Users/u/.local/bin/claude",
		"CLAUDE_CODE_MESSAGING_SOCKET=/tmp/claude.sock",
		"CLAUDE_CODE_MESSAGING_TOKEN=secret",
		"CLAUDE_CODE_SESSION_ATTENDED=1",
		"CLAUDE_CODE_AUTO_MODE_SERVER=http://127.0.0.1:1234",
		"CLAUDE_PID=4242",
		"CLAUDE_PLUGIN_DATA=/Users/u/.claude/plugins/data/x",
		"CODEX_COMPANION_SESSION_ID=448063dc",
		"CODEX_COMPANION_TRANSCRIPT_PATH=/tmp/t.jsonl",
		// 用户自己的 Claude Code 配置必须保留。
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS=32000",
		"CLAUDE_CONFIG_DIR=/Users/u/.claude-work",
		"ANTHROPIC_API_KEY=sk-test",
	}
	got := make(map[string]string)
	for _, kv := range mergeEnv(base, nil) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			got[k] = v
		}
	}
	for _, forbidden := range []string{
		"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID",
		"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_CHILD_NOTES_DIR", "CLAUDE_CODE_EXECPATH",
		"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_SESSION_ATTENDED",
		"CLAUDE_CODE_AUTO_MODE_SERVER", "CLAUDE_PID", "CLAUDE_PLUGIN_DATA",
		"CODEX_COMPANION_SESSION_ID", "CODEX_COMPANION_TRANSCRIPT_PATH",
	} {
		if v, exists := got[forbidden]; exists {
			t.Fatalf("mergeEnv 应剔除父 Agent 会话标记 %s，实际保留 %q", forbidden, v)
		}
	}
	for k, want := range map[string]string{
		"CLAUDE_CODE_USE_BEDROCK":       "1",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32000",
		"CLAUDE_CONFIG_DIR":             "/Users/u/.claude-work",
		"ANTHROPIC_API_KEY":             "sk-test",
	} {
		if got[k] != want {
			t.Fatalf("mergeEnv 应保留用户配置 %s=%q，实际 %q", k, want, got[k])
		}
	}
}

type mockScreen struct {
	mu      sync.Mutex
	cols    int
	rows    int
	buf     bytes.Buffer
	cleared bool
	closed  bool
}

func (m *mockScreen) Write(p []byte) {
	m.mu.Lock()
	m.buf.Write(p)
	m.mu.Unlock()
}

func (m *mockScreen) Resize(cols, rows int) {
	m.mu.Lock()
	m.cols, m.rows = cols, rows
	m.mu.Unlock()
}

func (m *mockScreen) Snapshot() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.buf.Bytes()...)
}

func (m *mockScreen) Text() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.String()
}

func (m *mockScreen) ClearScreen() bool {
	m.mu.Lock()
	m.cleared = true
	m.buf.Reset()
	m.mu.Unlock()
	return true
}

func (m *mockScreen) NewMirror() (ScreenMirror, error) {
	return nil, fmt.Errorf("mock mirror disabled")
}

func (m *mockScreen) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	return nil
}

func TestSubscribeStreamOrderingAndMockScreen(t *testing.T) {
	var scrMu sync.Mutex
	var scr *mockScreen
	SetScreenFactory(func(cols, rows int) (ScreenEmulator, error) {
		scrMu.Lock()
		scr = &mockScreen{cols: cols, rows: rows}
		scrMu.Unlock()
		return scr, nil
	})
	defer SetScreenFactory(nil)

	s, err := Spawn(t.TempDir(), nil, 108, 34, []string{"sh"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Close()

	if _, err := s.Write([]byte("echo stream-snap-1\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if bytes.Contains(s.Scrollback(), []byte("stream-snap-1")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := s.Resize(112, 38); err != nil {
		t.Fatalf("Resize: %v", err)
	}

	snap, cols, rows, format, ch, unsub := s.SubscribeStream()
	defer unsub()

	if format != "snapshot" {
		t.Fatalf("format = %q, 期望 snapshot", format)
	}
	if cols != 112 || rows != 38 {
		t.Fatalf("SubscribeStream size = %dx%d, 期望 112x38", cols, rows)
	}
	if !bytes.Contains(snap, []byte("stream-snap-1")) {
		t.Fatalf("snapshot 未包含历史输出: %q", snap)
	}

	if err := s.Resize(90, 26); err != nil {
		t.Fatalf("Resize 2: %v", err)
	}
	if _, err := s.Write([]byte("echo stream-live-2\n")); err != nil {
		t.Fatalf("Write 2: %v", err)
	}

	sawResize := false
	sawData := false
	var afterResize bytes.Buffer
	timeout := time.After(3 * time.Second)
	for !(sawResize && sawData) {
		select {
		case <-timeout:
			t.Fatalf("等待流事件超时: sawResize=%v sawData=%v afterResize=%q", sawResize, sawData, afterResize.Bytes())
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("streamCh 意外关闭")
			}
			if ev.Cols > 0 || ev.Rows > 0 {
				if ev.Cols == 90 && ev.Rows == 26 {
					sawResize = true
				}
				continue
			}
			if sawResize {
				afterResize.Write(ev.Data)
				if bytes.Contains(afterResize.Bytes(), []byte("stream-live-2")) {
					sawData = true
				}
			} else if bytes.Contains(ev.Data, []byte("stream-live-2")) {
				t.Fatalf("stream-live-2 出现在 Resize(90,26) 事件之前")
			}
		}
	}

	unsub()
	s.mu.Lock()
	remainingSubs := len(s.streamSubs)
	s.mu.Unlock()
	if remainingSubs != 0 {
		t.Fatalf("unsub 后 streamSubs 应为空，实际 %d", remainingSubs)
	}

	_ = s.Close()
	scrMu.Lock()
	closed := scr != nil && scr.closed
	scrMu.Unlock()
	if !closed {
		t.Fatal("Session.Close 应关闭 ScreenEmulator")
	}
}

func TestTrimWrappedRawScrollback(t *testing.T) {
	if got := TrimWrappedRawScrollback(nil); got != nil {
		t.Fatalf("nil 输入应返回 nil，实际 %q", got)
	}
	midCSI := []byte("38;2;1;2;3mfoo\nbar\nbaz")
	got := string(TrimWrappedRawScrollback(midCSI))
	if got != "\x1b[0mbar\nbaz" {
		t.Fatalf("TrimWrappedRawScrollback(midCSI) = %q, want %q", got, "\x1b[0mbar\nbaz")
	}
	// 无换行时应跳过 UTF-8 续字节与残缺 CSI 参数并补 \x1b[0m
	noNL := append([]byte{0x80, 0xBF}, []byte("38;5;12mhello")...)
	gotNoNL := string(TrimWrappedRawScrollback(noNL))
	if gotNoNL != "\x1b[0mhello" {
		t.Fatalf("TrimWrappedRawScrollback(noNL) = %q, want %q", gotNoNL, "\x1b[0mhello")
	}
}

func TestScreenTextUsesEmulatorAndReportsMissing(t *testing.T) {
	plain, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "sleep 5"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer plain.Close()
	if _, ok := plain.ScreenText(); ok {
		t.Fatal("未注册屏幕仿真器时 ScreenText 应返回 ok=false")
	}

	SetScreenFactory(func(cols, rows int) (ScreenEmulator, error) {
		return &mockScreen{cols: cols, rows: rows}, nil
	})
	defer SetScreenFactory(nil)

	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"sh", "-c", "printf screen-text-1; sleep 5"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if text, ok := s.ScreenText(); ok && strings.Contains(text, "screen-text-1") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	text, ok := s.ScreenText()
	t.Fatalf("ScreenText 应返回仿真器文字，实际 ok=%v text=%q", ok, text)
}
