package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

func TestMCPServeStdioEndToEnd(t *testing.T) {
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

	// 先创建一个初始工作区供 MCP list/send_input/wait_for_state/get_output 测试
	cli := client.New(ts.URL)
	ws, err := cli.CreateWorkspace(client.CreateWorkspaceRequest{Name: "mcp-ws", Agent: "shell", Kind: "local"})
	if err != nil {
		t.Fatal(err)
	}

	reqs := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2024-11-05"}},
		{"jsonrpc": "2.0", "method": "notifications/initialized"},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "list_workspaces", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{
			"name": "send_input",
			"arguments": map[string]any{
				"workspace_id": ws.ID,
				"data":         "printf 'MCP_PING_%s\\n' OK",
				"submit":       true,
			},
		}},
		{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": map[string]any{
			"name": "wait_for_state",
			"arguments": map[string]any{
				"workspace_id":    ws.ID,
				"states":          []string{"working", "done", "idle"},
				"pattern":         "MCP_PING_OK",
				"timeout_seconds": 4,
			},
		}},
		{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{
			"name": "get_output",
			"arguments": map[string]any{
				"workspace_id": ws.ID,
				"lines":        20,
			},
		}},
		{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{
			"name": "run_command",
			"arguments": map[string]any{
				"workspace_id":    ws.ID,
				"shell_cmd":       "printf 'MCP_RUN_%s\\n' OK && exit 0",
				"split":           "horizontal",
				"wait":            true,
				"timeout_seconds": 5,
			},
		}},
		{"jsonrpc": "2.0", "id": 8, "method": "tools/call", "params": map[string]any{
			"name": "archive_workspace",
			"arguments": map[string]any{
				"workspace_id": ws.ID,
			},
		}},
	}

	var inBuf bytes.Buffer
	for _, r := range reqs {
		b, _ := json.Marshal(r)
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}

	var outBuf bytes.Buffer
	if err := ServeStdio(context.Background(), cli, &inBuf, &outBuf); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("期望 8 条 JSON-RPC 响应（通知不响应），实际 %d:\n%s", len(lines), outBuf.String())
	}

	// id=2: tools/list 应返回 11 个注册工具
	var listResp struct {
		ID     int `json:"id"`
		Result struct {
			Tools []toolSpec `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 11 {
		t.Fatalf("期望 11 个 MCP 工具，实际 %d", len(listResp.Result.Tools))
	}

	// id=5: wait_for_state 匹配 MCP_PING_OK
	if !strings.Contains(lines[4], "MCP_PING_OK") || !strings.Contains(lines[4], `\"matched\": true`) {
		t.Fatalf("wait_for_state 响应异常: %s", lines[4])
	}
	// id=6: get_output 包含 MCP_PING_OK
	if !strings.Contains(lines[5], "MCP_PING_OK") {
		t.Fatalf("get_output 响应异常: %s", lines[5])
	}
	// id=7: run_command 包含 MCP_RUN_OK
	if !strings.Contains(lines[6], "MCP_RUN_OK") || !strings.Contains(lines[6], `\"exited\": true`) {
		t.Fatalf("run_command 响应异常: %s", lines[6])
	}
	// id=8: archive_workspace 成功
	if !strings.Contains(lines[7], `\"archived\"`) {
		t.Fatalf("archive_workspace 响应异常: %s", lines[7])
	}
}
