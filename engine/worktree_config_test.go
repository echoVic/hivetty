package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadWorktreeHookConfigMergeAndFlat(t *testing.T) {
	root := t.TempDir()

	// 1. 配置文件不存在时返回 (nil, nil)
	cfg, err := LoadWorktreeHookConfig(root)
	if err != nil || cfg != nil {
		t.Fatalf("无配置时期望 (nil, nil)，实际 cfg=%+v err=%v", cfg, err)
	}

	// 2. 同时存在 .hivetty.json（嵌套）与 .hivetty.local.json（扁平）时按顺序合并并去重
	mainJSON := `{"worktree":{"symlink":[".env",".env.local"],"copy":[".vscode/settings.json"],"setup":["echo step1"]}}`
	localJSON := `{"symlink":[".env.local",".secret"],"copy":[".vscode/settings.json","local-dir"],"setup":["echo step2"]}`
	if err := os.WriteFile(filepath.Join(root, ".hivetty.json"), []byte(mainJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hivetty.local.json"), []byte(localJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadWorktreeHookConfig(root)
	if err != nil || cfg == nil {
		t.Fatalf("LoadWorktreeHookConfig 失败: cfg=%+v err=%v", cfg, err)
	}
	if got := strings.Join(cfg.Symlink, ","); got != ".env,.env.local,.secret" {
		t.Fatalf("Symlink 合并去重异常: %q", got)
	}
	if got := strings.Join(cfg.Copy, ","); got != ".vscode/settings.json,local-dir" {
		t.Fatalf("Copy 合并去重异常: %q", got)
	}
	if got := strings.Join(cfg.Setup, "|"); got != "echo step1|echo step2" {
		t.Fatalf("Setup 合并异常: %q", got)
	}

	// 3. 无效 JSON 应返回明确错误
	if err := os.WriteFile(filepath.Join(root, ".hivetty.local.json"), []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorktreeHookConfig(root); err == nil {
		t.Fatal("无效 JSON 应返回 error")
	}
}

func TestApplyWorktreeFilesSymlinkCopyAndSafety(t *testing.T) {
	repo := t.TempDir()
	wt := t.TempDir()

	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("API_KEY=123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "config", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "config", "sub", "app.yaml"), []byte("port: 8080\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// worktree 里已有 tracked.env，绝不能被覆盖
	if err := os.WriteFile(filepath.Join(repo, "tracked.env"), []byte("FROM_REPO"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "tracked.env"), []byte("KEEP_TRACKED"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &WorktreeHookConfig{
		Symlink: []string{".env", "tracked.env", "missing.env", "../escape", "/etc/passwd"},
		Copy:    []string{"config", "tracked.env", "../../bad"},
	}
	applied, warnings := ApplyWorktreeFiles(repo, wt, cfg)
	if applied != 2 {
		t.Fatalf("期望应用 2 项（.env symlink + config copy），实际 %d (warnings=%v)", applied, warnings)
	}
	if len(warnings) != 3 {
		t.Fatalf("期望拦截 3 个越权/非法路径警告，实际 %d: %v", len(warnings), warnings)
	}

	linkDst, err := os.Readlink(filepath.Join(wt, ".env"))
	if err != nil || linkDst != filepath.Join(repo, ".env") {
		t.Fatalf(".env symlink 异常: target=%q err=%v", linkDst, err)
	}
	copied, err := os.ReadFile(filepath.Join(wt, "config", "sub", "app.yaml"))
	if err != nil || string(copied) != "port: 8080\n" {
		t.Fatalf("目录 copy 异常: content=%q err=%v", copied, err)
	}
	tracked, _ := os.ReadFile(filepath.Join(wt, "tracked.env"))
	if string(tracked) != "KEEP_TRACKED" {
		t.Fatalf("worktree 已有文件不应被覆盖，实际 %q", tracked)
	}
}

func TestWorkspaceCreateRunsWorktreeHooks(t *testing.T) {
	repo := newGitRepoForSessions(t)

	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("TOKEN=abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".env.local"), []byte("LOCAL=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 成功 case：.hivetty.json 中同时含 symlink / copy / setup
	cfgJSON := `{"worktree":{"symlink":[".env"],"copy":[".env.local"],"setup":["printf '%s|%s' \"$HIVETTY_REPO_ROOT\" \"$HIVETTY_WORKTREE_DIR\" > .setup_done"]}}`
	if err := os.WriteFile(filepath.Join(repo, ".hivetty.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	orch, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	agents := []Agent{{Name: "sh", Bin: "sh", Desc: "shell"}}
	wm := NewWorkspaceManager(orch, agents)
	defer wm.CloseAll()

	ws, err := wm.Create(CreateWorkspaceRequest{
		Name:   "hook-ok",
		Kind:   WorkspaceKindWorktree,
		Branch: "feat/hook-ok",
		Agent:  "sh",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// symlink 与 copy 必须在 Create 返回时已就绪
	if _, err := os.Readlink(filepath.Join(ws.Dir, ".env")); err != nil {
		t.Fatalf("Create 返回后 .env 软链应已就绪: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(ws.Dir, ".env.local")); err != nil || string(got) != "LOCAL=1\n" {
		t.Fatalf("Create 返回后 .env.local 复制应已就绪: got=%q err=%v", got, err)
	}

	// setup 异步执行完成后应写出标记文件并清理 status_text
	deadline := time.Now().Add(4 * time.Second)
	var marker []byte
	for time.Now().Before(deadline) {
		marker, err = os.ReadFile(filepath.Join(ws.Dir, ".setup_done"))
		if err == nil && !strings.HasPrefix(ws.Info().StatusText, "setup (") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	wantRepo := ws.RepoRoot
	if wantRepo == "" {
		if r, err := filepath.EvalSymlinks(repo); err == nil {
			wantRepo = r
		} else {
			wantRepo = repo
		}
	}
	wantMarker := wantRepo + "|" + ws.Dir
	if string(marker) != wantMarker {
		t.Fatalf("setup 产物内容 = %q, want %q", marker, wantMarker)
	}
	if st := ws.Info().StatusText; st != "" {
		t.Fatalf("setup 成功后 status_text 应清空，实际 %q", st)
	}

	// 失败 case：setup 返回非 0 退出码应产生错误通知与 setup failed 状态
	if err := os.WriteFile(filepath.Join(repo, ".hivetty.json"), []byte(`{"setup":["echo boom >&2; exit 2"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wsFail, err := wm.Create(CreateWorkspaceRequest{
		Name:   "hook-fail",
		Kind:   WorkspaceKindWorktree,
		Branch: "feat/hook-fail",
		Agent:  "sh",
	})
	if err != nil {
		t.Fatalf("Create fail case: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		info := wsFail.Info()
		if info.LastNotify != nil && info.LastNotify.Title == "Worktree setup 失败" {
			if !strings.Contains(info.LastNotify.Body, "boom") {
				t.Fatalf("setup 失败通知应包含命令输出 boom，实际 %q", info.LastNotify.Body)
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("setup 失败超时未收到 Worktree setup 失败 通知，info=%+v", wsFail.Info())
}
