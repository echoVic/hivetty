package vtscreen

import (
	"io"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
)

type testConn struct{}

func (testConn) Read(_ []byte) (int, error)  { select {} }
func (testConn) Write(p []byte) (int, error) { return len(p), nil }
func (testConn) Close() error                { return nil }

func TestVTScreenSnapshotReconnect(t *testing.T) {
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load: %v", err)
	}
	scr, err := New(120, 36)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer scr.Close()

	scr.Write([]byte("header line 1\r\nheader line 2\r\n"))
	scr.Resize(95, 40)
	// 模拟 zsh PROMPT_SP：% + 94 个空格 + \r\x1b[K + prompt（在 95 列下不折行）
	promptSP := "\x1b[7m%\x1b[0m" + strings.Repeat(" ", 94) + "\r\x1b[K→ wt-ws git:(feat) "
	scr.Write([]byte(promptSP))

	snap := scr.Snapshot()
	if len(snap) == 0 {
		t.Fatal("Snapshot 不应为空")
	}

	var _ io.ReadWriteCloser = testConn{}
	restored, err := terminal.New(terminal.Options{
		Conn:          testConn{},
		ResizeByConn:  true,
		NoExitMessage: true,
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer restored.Close()

	restored.Resize(95, 40)
	restored.Feed(snap)

	txt := restored.Text()
	if !strings.Contains(txt, "→ wt-ws git:(feat)") {
		t.Fatalf("恢复后文本缺少 prompt，实际:\n%s", txt)
	}
	if strings.Contains(txt, "%") {
		t.Fatalf("PROMPT_SP 的 %% 占位符不应残留在恢复画面中，实际:\n%s", txt)
	}
	for _, line := range strings.Split(txt, "\n") {
		if strings.Contains(line, "→ wt-ws") && !strings.Contains(line, "git:(feat)") {
			t.Fatalf("prompt 行发生异常折行: %q\n完整输出:\n%s", line, txt)
		}
	}
}

func TestVTScreenMirrorIncrementalAndResize(t *testing.T) {
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load: %v", err)
	}
	scr, err := New(95, 24)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer scr.Close()

	scr.Write([]byte("line-one\r\nline-two\r\n"))
	m, err := scr.NewMirror()
	if err != nil {
		t.Fatalf("NewMirror: %v", err)
	}
	defer m.Close()

	dst, err := terminal.New(terminal.Options{
		Conn:          testConn{},
		ResizeByConn:  true,
		NoExitMessage: true,
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer dst.Close()
	dst.Resize(95, 24)

	f1, _ := m.Frame()
	if len(f1) == 0 {
		t.Fatal("首帧镜像不应为空")
	}
	dst.Feed(f1)
	if !strings.Contains(dst.Text(), "line-one") || !strings.Contains(dst.Text(), "line-two") {
		t.Fatalf("首帧镜像缺少已有内容:\n%s", dst.Text())
	}

	scr.Write([]byte("line-three\r\n"))
	f2, _ := m.Frame()
	dst.Feed(f2)
	if !strings.Contains(dst.Text(), "line-three") {
		t.Fatalf("增量帧缺少 line-three:\n%s", dst.Text())
	}

	scr.Resize(70, 18)
	dst.Resize(70, 18)
	f3, _ := m.Frame()
	dst.Feed(f3)
	if c, r := dst.Size(); c != 70 || r != 18 {
		t.Fatalf("镜像 resize 后尺寸 = %dx%d, 期望 70x18", c, r)
	}

	if !scr.ClearScreen() {
		t.Fatal("ClearScreen 应返回 true")
	}
	f4, _ := m.Frame()
	dst.Feed(f4)
	if strings.Contains(dst.Text(), "line-one") {
		t.Fatalf("ClearScreen 镜像后不应残留旧行:\n%s", dst.Text())
	}
}

func TestVTScreenTextRendersCursorMovesAndAltScreen(t *testing.T) {
	if err := terminal.Load(); err != nil {
		t.Fatalf("terminal.Load: %v", err)
	}
	scr, err := New(40, 6)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer scr.Close()

	// 回车后覆写行首：渲染结果应是覆写后的文字，而不是两段拼接。
	scr.Write([]byte("abcdef\rXY\r\n"))
	text := scr.Text()
	if !strings.Contains(text, "XYcdef") || strings.Contains(text, "abcdef") {
		t.Fatalf("Text 应反映光标覆写后的屏幕，实际 %q", text)
	}
	if strings.Contains(text, "\x1b") {
		t.Fatalf("Text 不应包含控制序列: %q", text)
	}

	// 备用屏幕（全屏 TUI）里的内容也要能读到。
	scr.Write([]byte("\x1b[?1049h\x1b[2J\x1b[Halt-screen-text"))
	if got := scr.Text(); !strings.Contains(got, "alt-screen-text") {
		t.Fatalf("Text 应包含备用屏幕内容，实际 %q", got)
	}
}
