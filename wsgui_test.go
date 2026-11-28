package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/engine/pty"
	"github.com/echoVic/hivetty/engine/vtscreen"
	"github.com/echoVic/hivetty/server"
	"github.com/egoist/mygo/plugins/terminal"
)

// TestWSTerminalSend 走真实的 server.AddWorkspaceRoutes：
// 用 httptest 起 WS，挂上 demo 交互工作区（这里用 sh 代替），
// 通过 MyGo terminal.Send（与键盘输入同路径）写 input，断言终端渲染回显。
func TestWSTerminalSend(t *testing.T) {
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agents := []engine.Agent{
		{Name: "test-sh", Bin: "sh", Desc: "测试用 sh"},
	}
	wm := engine.NewWorkspaceManager(orch, agents)
	mux := http.NewServeMux()
	server.AddWorkspaceRoutes(mux, wm)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ws, err := wm.Create(engine.CreateWorkspaceRequest{Name: "t", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	conn, err := newWSConn(ts.URL, ws.ID)
	if err != nil {
		t.Fatalf("newWSConn: %v", err)
	}
	defer conn.Close()

	term, err := terminal.New(terminal.Options{
		Conn: conn,
		Font: terminal.Font{Size: 13},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	term.Resize(80, 24)

	time.Sleep(500 * time.Millisecond)
	term.Send([]byte("echo hello-from-terminal\r"))
	time.Sleep(1 * time.Second)
	txt := term.Text()
	if !strings.Contains(txt, "hello-from-terminal") {
		t.Fatalf("终端文本未包含 hello-from-terminal，实际:\n%s", txt)
	}
	_ = json.Marshal // 保留 import（未来断言可能用）
}

func TestToWSBase(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:18080":          "ws://127.0.0.1:18080",
		"http://127.0.0.1:18080/":  "ws://127.0.0.1:18080",
		"https://example.com:8443": "wss://example.com:8443",
		"ws://localhost:9000/":     "ws://localhost:9000",
	}
	for in, want := range cases {
		if got := toWSBase(in); got != want {
			t.Errorf("toWSBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWSConnReconnectExactSizeAndResizeEcho(t *testing.T) {
	if err := vtscreen.Register(); err != nil {
		t.Fatalf("vtscreen.Register: %v", err)
	}
	defer pty.SetScreenFactory(nil)

	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agents := []engine.Agent{
		{Name: "test-sh", Bin: "sh", Desc: "测试用 sh"},
	}
	wm := engine.NewWorkspaceManager(orch, agents)
	defer wm.CloseAll()

	mux := http.NewServeMux()
	server.AddWorkspaceRoutes(mux, wm)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ws, err := wm.Create(engine.CreateWorkspaceRequest{Name: "t-reconn", Agent: "test-sh"})
	if err != nil {
		t.Fatal(err)
	}

	// 先在服务端把 PTY 设为 100x30 并输出 95 列 zsh PROMPT_SP + prompt。
	rawWS, err := wm.Get(ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := rawWS.PTY().Resize(100, 30); err != nil {
		t.Fatalf("server resize: %v", err)
	}
	script := "printf '\\033[7m%%\\033[0m%" + "94s\\r\\033[K-> wt-ws-88ad git:(feat/ws-88ad) \\n'\n"
	if _, err := rawWS.PTY().Write([]byte(script)); err != nil {
		t.Fatalf("write pty: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(string(rawWS.PTY().Scrollback()), "wt-ws-88ad") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)

	conn, err := newWSConnContext(context.Background(), ts.URL, ws.ID, "agent")
	if err != nil {
		t.Fatalf("newWSConnContext: %v", err)
	}
	defer conn.Close()

	if conn.Format() != "mirror" {
		t.Fatalf("ready.format = %q, 期望 mirror", conn.Format())
	}
	if cols, rows := conn.InitialSize(); cols != 100 || rows != 30 {
		t.Fatalf("InitialSize = %dx%d, 期望 100x30", cols, rows)
	}

	term, err := terminal.New(terminal.Options{
		Conn:          conn,
		ResizeByConn:  true,
		NoExitMessage: true,
		Font:          terminal.Font{Size: 13},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()

	conn.Attach(term)
	if cols, rows := term.Size(); cols != 100 || rows != 30 {
		t.Fatalf("Attach 后尺寸 = %dx%d, 期望 100x30", cols, rows)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(term.Text(), "-> wt-ws-88ad git:(feat/ws-88ad)") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	txt := term.Text()
	if !strings.Contains(txt, "-> wt-ws-88ad git:(feat/ws-88ad)") {
		t.Fatalf("恢复后文本缺少单行 prompt，实际:\n%s", txt)
	}
	for _, line := range strings.Split(txt, "\n") {
		if strings.Contains(line, "-> wt-ws-88ad") && !strings.Contains(line, "git:(feat/ws-88ad)") {
			t.Fatalf("prompt 发生意外折行: %q\n完整输出:\n%s", line, txt)
		}
	}

	// 验证 Mirror 持续实时同步新输出。
	if _, err := rawWS.PTY().Write([]byte("echo mirror-live-check\n")); err != nil {
		t.Fatalf("write live pty: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(term.Text(), "mirror-live-check") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(term.Text(), "mirror-live-check") {
		t.Fatalf("镜像实时输出未同步:\n%s", term.Text())
	}

	// 验证 ResizeByConn 下客户端上行 resize -> 服务端 resize_echo -> 客户端生效。
	if err := conn.Resize(64, 22); err != nil {
		t.Fatalf("conn.Resize: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, r := term.Size(); c == 64 && r == 22 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if c, r := term.Size(); c != 64 || r != 22 {
		t.Fatalf("resize_echo 后终端尺寸 = %dx%d, 期望 64x22", c, r)
	}

	// 验证 ClearScreen 经服务端 Mirror 同步清屏。
	if err := conn.ClearScreen(); err != nil {
		t.Fatalf("conn.ClearScreen: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !strings.Contains(term.Text(), "mirror-live-check") {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("ClearScreen 后客户端镜像仍残留旧输出:\n%s", term.Text())
}
