package pty

import (
	"bytes"
	"os"
	"path/filepath"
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
	if cwd, _ := p.feed([]byte("\x1b]7;file://macbook/Users/dev/my")); cwd != "" {
		t.Fatalf("未闭合序列不应提前产出: %q", cwd)
	}
	if cwd, _ := p.feed([]byte("%20repo\x07trailing")); cwd != "/Users/dev/my repo" {
		t.Fatalf("期望 /Users/dev/my repo，实际 %q", cwd)
	}
	// OSC 0 / OSC 2 标题识别（BEL 与 ST）
	if cwd, title := p.feed([]byte("\x1b]0;agy --conversation=abc\x07")); cwd != "" || title != "agy --conversation=abc" {
		t.Fatalf("OSC 0 标题解析异常: cwd=%q title=%q", cwd, title)
	}
	if _, title := p.feed([]byte("\x1b]2;claude\x1b\\")); title != "claude" {
		t.Fatalf("OSC 2 (ST) 标题解析异常: title=%q", title)
	}
	// ST (\x1b\\) 终结 OSC 7
	if cwd, _ := p.feed([]byte("\x1b]7;file://localhost/tmp/work/\x1b\\")); cwd != "/tmp/work" {
		t.Fatalf("ST 终结解析失败，实际 %q", cwd)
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
