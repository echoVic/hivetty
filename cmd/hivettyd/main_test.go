package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

func TestAgents(t *testing.T) {
	orch, err := engine.New(t.TempDir() + "/repo")
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	fake := filepath.Join(base, "fake-agent.sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho working on \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	agents := append(engine.DefaultAgents(base),
		engine.Agent{Name: "fake", Bin: "bash", Args: []string{fake}, Desc: "测试用假 agent"})
	wm := engine.NewWorkspaceManager(orch, agents)
	t.Cleanup(wm.CloseAll)
	ts := httptest.NewServer(server.NewStandaloneMux(orch, wm))
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/api/v1/agents")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}
	var got []engine.AgentInfo
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	byName := map[string]engine.AgentInfo{}
	for _, a := range got {
		byName[a.Name] = a
	}
	if _, ok := byName["shell"]; !ok {
		t.Fatalf("应包含 shell agent，got %v", byName)
	}
	if _, ok := byName["demo"]; ok {
		t.Fatalf("默认不应包含 demo agent，got %v", byName)
	}
	fakeInfo, ok := byName["fake"]
	if !ok {
		t.Fatalf("应包含 fake agent，got %v", byName)
	}
	if !fakeInfo.Available {
		t.Error("fake agent 应标记可用")
	}
	if fakeInfo.Desc == "" {
		t.Error("fake agent 应有描述")
	}
}

// TestAgentEnv 验证 -agentenv 环境变量注入到已注册 agent
// （真实 agent 直连自定义端点的配置链路）。
func TestAgentEnv(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\necho claude 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	base := t.TempDir()
	agents, err := buildAgents(base, false, nil, []string{
		"claude=ANTHROPIC_BASE_URL=http://127.0.0.1:9101",
		"claude=ANTHROPIC_API_KEY=sk-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range agents {
		if a.Name == "claude" {
			found = true
			env := strings.Join(a.Env, " ")
			if !strings.Contains(env, "ANTHROPIC_BASE_URL=http://127.0.0.1:9101") ||
				!strings.Contains(env, "ANTHROPIC_API_KEY=sk-test") {
				t.Fatalf("claude env 注入异常: %v", a.Env)
			}
		}
	}
	if !found {
		t.Fatalf("期望注册 claude agent，但未找到")
	}
	// 未知 agent 报错
	if _, err := buildAgents(base, false, nil, []string{"nope=K=V"}); err == nil {
		t.Error("对未注册 agent 注入 env 应报错")
	}
	// 非法格式报错
	if _, err := buildAgents(base, false, nil, []string{"claude=BROKEN"}); err == nil {
		t.Error("非法 -agentenv 格式应报错")
	}
}
