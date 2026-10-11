package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
)

// TestTermOutput 验证 PTY 输出是否真的进入终端（与渲染解耦）。
// 无窗口时终端也会在 New 后约 0.5 秒启动程序。
func TestTermOutput(t *testing.T) {
	term, err := terminal.New(terminal.Options{
		Command: []string{"bash", "-c", "echo hello-agentor; echo world; exit 0"},
		Dir:     "/tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()

	select {
	case <-term.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("终端进程超时未退出")
	}

	text := term.Text()
	fmt.Printf("=== terminal text (len=%d) ===\n%s\n=== end ===\n", len(text), text)
	if len(text) == 0 {
		t.Error("终端内容为空：输出可能未进入 PTY")
	}
}
