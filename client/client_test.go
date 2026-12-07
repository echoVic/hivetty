package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAgents 验证 Agents() 请求 /api/v1/agents 并解析 daemon 的 agent 列表。
func TestAgents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agents" {
			t.Errorf("期望 /api/v1/agents，实际 %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"demo","bin":"bash","args":["demo-agent.sh"],"desc":"内置模拟 agent","available":true}]`))
	}))
	defer srv.Close()

	agents, err := New(srv.URL).Agents()
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].Name != "demo" || !agents[0].Available {
		t.Fatalf("解析异常: %+v", agents)
	}
}

// TestListAndCreateWorkspace 验证 ListWorkspaces() 与 CreateWorkspace() 请求 /api/v1/workspaces。
func TestListAndCreateWorkspace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/workspaces" {
			t.Fatalf("期望 /api/v1/workspaces，实际 %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`[{"id":"ws-1","name":"默认工作区","kind":"local","agent":"shell","alive":true}]`))
		case http.MethodPost:
			var req CreateWorkspaceRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.Name != "修复登录" || req.Kind != "worktree" || req.Agent != "claude" {
				t.Fatalf("请求体异常: %+v", req)
			}
			_, _ = w.Write([]byte(`{"id":"ws-2","name":"修复登录","kind":"worktree","branch":"feat/ws-2","agent":"claude","alive":true}`))
		default:
			t.Fatalf("意外方法 %s", r.Method)
		}
	}))
	defer srv.Close()

	c := New(srv.URL)
	list, err := c.ListWorkspaces()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "ws-1" || list[0].Kind != "local" {
		t.Fatalf("ListWorkspaces 结果异常: %+v", list)
	}

	ws, err := c.CreateWorkspace(CreateWorkspaceRequest{
		Name:  "修复登录",
		Kind:  "worktree",
		Agent: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ws.ID != "ws-2" || ws.Branch != "feat/ws-2" || ws.Agent != "claude" {
		t.Fatalf("CreateWorkspace 结果异常: %+v", ws)
	}
}

// NotifyWorkspace 是 Mac 上的界面在转述它已经显示过的通知，带 push:false，daemon 不再推到手机。
func TestNotifyWorkspaceDoesNotPushToPhones(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/workspaces/ws-1/notify" {
			t.Errorf("请求不对: %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ws-1"}`))
	}))
	defer srv.Close()
	if _, err := New(srv.URL).NotifyWorkspace("ws-1", "修复登录", "等待确认"); err != nil {
		t.Fatal(err)
	}
	if got["title"] != "修复登录" || got["body"] != "等待确认" || got["push"] != false {
		t.Fatalf("请求体应带 push:false: %v", got)
	}
}
