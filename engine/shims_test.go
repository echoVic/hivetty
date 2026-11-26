package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareRuntimeShimsClaudeAndCodex(t *testing.T) {
	tmp := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}
	shimDir := filepath.Join(tmp, "shims")
	realDir := filepath.Join(tmp, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fakeClaude := filepath.Join(realDir, "claude")
	fakeCodex := filepath.Join(realDir, "codex")
	argDumpScript := "#!/bin/sh\nprintf 'ARGS:'\nfor a in \"$@\"; do printf '|%s' \"$a\"; done\nprintf '\\n'\n"
	if err := os.WriteFile(fakeClaude, []byte(argDumpScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeCodex, []byte(argDumpScript), 0o755); err != nil {
		t.Fatal(err)
	}

	hookBin := filepath.Join(tmp, "hivetty")
	gotDir, err := PrepareRuntimeShims(shimDir, hookBin)
	if err != nil || gotDir != shimDir {
		t.Fatalf("PrepareRuntimeShims 失败: dir=%q err=%v", gotDir, err)
	}

	// 验证 claude-hooks.json 含 SessionStart..SessionEnd
	rawSettings, err := os.ReadFile(filepath.Join(shimDir, "claude-hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawSettings, &parsed); err != nil {
		t.Fatalf("claude-hooks.json JSON 非法: %v", err)
	}
	hooksMap, _ := parsed["hooks"].(map[string]any)
	for _, ev := range claudeHookEvents {
		if _, ok := hooksMap[ev]; !ok {
			t.Fatalf("claude-hooks.json 缺少事件 %s", ev)
		}
	}

	runShim := func(bin string, args []string, extraEnv ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(shimDir, bin), args...)
		env := []string{
			"PATH=" + shimDir + ":" + realDir + ":/usr/bin:/bin",
			"HIVETTY_WORKSPACE_ID=ws-test",
			"HIVETTY_ADDR=127.0.0.1:18082",
		}
		env = append(env, extraEnv...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("执行 %s %v 失败: %v (%s)", bin, args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	// 1. 正常调用 claude / codex 应注入零配置参数
	settingsPath := filepath.Join(shimDir, "claude-hooks.json")
	if out := runShim("claude", []string{"hello world"}); out != "ARGS:|--settings|"+settingsPath+"|hello world" {
		t.Fatalf("claude 注入异常: %q", out)
	}
	wantNotify := `-c|notify=["` + hookBin + `","hook","codex"]`
	if out := runShim("codex", []string{"fix tests"}); out != "ARGS:|"+wantNotify+"|fix tests" {
		t.Fatalf("codex 注入异常: %q (want %q)", out, wantNotify)
	}
	// 当 hookBin 为绝对路径时应同时写入 hivetty 运行时 shim 并转发参数
	if err := os.WriteFile(hookBin, []byte(argDumpScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := runShim("hivetty", []string{"run", "-wait", "--", "go", "test"}); out != "ARGS:|run|-wait|--|go|test" {
		t.Fatalf("hivetty shim 转发异常: %q", out)
	}

	// 2. 子命令、版本查看、用户显式 --settings / notify= 应原样透传
	for _, tc := range []struct {
		bin  string
		args []string
		want string
	}{
		{"claude", []string{"--version"}, "ARGS:|--version"},
		{"claude", []string{"mcp", "list"}, "ARGS:|mcp|list"},
		{"claude", []string{"--settings", "/tmp/u.json", "hi"}, "ARGS:|--settings|/tmp/u.json|hi"},
		{"codex", []string{"--version"}, "ARGS:|--version"},
		{"codex", []string{"login"}, "ARGS:|login"},
		{"codex", []string{"-c", "notify=[]", "hi"}, "ARGS:|-c|notify=[]|hi"},
	} {
		if out := runShim(tc.bin, tc.args); out != tc.want {
			t.Fatalf("%s %v 应原样透传 %q，实际 %q", tc.bin, tc.args, tc.want, out)
		}
	}

	// 3. 禁用环境变量开关与外部终端（无 HIVETTY_WORKSPACE_ID）均原样透传
	if out := runShim("claude", []string{"hi"}, "HIVETTY_CLAUDE_HOOKS_DISABLED=1"); out != "ARGS:|hi" {
		t.Fatalf("HIVETTY_CLAUDE_HOOKS_DISABLED=1 应禁用注入，实际 %q", out)
	}
	if out := runShim("codex", []string{"hi"}, "HIVETTY_HOOKS_DISABLED=1"); out != "ARGS:|hi" {
		t.Fatalf("HIVETTY_HOOKS_DISABLED=1 应禁用 codex 注入，实际 %q", out)
	}
	cmdNoSess := exec.Command(filepath.Join(shimDir, "claude"), "hi")
	cmdNoSess.Env = []string{"PATH=" + shimDir + ":" + realDir + ":/usr/bin:/bin"}
	if out, err := cmdNoSess.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "ARGS:|hi" {
		t.Fatalf("无 HIVETTY_WORKSPACE_ID 应原样透传，实际 err=%v out=%q", err, string(out))
	}
}

func TestPrepareRuntimeShimsSkipsForeignCmuxShims(t *testing.T) {
	tmp := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}
	shimDir := filepath.Join(tmp, "shims")
	cmuxShimDir := filepath.Join(tmp, ".cmuxterm", "cmux-cli-shims", "TESTUUID")
	realDir := filepath.Join(tmp, "real")
	for _, d := range []string{cmuxShimDir, realDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 在 cmux shim 目录放置会直接失败退出的假 shim，验证 Hivetty shim 会跳过它们
	for _, bin := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(cmuxShimDir, bin), []byte("#!/bin/sh\nexit 99\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf 'CMUX=%s|ARGS:' \"${CMUX_SURFACE_ID:-}\"\nfor a in \"$@\"; do printf '|%s' \"$a\"; done\nprintf '\\n'\n"
		if err := os.WriteFile(filepath.Join(realDir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	hookBin := filepath.Join(tmp, "hivetty")
	if _, err := PrepareRuntimeShims(shimDir, hookBin); err != nil {
		t.Fatal(err)
	}

	run := func(bin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(shimDir, bin), args...)
		cmd.Env = []string{
			"PATH=" + shimDir + ":" + cmuxShimDir + ":" + realDir + ":/usr/bin:/bin",
			"HIVETTY_WORKSPACE_ID=ws-test",
			"HIVETTY_ADDR=127.0.0.1:18082",
			"CMUX_SURFACE_ID=stale-surface",
			"CMUX_CLAUDE_WRAPPER_SHIM=" + filepath.Join(cmuxShimDir, "claude"),
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("执行 %s 失败: %v (%s)", bin, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	settingsPath := filepath.Join(shimDir, "claude-hooks.json")
	if got := run("claude", "hello"); got != "CMUX=|ARGS:|--settings|"+settingsPath+"|hello" {
		t.Fatalf("claude shim 应跳过 cmux shim 并清除 CMUX_SURFACE_ID，实际 %q", got)
	}
	wantNotify := `-c|notify=["` + hookBin + `","hook","codex"]`
	if got := run("codex", "fix"); got != "CMUX=|ARGS:|"+wantNotify+"|fix" {
		t.Fatalf("codex shim 应跳过 cmux shim 并清除 CMUX_SURFACE_ID，实际 %q", got)
	}
}
