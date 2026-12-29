package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCodex 假装是 codex，只回答启动审查前要问的几件事。
func fakeCodex(t *testing.T, features, servers string) Agent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "codex")
	writeExecutableScript(t, bin, `#!/bin/sh
case "$*" in
  "features list") `+features+` ;;
  *"mcp list --json") `+servers+` ;;
  --help) echo "      --no-daemon   Run without the shared daemon" ;;
  *) exit 9 ;;
esac
`)
	return Agent{Name: "codex", Bin: bin}
}

func TestReviewerCommandIsReadOnly(t *testing.T) {
	claude := filepath.Join(t.TempDir(), "claude")
	writeExecutableScript(t, claude, "#!/bin/sh\n")
	dir := t.TempDir()

	got, err := reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "", "请审查")
	want := []string{"/bin/sh", "-c", `exec "$@"`, "_", claude, "--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", "/cache/r1", "--", "请审查"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 首次启动:\n%q\n%q %v", got, want, err)
	}
	got, err = reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "sess-1", "")
	want = append(want[:len(want)-2:len(want)-2], "--resume", "sess-1")
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 续接:\n%q\n%q %v", got, want, err)
	}

	codex := fakeCodex(t, `printf 'apps  stable  true\nmulti_agent  under development  false\n'`,
		`[ "$1 $2 $3 $4" = "--disable apps --disable multi_agent" ] && echo '[{"name":"github","enabled":true},{"name":"old","enabled":false}]'`)
	got, err = reviewerCommand(codex, dir, "/cache/r1", "thread-1", "请审查")
	want = []string{"/bin/sh", "-c", `exec "$@"`, "_", codex.Bin, "--sandbox", "read-only", "--ask-for-approval", "never", "-c", "check_for_update_on_startup=false",
		"--disable", "apps", "--disable", "multi_agent", "-c", "mcp_servers.github.enabled=false", "--no-daemon", "resume", "thread-1", "请审查"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Codex 续接（没有的功能不能写，关着的 MCP 不用管）:\n%q\n%q %v", got, want, err)
	}
}

// 不能保证只读时宁可不启动。
func TestReviewerRefusesWhenUnsure(t *testing.T) {
	features := `echo 'apps stable true'`
	noHelp := fakeCodex(t, features, "echo '[]'")
	writeExecutableScript(t, noHelp.Bin, "#!/bin/sh\ncase \"$*\" in\n  \"features list\") "+features+" ;;\n  *\"mcp list --json\") echo '[]' ;;\n  *) exit 9 ;;\nesac\n")
	for name, ag := range map[string]Agent{
		"查不到功能":        fakeCodex(t, "exit 1", "echo '[]'"),
		"功能列表是空的":      fakeCodex(t, "true", "echo '[]'"),
		"看不懂功能列表":      fakeCodex(t, "echo 'Unknown command: features'", "echo '[]'"),
		"MCP 列表是 null": fakeCodex(t, features, "echo null"),
		"查不到启动参数":      noHelp,
		"查不到 MCP":      fakeCodex(t, features, "exit 1"),
		"看不懂 MCP 列表":   fakeCodex(t, features, "echo 'no servers'"),
		"关不掉的 MCP":     fakeCodex(t, features, `echo '[{"name":"my.server","enabled":true}]'`),
		"没有安装":         {Name: "codex", Bin: filepath.Join(t.TempDir(), "codex")},
		"不支持的 Agent":   {Name: "opencode", Bin: "/bin/sh"},
	} {
		if cmd, err := reviewerCommand(ag, t.TempDir(), "/cache/r1", "", "请审查"); err == nil {
			t.Errorf("%s: 应该拒绝启动，得到 %q", name, cmd)
		}
	}
}

// 没说是不是开着的 MCP 按开着处理。
func TestReviewerDisablesMCPWithoutEnabledField(t *testing.T) {
	codex := fakeCodex(t, `echo 'apps stable true'`, `echo '[{"name":"github"}]'`)
	got, err := reviewerCommand(codex, t.TempDir(), "/cache/r1", "", "请审查")
	if err != nil || !slices.Contains(got, "mcp_servers.github.enabled=false") {
		t.Errorf("%q %v", got, err)
	}
}

func reviewWorkspace(t *testing.T, repo, agent string, extra ...Agent) (*WorkspaceManager, *Workspace) {
	t.Helper()
	m := newWorkspaceTestManager(t, repo, extra...)
	w, err := m.Create(CreateWorkspaceRequest{Name: "review", Agent: agent, Kind: WorkspaceKindLocal, Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	return m, w
}

func TestReviewPatchCoversCommitsAndUntracked(t *testing.T) {
	repo := newGitRepoForSessions(t)
	_, w := reviewWorkspace(t, repo, "cat")
	dir, base, err := w.reviewScope()
	if err != nil {
		t.Fatal(err)
	}
	if patch, _, err := collectReviewPatch(dir, base); err != nil || patch != "" {
		t.Fatalf("没有改动时应为空: %q %v", patch, err)
	}
	// 作者直接提交在主分支上，又留了没提交的和没跟踪的。
	writeFile(t, filepath.Join(repo, "committed.txt"), "已提交\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "author")
	writeFile(t, filepath.Join(repo, "README.md"), "# 改过\n")
	writeFile(t, filepath.Join(repo, "新文件.txt"), "没跟踪\n")
	writeFile(t, filepath.Join(repo, "big.log"), strings.Repeat("x", maxReviewFile+1))
	patch, before, err := collectReviewPatch(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+已提交", "+# 改过", "+++ b/新文件.txt", "+没跟踪", "Binary files /dev/null and b/big.log differ"} {
		if !strings.Contains(patch, want) {
			t.Errorf("patch 里没有 %q:\n%.400s", want, patch)
		}
	}
	if _, again, _ := collectReviewPatch(dir, base); again != before {
		t.Error("没改过，指纹不该变")
	}
	writeFile(t, filepath.Join(repo, "data.bin"), "\x00一")
	_, withBin, _ := collectReviewPatch(dir, base)
	writeFile(t, filepath.Join(repo, "data.bin"), "\x00二")
	if _, now, _ := collectReviewPatch(dir, base); withBin == before || now == withBin {
		t.Error("二进制文件的内容变了，指纹也要变")
	}
}

func TestReviewScope(t *testing.T) {
	repo := newGitRepoForSessions(t)
	start := strings.TrimSpace(gitCmd(t, repo, "rev-parse", "HEAD"))
	gitCmd(t, repo, "checkout", "-b", "feat")
	writeFile(t, filepath.Join(repo, "a.txt"), "a\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "a")
	_, w := reviewWorkspace(t, repo, "cat")
	if _, base, err := w.reviewScope(); err != nil || base != start {
		t.Errorf("应从和主分支分开的地方算起: %q %v，应为 %q", base, err, start)
	}
	empty := t.TempDir()
	gitCmd(t, empty, "init", "-b", "main")
	for name, dir := range map[string]string{"不是仓库": t.TempDir(), "没有提交": empty} {
		_, w := reviewWorkspace(t, dir, "cat")
		if _, _, err := w.reviewScope(); err == nil {
			t.Errorf("%s: 应该报错", name)
		}
	}
}

func TestWriteReviewPatch(t *testing.T) {
	id := NewTaskID("review")
	defer os.RemoveAll(reviewDir(id))
	p, err := writeReviewPatch(id, 2, "diff")
	if err != nil || filepath.Base(p) != "round-2.patch" || filepath.Dir(p) != reviewDir(id) {
		t.Fatalf("%q %v", p, err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("只有自己能读: %v %v", st.Mode(), err)
	}
}
