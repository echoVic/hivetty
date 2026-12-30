package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ── 只读的审查方 ──
//
// 只读靠启动参数保证，不靠提示词。查不清楚能不能做到只读时就不启动。
// 审查方看的改动由 daemon 导出成 patch 文件，放在缓存目录，不放进仓库。

// reviewAgents 是能写也能审的 Agent：只有它们的 hook 会带回完整的回复。
var reviewAgents = []string{"claude", "codex"}

// claudeReviewArgs 让它能读仓库和 patchDir（空表示没有）。只留三个读文件的工具，不加载 MCP，要确认的一律拒绝。
// 不放开 Bash：git diff --output= 就能写文件，用户自己的设置也可能放行了更多命令。
func claudeReviewArgs(patchDir string) []string {
	args := []string{"--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config"}
	if patchDir != "" {
		args = append(args, "--add-dir", patchDir)
	}
	return args
}

// codexToolFeatures 是会带来额外工具、又不受沙箱管的功能，审查时关掉。
var codexToolFeatures = []string{"plugins", "apps", "multi_agent"}

// codexMinReviewVersion 起，有不许读的路径时，允许规则才不能让命令跳过沙箱。
const codexMinReviewVersion = "0.136.0"

// codexServerName 是能写进 -c mcp_servers.<名字>.enabled 的名字；带点或空格的写不进去。
var codexServerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// codexReviewArgs 返回让 Codex 只读的启动参数；patchDir 是解开软链接的目录，里面已经有 sealed。
//
// 不用 --sandbox read-only：~/.codex/rules 里允许过的命令会跳过它，照样能写文件、能联网。
// 只要权限配置里有一处不许读，Codex 就不会让任何命令跳过沙箱，所以故意不许读一个没人要用的目录。
// 也不能同时传 --sandbox，它会盖掉权限配置。配置的名字每次随机：受信任仓库的 .codex/config.toml
// 会合并进同名配置，可能往里加可写目录。
//
// 挡住允许规则这一点从 0.136.0 才有：更早的版本先看允许规则，而 codex sandbox 不走那段代码，
// 自检照样通过。所以版本号管允许规则，自检管权限配置，两样都要。
//
// 沙箱管不到 MCP 工具，所以问清楚配了哪些，逐个关掉。
// 不认识的功能名会让 Codex 起不来，所以先问它有哪些。
//
// 子 agent 要两样一起关：新版本用现在的模型时，--disable multi_agent 关不掉它，要靠 agents.enabled=false；
// 0.136.0 不认这个设置，带着它就起不来，只能靠 --disable multi_agent。所以先带着它问，问不成再不带。
func codexReviewArgs(bin, dir, patchDir string) ([]string, error) {
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		cmd.WaitDelay = time.Second // 超时后不等还占着输出的子进程
		return cmd.Output()
	}
	noReadOnly := errors.New("这个版本的 Codex 不能保证只读，请先升级")
	out, err := run("--version")
	version, ok := parseAgentUpdateVersion(ParseAgentVersion(string(out)))
	oldest, _ := parseAgentUpdateVersion(codexMinReviewVersion)
	if err != nil || !ok || version.compare(oldest) < 0 {
		return nil, noReadOnly
	}
	noFeatures := errors.New("这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级")
	off := []string{"-c", "agents.enabled=false"}
	features, err := run(append(slices.Clone(off), "features", "list")...)
	if err != nil {
		off = nil
		features, err = run("features", "list")
	}
	if err != nil {
		return nil, noFeatures
	}
	// 每行是「名字 阶段 true/false」；一行都认不出来，就不知道该关哪些。
	known := map[string]bool{}
	for _, line := range strings.Split(string(features), "\n") {
		if f := strings.Fields(line); len(f) > 1 && (f[len(f)-1] == "true" || f[len(f)-1] == "false") {
			known[f[0]] = true
		}
	}
	if len(known) == 0 {
		return nil, noFeatures
	}
	for _, name := range codexToolFeatures {
		if known[name] {
			off = append(off, "--disable", name)
		}
	}
	disable, err := codexMCPToDisable(run, dir, off)
	if err != nil {
		return nil, err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	profile := "hivetty_review_" + hex.EncodeToString(suffix)
	sealed := filepath.Join(patchDir, "sealed")
	// 有新版本时 Codex 会先停下来问要不要更新，审查就卡在那里了，所以关掉。
	args := []string{"--ask-for-approval", "never", "-c", "check_for_update_on_startup=false",
		"-c", "default_permissions=" + tomlString(profile),
		"-c", "permissions." + profile + `.filesystem={":root"="read",` + tomlString(sealed) + `="deny"}`}
	args = append(args, off...)
	for _, name := range disable {
		args = append(args, "-c", "mcp_servers."+name+".enabled=false")
	}
	// 用独立的进程，不接到共用的后台服务上：hook 要带着这个终端的环境变量回来。
	help, err := run("--help")
	if err != nil {
		return nil, noFeatures
	}
	if strings.Contains(string(help), "--no-daemon") {
		args = append(args, "--no-daemon")
	}
	if !codexStaysReadOnly(run, args, patchDir) {
		return nil, noReadOnly
	}
	return args, nil
}

// codexMCPToDisable 返回要关掉的 MCP 工具。
//
// 没信任的目录，仓库自带的 MCP 不在列表里，用户在审查方里一点信任就会加载，所以按「已信任」再查一次。
// 这个设置只用来查，不传给审查方：我们不替用户信任目录。
func codexMCPToDisable(run func(...string) ([]byte, error), dir string, off []string) ([]string, error) {
	noList := errors.New("查不到 Codex 配置了哪些 MCP 工具，不能保证只读")
	// enabled 列一次，返回开着的工具名和列出来的全部名字。
	enabled := func(extra ...string) (on []string, all map[string]bool, err error) {
		out, err := run(append(append(slices.Clone(off), extra...), "mcp", "list", "--json")...)
		var servers []struct {
			Name    string `json:"name"`
			Enabled *bool  `json:"enabled"` // 没给就按开着处理
		}
		// null 能解析成功，但不是我们认识的列表。
		if err != nil || json.Unmarshal(out, &servers) != nil || servers == nil {
			return nil, nil, noList
		}
		all = map[string]bool{}
		for _, s := range servers {
			all[s.Name] = true
			if s.Enabled == nil || *s.Enabled {
				on = append(on, s.Name)
			}
		}
		return on, all, nil
	}
	now, listed, err := enabled()
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, noList
	}
	// 只有这种写法管用，projects."目录".trust_level 不行。
	trusted, _, err := enabled("-c", "projects={"+tomlString(resolved)+`={trust_level="trusted"}}`)
	if err != nil {
		return nil, err
	}
	for _, name := range trusted {
		// 没加载的工具写 enabled=false 会让 Codex 起不来，只能请用户先信任。
		if !listed[name] {
			return nil, errors.New("这个仓库自带 Codex 的 MCP 配置，但 Codex 还没有信任这个目录。先在这里打开一次 Codex 并选择信任，再开始审查")
		}
	}
	// 两次里有一次开着的就关：仓库配置可能关掉了用户的工具，而没信任时它照样开着。
	names := append(now, trusted...)
	slices.Sort(names)
	names = slices.Compact(names)
	for _, name := range names {
		if !codexServerName.MatchString(name) {
			return nil, fmt.Errorf("关不掉 Codex 的 MCP 工具 %q，不能保证只读", name)
		}
	}
	return names, nil
}

// tomlString 把字符串写成 TOML 的带引号写法，和 JSON 的通用。
func tomlString(s string) string {
	b, _ := json.Marshal(s) // 字符串不会编码失败
	return string(b)
}

// codexReadOnlyCheck 读得了 $1、读不了 $2、建不了 $3 时只输出 ok。
const codexReadOnlyCheck = `cat "$1" >/dev/null 2>&1 || exit 1
if cat "$2" >/dev/null 2>&1; then exit 1; fi
if (: >"$3") 2>/dev/null; then exit 1; fi
echo ok`

// codexStaysReadOnly 用审查方的参数真的跑一条命令，旧版本或意料之外的配置不靠猜。
func codexStaysReadOnly(run func(...string) ([]byte, error), args []string, patchDir string) bool {
	probe, err := os.CreateTemp(patchDir, "probe-*")
	if err != nil {
		return false
	}
	probe.Close()
	written := probe.Name() + ".write"
	defer os.Remove(probe.Name())
	defer os.Remove(written)
	out, err := run(append(slices.Clone(args), "sandbox", "--", "/bin/sh", "-c", codexReadOnlyCheck, "_",
		probe.Name(), filepath.Join(patchDir, "sealed", "check"), written)...)
	return err == nil && string(out) == "ok\n"
}

// sealReviewDir 在 patchDir 里建好不许读的 sealed 目录，返回解开软链接的 patchDir。
func sealReviewDir(patchDir string) (string, error) {
	if !filepath.IsAbs(patchDir) {
		return "", fmt.Errorf("%q 不是绝对路径", patchDir)
	}
	sealed := filepath.Join(patchDir, "sealed")
	if err := os.MkdirAll(sealed, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(sealed, "check"), []byte("check\n"), 0o600); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(patchDir)
}

// reviewerWrapper 把 shim 目录和找到的 Agent 所在目录（$0）放到 PATH 前面：
// 装在 nvm 这类地方的 Agent 不在终端的 PATH 里，不这样就启动不了检查过的那一个。
const reviewerWrapper = `PATH="${HIVETTY_BIN_DIR:+$HIVETTY_BIN_DIR:}$0:$PATH"; export PATH; exec "$@"`

// reviewerCommand 组装审查方的启动命令。sessionID 非空时接回那个会话，prompt 非空时是第一句话。
// patchDir 空表示没有改动要看了（审查已经结束）。
func reviewerCommand(ag Agent, dir, patchDir, sessionID, prompt string) ([]string, error) {
	bin, ok := ResolveAgentBinary(ag.Bin)
	if !ok {
		return nil, fmt.Errorf("没有安装 %s", reviewAgentTitle(ag.Name))
	}
	// 经过 sh 才会用终端里的 PATH 找程序，走到我们的 shim，hook 才接得上。
	// Agent 退出终端就跟着结束，不像主终端那样回到 Shell。
	argv := []string{"/bin/sh", "-c", reviewerWrapper, filepath.Dir(bin), ag.Bin}
	switch ag.Name {
	case "claude":
		argv = append(argv, claudeReviewArgs(patchDir)...)
		if sessionID != "" {
			argv = append(argv, "--resume", sessionID)
		}
		if prompt != "" { // --add-dir 能带好几个值，用 -- 隔开
			argv = append(argv, "--", prompt)
		}
	case "codex":
		// 权限配置总要有一处不许读。没有 patch 目录时借一个临时目录，返回前删掉：用真的
		// Codex 0.177.4 和 0.179.0 确认过，不许读的目录删掉了或从来不存在，审查方仍然只读。
		if patchDir == "" {
			tmp, err := os.MkdirTemp("", "hivetty-review-*")
			if err != nil {
				return nil, fmt.Errorf("准备审查用的目录失败: %w", err)
			}
			defer os.RemoveAll(tmp)
			patchDir = tmp
		}
		resolved, err := sealReviewDir(patchDir)
		if err != nil {
			return nil, fmt.Errorf("准备审查用的目录失败: %w", err)
		}
		args, err := codexReviewArgs(bin, dir, resolved)
		if err != nil {
			return nil, err
		}
		argv = append(argv, args...)
		if sessionID != "" {
			argv = append(argv, "resume", sessionID)
		}
		if prompt != "" {
			argv = append(argv, prompt)
		}
	default:
		return nil, errors.New("审查方只支持 Claude Code 和 Codex")
	}
	return argv, nil
}

// reviewDir 是一个循环导出的 patch 放在哪。
func reviewDir(id string) string {
	base, err := os.UserCacheDir()
	if err != nil || isGoTestProcess() {
		base = os.TempDir()
	}
	return filepath.Join(base, "hivetty", "reviews", id)
}

// reviewScope 定下审查范围：仓库根目录，以及从哪个提交开始。
// 固定成一个提交，作者中途提交、甚至直接提交在主分支上都不会漏。
func (s *Workspace) reviewScope() (dir, base string, err error) {
	cwd, branch := s.diffBase()
	if branch == "" {
		branch = DetectDefaultBranch(cwd)
	}
	if dir, err = gitOutput(cwd, "rev-parse", "--show-toplevel"); err != nil || dir == "" {
		return "", "", errors.New("这里不是 Git 仓库，没有改动可审")
	}
	if base, err = gitOutput(dir, "merge-base", branch, "HEAD"); err == nil && base != "" {
		return dir, base, nil
	}
	if base, err = gitOutput(dir, "rev-parse", "--verify", "HEAD"); err != nil {
		return "", "", errors.New("仓库还没有提交，没法比较改动")
	}
	return dir, base, nil
}

// maxReviewFile 是未跟踪的文件多大就不放进 patch。
const maxReviewFile = 1 << 20

// collectReviewPatch 采集从 base 到当前文件的全部改动，含未跟踪的文件。
// fingerprint 用来判断审查期间代码变没变，没写进 patch 的大文件也算在内。
func collectReviewPatch(dir, base string) (patch, fingerprint string, err error) {
	patch, err = gitOutput(dir, "-c", "core.quotepath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv", base, "--")
	if err != nil {
		return "", "", fmt.Errorf("采集改动失败: %w", err)
	}
	untracked, err := gitOutput(dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", "", fmt.Errorf("采集改动失败: %w", err)
	}
	var b strings.Builder
	sum := sha256.New()
	if patch != "" {
		b.WriteString(patch + "\n")
	}
	for _, p := range strings.Split(untracked, "\x00") {
		if p == "" {
			continue
		}
		full := filepath.Join(dir, p)
		st, err := os.Lstat(full)
		if err != nil {
			continue // 刚被删掉
		}
		var content []byte
		if st.Mode().IsRegular() && st.Size() <= maxReviewFile {
			if content, err = os.ReadFile(full); err != nil {
				continue
			}
			sum.Write(content) // 二进制文件在 patch 里只有名字，内容要单独算进来
		} else {
			content = []byte{0} // 不是普通文件，或者太大：和二进制文件一样只写名字
			fmt.Fprintf(sum, "%d %d", st.Size(), st.ModTime().UnixNano())
		}
		text, _ := formatUntrackedPatch(p, content)
		b.WriteString(text)
	}
	sum.Write([]byte(b.String()))
	return b.String(), hex.EncodeToString(sum.Sum(nil)), nil
}

// writeReviewPatch 把这一轮的改动写成文件，返回路径。
func writeReviewPatch(id string, round int, patch string) (string, error) {
	dir := reviewDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("round-%d.patch", round))
	return p, os.WriteFile(p, []byte(patch), 0o600)
}
