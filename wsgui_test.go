package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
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
