package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// codexFake 是假 codex 对启动前每个问题的回答（shell 语句）；空的用默认值。
type codexFake struct {
	version  string // --version，默认是够新的版本
	noAgents bool   // 像 0.136.0 那样，带着 agents.enabled 就起不来
	features string
	servers  string // 按现在的信任状态列出的 MCP
	trusted  string // 当作已信任时列出的 MCP，默认和 servers 一样
	sandbox  string // 自检
	help     string
}

// script 生成假 codex。自检和「当作已信任」两次调用的参数记在脚本旁边。
func (f codexFake) script() string {
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	servers := or(f.servers, "echo '[]'")
	refuse := ""
	if f.noAgents {
		refuse = `case "$*" in *agents.enabled*) echo "invalid type: boolean, expected struct AgentRoleToml" >&2; exit 1 ;; esac`
	}
	return `#!/bin/sh
` + refuse + `
case "$*" in
  --version) ` + or(f.version, "echo 'codex-cli 0.179.0'") + ` ;;
  *"features list") ` + or(f.features, "echo 'apps stable true'") + ` ;;
  *"-c projects="*"mcp list --json") printf '%s\n' "$@" > "$0.trusted"; ` + or(f.trusted, servers) + ` ;;
  *"mcp list --json") ` + servers + ` ;;
  *" sandbox -- "*) printf '%s\n' "$@" > "$0.sandbox"; ` + or(f.sandbox, "echo ok") + ` ;;
  --help) ` + or(f.help, `echo "      --no-daemon   Run without the shared daemon"`) + ` ;;
  *) echo real ;;
esac
`
}

// fakeCodex 假装是 codex，测试里绝不运行用户真的 Codex。
func fakeCodex(t *testing.T, f codexFake) Agent {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "codex")
	writeExecutableScript(t, bin, f.script())
	return Agent{Name: "codex", Bin: bin}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// resolvedTempDir 返回解开了软链接的临时目录（macOS 的临时目录本身在软链接下面）。
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

const reviewWrapper = `PATH="${HIVETTY_BIN_DIR:+$HIVETTY_BIN_DIR:}$0:$PATH"; export PATH; exec "$@"`

var reviewProfile = regexp.MustCompile(`^default_permissions="(hivetty_review_[0-9a-f]{8})"$`)

// profileName 从启动参数里取出权限配置的名字。
func profileName(t *testing.T, argv []string) string {
	t.Helper()
	for _, a := range argv {
		if m := reviewProfile.FindStringSubmatch(a); m != nil {
			return m[1]
		}
	}
	t.Fatalf("没有权限配置: %q", argv)
	return ""
}

func TestReviewerCommandIsReadOnly(t *testing.T) {
	claude := filepath.Join(t.TempDir(), "claude")
	writeExecutableScript(t, claude, "#!/bin/sh\n")
	dir := t.TempDir()

	got, err := reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "", "请审查")
	want := []string{"/bin/sh", "-c", reviewWrapper, filepath.Dir(claude), claude, "--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", "/cache/r1", "--", "请审查"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 首次启动:\n%q\n%q %v", got, want, err)
	}
	got, err = reviewerCommand(Agent{Name: "claude", Bin: claude}, dir, "/cache/r1", "sess-1", "")
	want = append(want[:len(want)-2:len(want)-2], "--resume", "sess-1")
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Claude 续接:\n%q\n%q %v", got, want, err)
	}

	codex := fakeCodex(t, codexFake{
		features: `printf 'apps  stable  true\nmulti_agent  under development  false\n'`,
		servers:  `[ "$1 $2 $3 $4 $5 $6" = "-c agents.enabled=false --disable apps --disable multi_agent" ] && echo '[{"name":"github","enabled":true},{"name":"old","enabled":false}]'`,
		trusted:  `echo '[{"name":"github","enabled":true},{"name":"old","enabled":false}]'`,
	})
	patchDir := resolvedTempDir(t)
	got, err = reviewerCommand(codex, dir, patchDir, "thread-1", "请审查")
	if err != nil {
		t.Fatal(err)
	}
	name := profileName(t, got)
	args := []string{"--ask-for-approval", "never", "-c", "check_for_update_on_startup=false",
		"-c", `default_permissions="` + name + `"`,
		"-c", "permissions." + name + `.filesystem={":root"="read","` + filepath.Join(patchDir, "sealed") + `"="deny"}`,
		"-c", "agents.enabled=false", "--disable", "apps", "--disable", "multi_agent", "-c", "mcp_servers.github.enabled=false", "--no-daemon"}
	want = append(append([]string{"/bin/sh", "-c", reviewWrapper, filepath.Dir(codex.Bin), codex.Bin}, args...), "resume", "thread-1", "请审查")
	if !slices.Equal(got, want) {
		t.Errorf("Codex 续接（没有的功能不能写，关着的 MCP 不用管）:\n%q\n%q", got, want)
	}
	if slices.Contains(got, "--sandbox") {
		t.Error("--sandbox 会盖掉权限配置")
	}
	// 自检用的就是审查方拿到的这组参数。
	checked := readLines(t, codex.Bin+".sandbox")
	if i := slices.Index(checked, "sandbox"); i < 0 || !slices.Equal(checked[:i], args) {
		t.Errorf("自检的参数不一样:\n%q\n%q", checked, args)
	}
	// 「当作已信任」只用来查列表。
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	override := `projects={"` + resolved + `"={trust_level="trusted"}}`
	if trusted := readLines(t, codex.Bin+".trusted"); !slices.Contains(trusted, override) || !slices.Contains(trusted, "agents.enabled=false") {
		t.Errorf("应带上 %s 和 agents.enabled=false: %q", override, trusted)
	}
	if slices.ContainsFunc(got, func(a string) bool { return strings.HasPrefix(a, "projects=") }) {
		t.Error("不能替用户信任目录")
	}
	if st, err := os.Stat(filepath.Join(patchDir, "sealed")); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o700 {
		t.Errorf("sealed 只有自己能进: %v", st.Mode())
	}
	if entries, err := os.ReadDir(patchDir); err != nil || len(entries) != 1 {
		t.Errorf("自检的文件应删掉: %v %v", entries, err)
	}
	again, err := reviewerCommand(codex, dir, patchDir, "thread-1", "")
	if err != nil || profileName(t, again) == name {
		t.Errorf("每次启动要换一个名字: %q %v", again, err)
	}
}

// 不能保证只读时宁可不启动。
func TestReviewerRefusesWhenUnsure(t *testing.T) {
	const (
		noFeatures = "这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级"
		noMCP      = "查不到 Codex 配置了哪些 MCP 工具，不能保证只读"
		noReadOnly = "这个版本的 Codex 不能保证只读，请先升级"
		untrusted  = "这个仓库自带 Codex 的 MCP 配置，但 Codex 还没有信任这个目录。先在这里打开一次 Codex 并选择信任，再开始审查"
	)
	missing := filepath.Join(t.TempDir(), "codex")
	for name, c := range map[string]struct {
		ag   Agent
		fake codexFake
		want string
	}{
		"版本太旧":          {fake: codexFake{version: "echo 'codex-cli 0.135.0'"}, want: noReadOnly},
		"0.136.0 的预发布版": {fake: codexFake{version: "echo 'codex-cli 0.136.0-alpha.2'"}, want: noReadOnly},
		"查不到版本":         {fake: codexFake{version: "echo 'codex-cli 0.179.0'; exit 1"}, want: noReadOnly},
		"看不懂版本":         {fake: codexFake{version: "echo 'codex-cli'"}, want: noReadOnly},
		"查不到功能":         {fake: codexFake{features: "exit 1"}, want: noFeatures},
		"功能列表是空的":       {fake: codexFake{features: "true"}, want: noFeatures},
		"看不懂功能列表":       {fake: codexFake{features: "echo 'Unknown command: features'"}, want: noFeatures},
		"查不到启动参数":       {fake: codexFake{help: "exit 9"}, want: noFeatures},
		"查不到 MCP":       {fake: codexFake{servers: "exit 1"}, want: noMCP},
		"看不懂 MCP 列表":    {fake: codexFake{servers: "echo 'no servers'"}, want: noMCP},
		"MCP 列表是 null":  {fake: codexFake{servers: "echo null"}, want: noMCP},
		"查不到信任后的 MCP":   {fake: codexFake{trusted: "exit 1"}, want: noMCP},
		"关不掉的 MCP":      {fake: codexFake{servers: `echo '[{"name":"my.server","enabled":true}]'`}, want: `关不掉 Codex 的 MCP 工具 "my.server"，不能保证只读`},
		"仓库自带的 MCP":     {fake: codexFake{trusted: `echo '[{"name":"proj","enabled":true}]'`}, want: untrusted},
		"自检失败":          {fake: codexFake{sandbox: "echo ok; exit 1"}, want: noReadOnly},
		"自检输出不对":        {fake: codexFake{sandbox: "echo ok; echo WROTE"}, want: noReadOnly},
		"自检写成了文件":       {fake: codexFake{sandbox: `eval "w=\${$#}"; : > "$w"; exit 1`}, want: noReadOnly},
		"没有安装":          {ag: Agent{Name: "codex", Bin: missing}, want: "没有安装 " + reviewAgentTitle("codex")},
		"不支持的 Agent":    {ag: Agent{Name: "opencode", Bin: "/bin/sh"}, want: "审查方只支持 Claude Code 和 Codex"},
	} {
		if c.ag.Name == "" {
			c.ag = fakeCodex(t, c.fake)
		}
		patchDir := t.TempDir()
		cmd, err := reviewerCommand(c.ag, t.TempDir(), patchDir, "", "请审查")
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: 应该因为「%s」拒绝启动，得到 %q %v", name, c.want, cmd, err)
		}
		if left, _ := filepath.Glob(filepath.Join(patchDir, "probe-*")); len(left) > 0 {
			t.Errorf("%s: 自检的文件没删: %q", name, left)
		}
	}
}

// 从 0.136.0 起允许规则才不能跳过沙箱。它不认 agents.enabled，靠 --disable multi_agent 关掉子 agent。
func TestReviewerAcceptsOldestSafeCodex(t *testing.T) {
	codex := fakeCodex(t, codexFake{version: "echo 'codex-cli 0.136.0'", noAgents: true, features: "echo 'multi_agent stable true'"})
	got, err := reviewerCommand(codex, t.TempDir(), t.TempDir(), "", "请审查")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(got, "multi_agent"); i < 1 || got[i-1] != "--disable" || slices.Contains(got, "agents.enabled=false") {
		t.Errorf("只该有 --disable multi_agent: %q", got)
	}
}

// 放不下不许读的目录，就保证不了只读。
func TestReviewerNeedsSealedDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, "x")
	for _, patchDir := range []string{file, "relative"} {
		cmd, err := reviewerCommand(fakeCodex(t, codexFake{}), t.TempDir(), patchDir, "", "请审查")
		if err == nil || !strings.HasPrefix(err.Error(), "准备审查用的目录失败: ") {
			t.Errorf("%q: %q %v", patchDir, cmd, err)
		}
	}
}

// 审完的循环没有 patch 目录了，Codex 审查方照样要能只读地接回来，用过的临时目录不能留下。
func TestReviewerWithoutPatchDir(t *testing.T) {
	for name, f := range map[string]codexFake{"成功": {}, "自检不过": {sandbox: "exit 1"}} {
		tmp := resolvedTempDir(t)
		codex := fakeCodex(t, f)
		dir := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		got, err := reviewerCommand(codex, dir, "", "thread-r", "")
		if name == "成功" {
			if err != nil || !slices.ContainsFunc(got, func(a string) bool {
				return strings.Contains(a, `"`+tmp+"/") && strings.HasSuffix(a, `/sealed"="deny"}`)
			}) {
				t.Errorf("%s: %q %v", name, got, err)
			}
		} else if err == nil {
			t.Errorf("%s: 应当报错: %q", name, got)
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Errorf("%s: 临时目录没有删掉: %v %v", name, left, err)
		}
	}
}

func TestReviewerDisablesMCPFromEitherList(t *testing.T) {
	for name, f := range map[string]codexFake{
		// 没说是不是开着的按开着处理。
		"没有 enabled": {servers: `echo '[{"name":"github"}]'`},
		"两次都有":       {servers: `echo '[{"name":"github","enabled":true}]'`},
		// 仓库配置关掉了用户的 MCP，但没信任时它照样开着。
		"信任后是关的": {servers: `echo '[{"name":"github","enabled":true}]'`, trusted: `echo '[{"name":"github","enabled":false}]'`},
		"信任后才开":  {servers: `echo '[{"name":"github","enabled":false}]'`, trusted: `echo '[{"name":"github","enabled":true}]'`},
	} {
		got, err := reviewerCommand(fakeCodex(t, f), t.TempDir(), t.TempDir(), "", "请审查")
		n := 0
		for _, a := range got {
			if a == "mcp_servers.github.enabled=false" {
				n++
			}
		}
		if err != nil || n != 1 {
			t.Errorf("%s: 应关掉一次: %q %v", name, got, err)
		}
	}
}

// 装在 PATH 以外的 Agent 也要能启动；终端里有 shim 时仍然先走 shim。
func TestReviewerWrapperFindsAgent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	bin := filepath.Join(home, ".local", "bin")
	shims := t.TempDir()
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutableScript(t, filepath.Join(bin, "codex"), codexFake{}.script())
	writeExecutableScript(t, filepath.Join(bin, "claude"), "#!/bin/sh\necho real\n")
	for _, name := range reviewAgents {
		writeExecutableScript(t, filepath.Join(shims, name), "#!/bin/sh\necho shim\n")
		argv, err := reviewerCommand(Agent{Name: name, Bin: name}, t.TempDir(), t.TempDir(), "", "请审查")
		if err != nil {
			t.Fatal(err)
		}
		for want, shimDir := range map[string]string{"real": "", "shim": shims} {
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HIVETTY_BIN_DIR=" + shimDir}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != want+"\n" {
				t.Errorf("%s 应运行 %s: %q %v", name, want, out, err)
			}
		}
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
	if st, err := os.Stat(p); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o600 {
		t.Errorf("只有自己能读: %v", st.Mode())
	}
}
