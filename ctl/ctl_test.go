package ctl

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

func TestCtlRexStyleCommandsAndContextAwareness(t *testing.T) {
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{
		{Name: "shell", Bin: "/bin/sh", Desc: "sh"},
	})
	t.Cleanup(wm.CloseAll)

	ts := httptest.NewServer(server.NewStandaloneMux(orch, wm))
	t.Cleanup(ts.Close)

	addr := strings.TrimPrefix(ts.URL, "http://")
	ws, err := client.New(ts.URL).CreateWorkspace(client.CreateWorkspaceRequest{
		Name: "ctl-ws", Agent: "shell", Kind: "local",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 模拟处于 hivetty 终端内部（通过环境变量自动锁定当前工作区与主终端）
	t.Setenv("HIVETTY_WORKSPACE_ID", ws.ID)
	t.Setenv("HIVETTY_TERMINAL_ID", "agent")

	runCmd := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(addr, args, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// 1. ls -json 应列出新建工作区
	code, out, errOut := runCmd("ls", "-json")
	if code != 0 {
		t.Fatalf("ls 失败 code=%d err=%s", code, errOut)
	}
	var list []client.Workspace
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].ID != ws.ID {
		t.Fatalf("ls -json 输出异常: err=%v out=%s", err, out)
	}

	// 2. split -json（不传 -wid，自动读取 HIVETTY_WORKSPACE_ID）
	code, out, errOut = runCmd("split", "-title", "pane-two", "-json", "--", "/bin/sh")
	if code != 0 {
		t.Fatalf("split 失败 code=%d err=%s", code, errOut)
	}
	var tm client.WorkspaceTerminal
	if err := json.Unmarshal([]byte(out), &tm); err != nil || tm.ID == "" || tm.Title != "pane-two" {
		t.Fatalf("split -json 返回异常: err=%v out=%s", err, out)
	}

	// 3. send & wait & capture（省略 wid，验证发送至分屏终端与默认主终端）
	code, _, errOut = runCmd("send", "-tid", tm.ID, "-submit", "printf 'CTL_SEND_%s\\n' OK")
	if code != 0 {
		t.Fatalf("send 失败 code=%d err=%s", code, errOut)
	}
	code, out, errOut = runCmd("wait", "-tid", tm.ID, "-states", "working,done,idle", "-pattern", "CTL_SEND_OK", "-timeout", "5")
	if code != 0 || !strings.Contains(out, "CTL_SEND_OK") {
		t.Fatalf("wait 失败 code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCmd("capture", "-tid", tm.ID, "-lines", "20", "-json")
	if code != 0 {
		t.Fatalf("capture 失败 code=%d err=%s", code, errOut)
	}
	var capOut client.TerminalOutput
	if err := json.Unmarshal([]byte(out), &capOut); err != nil || !strings.Contains(capOut.Text, "CTL_SEND_OK") {
		t.Fatalf("capture -json 异常: err=%v out=%s", err, out)
	}

	// 4. run -wait -split v -json 应透传非零退出码并带回输出
	code, out, errOut = runCmd("run", "-wait", "-split", "v", "-json", "--", "printf 'CTL_RUN_%s\\n' FAIL && exit 5")
	if code != 5 {
		t.Fatalf("run -wait 期望透传 exit code 5，实际 code=%d out=%s err=%s", code, out, errOut)
	}
	var runRes client.RunResult
	if err := json.Unmarshal([]byte(out), &runRes); err != nil || runRes.Split != "vertical" || runRes.ExitCode != 5 || !strings.Contains(runRes.Output, "CTL_RUN_FAIL") {
		t.Fatalf("run -wait -json 返回异常: err=%v out=%s", err, out)
	}
}
