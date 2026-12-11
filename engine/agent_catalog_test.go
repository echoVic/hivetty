package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMainstreamAgentCatalogValidity(t *testing.T) {
	cat := MainstreamAgentCatalog()
	if len(cat) < 15 {
		t.Fatalf("期望至少内置 15 个主流 agent，实际 %d", len(cat))
	}
	seenName := map[string]bool{}
	seenBin := map[string]bool{}
	for _, entry := range cat {
		if entry.Name == "" || entry.DisplayName == "" || entry.Bin == "" || entry.InstallCmd == "" {
			t.Fatalf("目录项存在空字段: %+v", entry)
		}
		if seenName[entry.Name] {
			t.Fatalf("重复的 agent name: %q", entry.Name)
		}
		if seenBin[entry.Bin] {
			t.Fatalf("重复的 agent bin: %q", entry.Bin)
		}
		seenName[entry.Name] = true
		seenBin[entry.Bin] = true
	}
}

func TestResolveAgentBinarySkipsShimsAndBrokenLinks(t *testing.T) {
	tmp := t.TempDir()
	cmuxShimDir := filepath.Join(tmp, ".cmuxterm", "cmux-cli-shims", "abc")
	hivettyShimDir := filepath.Join(tmp, "Caches", "hivetty", "shims")
	realDir := filepath.Join(tmp, "real-bin")
	for _, d := range []string{cmuxShimDir, hivettyShimDir, realDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fakeTool := "hivetty-test-agent-bin"
	if err := os.WriteFile(filepath.Join(cmuxShimDir, fakeTool), []byte("#!/bin/sh\necho Unavailable\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hivettyShimDir, fakeTool), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 同名坏符号链接也应被忽略
	_ = os.Symlink(filepath.Join(tmp, "nonexistent"), filepath.Join(realDir, "broken-agent"))

	t.Setenv("PATH", cmuxShimDir+string(os.PathListSeparator)+hivettyShimDir+string(os.PathListSeparator)+realDir)
	t.Setenv("HOME", tmp)

	if p, ok := ResolveAgentBinary(fakeTool); ok {
		t.Fatalf("不应将 shim 目录下的二进制识别为已安装: %q", p)
	}
	if p, ok := ResolveAgentBinary("broken-agent"); ok {
		t.Fatalf("不应将失效符号链接识别为已安装: %q", p)
	}

	realBin := filepath.Join(realDir, fakeTool)
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\necho 1.2.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := ResolveAgentBinary(fakeTool)
	if !ok || got != realBin {
		t.Fatalf("应定位真实二进制 %q，实际 got=%q ok=%v", realBin, got, ok)
	}
}

func TestParseAgentVersion(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"2.1.332 (Claude Code)", "2.1.332"},
		{"codex-cli 0.172.0", "0.172.0"},
		{"codex-cli v0.172.0-alpha.4+darwin.arm64", "0.172.0-alpha.4+darwin.arm64"},
		{"0.71.1", "0.71.1"},
		{"grok 1.0.92 (b06756fd6256)", "1.0.92"},
		{"Configured agent is unavailable. Install it or check the command configuration.", ""},
		{"Error: hermes not found in PATH", ""},
		{"Unable to start the configured agent.", ""},
	}
	for _, tc := range cases {
		if got := ParseAgentVersion(tc.raw); got != tc.want {
			t.Errorf("ParseAgentVersion(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestWorkspaceManagerRescanAgents(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	tmp := t.TempDir()
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+filepath.Dir(gitBin))
	t.Setenv("HOME", tmp)

	orch, err := New(filepath.Join(tmp, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	wm := NewWorkspaceManager(orch, DefaultAgents(""))
	t.Cleanup(wm.CloseAll)

	for _, a := range wm.Agents() {
		if a.Name == "gemini" {
			t.Fatalf("安装前不应发现 gemini: %+v", a)
		}
	}

	if err := os.WriteFile(filepath.Join(tmp, "gemini"), []byte("#!/bin/sh\necho 0.71.1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rescanned := wm.RescanAgents()
	var found bool
	for _, a := range rescanned {
		if a.Name == "gemini" && a.Available {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("RescanAgents 应在安装后动态发现 gemini: %+v", rescanned)
	}
}
