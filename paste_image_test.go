package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func TestHandleTerminalPasteImageSavesPNGAndPastesPath(t *testing.T) {
	dir := t.TempDir()
	prev := pasteImageDirOverride
	pasteImageDirOverride = dir
	defer func() { pasteImageDirOverride = prev }()

	pngPayload := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	d := transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngPayload)))

	var pasted string
	handled := handleTerminalPaste(d, func(s string) { pasted = s })
	if !handled {
		t.Fatal("纯图片剪贴板应被 handleTerminalPaste 接管")
	}
	path := strings.TrimSpace(pasted)
	if !strings.HasPrefix(path, dir) || !strings.HasSuffix(path, ".png") || !strings.HasSuffix(pasted, " ") {
		t.Fatalf("粘贴内容格式异常: %q", pasted)
	}
	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取落盘 PNG 失败: %v", err)
	}
	if !bytes.Equal(gotBytes, pngPayload) {
		t.Fatalf("落盘 PNG 内容不匹配: got=%v want=%v", gotBytes, pngPayload)
	}
}

func TestHandleTerminalPastePrefersTextWhenBothPresent(t *testing.T) {
	dir := t.TempDir()
	prev := pasteImageDirOverride
	pasteImageDirOverride = dir
	defer func() { pasteImageDirOverride = prev }()

	d := transfer.New(transfer.NewItem(
		transfer.Bytes(transfer.Text, []byte("hello text")),
		transfer.Bytes(transfer.PNG, []byte("PNG-BYTES")),
	))

	called := false
	handled := handleTerminalPaste(d, func(string) { called = true })
	if handled || called {
		t.Fatalf("同时存在纯文本与图片时应保留默认文本粘贴，不应截获: handled=%v called=%v", handled, called)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("放行文本粘贴时不应写入临时 PNG 文件: entries=%v err=%v", entries, err)
	}
}

func TestHandleTerminalPasteFinderFilesQuotesPaths(t *testing.T) {
	f1 := "/tmp/simple.png"
	f2 := "/tmp/my dir/it's image.png"
	d, err := transfer.FileData(f1, f2)
	if err != nil {
		t.Fatalf("FileData: %v", err)
	}

	var pasted string
	if !handleTerminalPaste(d, func(s string) { pasted = s }) {
		t.Fatal("Finder 文件列表应被接管")
	}
	want := `/tmp/simple.png '/tmp/my dir/it'\''s image.png' `
	if pasted != want {
		t.Fatalf("路径转义异常:\ngot:  %q\nwant: %q", pasted, want)
	}
}

func TestPruneStalePasteImages(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "paste-old.png")
	fresh := filepath.Join(dir, "paste-new.png")
	other := filepath.Join(dir, "keep-me.txt")
	for _, p := range []string{stale, fresh, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	pruneStalePasteImages(dir, 24*time.Hour)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("超过 24h 的旧截图应被清理: err=%v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("新截图不应被删除: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("非 paste-*.png 文件不应被删除: %v", err)
	}
}

type noopPasteConn struct {
	ch chan []byte
}

func newNoopPasteConn() *noopPasteConn {
	return &noopPasteConn{ch: make(chan []byte, 16)}
}

func (c *noopPasteConn) Read(_ []byte) (int, error) { select {} }
func (c *noopPasteConn) Write(p []byte) (int, error) {
	c.ch <- append([]byte(nil), p...)
	return len(p), nil
}
func (c *noopPasteConn) Close() error { return nil }

func TestTerminalOnPasteImageEndToEnd(t *testing.T) {
	dir := t.TempDir()
	prev := pasteImageDirOverride
	pasteImageDirOverride = dir
	defer func() { pasteImageDirOverride = prev }()

	conn := newNoopPasteConn()
	var term *terminal.Terminal
	var err error
	term, err = terminal.New(terminal.Options{
		Conn: conn,
		OnPaste: func(d transfer.Data) bool {
			return handleTerminalPaste(d, func(s string) {
				term.Paste(s)
			})
		},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()

	tt := ui.NewTester(func() {
		terminal.View(term).Style(style.Width(style.Fill), style.Height(style.Fill)).AutoFocus()
	}, 400, 200)
	tt.Frame()

	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, []byte("FAKEPNGDATA")))))
	pasteMod := ui.Super
	if runtime.GOOS != "darwin" {
		pasteMod = ui.Ctrl | ui.Shift
	}
	tt.Key(pasteMod, ui.KeyV)
	tt.Frame()

	deadline := time.After(2 * time.Second)
	var written string
	for {
		select {
		case <-deadline:
			t.Fatalf("等待终端接收贴图路径超时，已收到: %q", written)
		case b := <-conn.ch:
			written += string(b)
			if strings.Contains(written, dir) && strings.Contains(written, ".png") {
				return
			}
		}
	}
}
