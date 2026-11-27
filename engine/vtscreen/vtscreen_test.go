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
