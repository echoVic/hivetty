package engine

import (
	"context"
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

// claudeReviewArgs 只留三个读文件的工具，不加载 MCP，要确认的一律拒绝。
// 不放开 Bash：git diff --output= 就能写文件，用户自己的设置也可能放行了更多命令。
func claudeReviewArgs(patchDir string) []string {
	return []string{"--tools", "Read,Grep,Glob", "--permission-mode", "dontAsk", "--strict-mcp-config", "--add-dir", patchDir}
}

// codexToolFeatures 是会带来额外工具、又不受只读沙箱管的功能，审查时关掉。
var codexToolFeatures = []string{"plugins", "apps", "multi_agent"}

// codexServerName 是能写进 -c mcp_servers.<名字>.enabled 的名字；带点或空格的写不进去。
var codexServerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// codexReviewArgs 用只读沙箱，不许请求提权。沙箱管不到 MCP 工具，所以问清楚配了哪些，逐个关掉。
// 不认识的功能名会让 Codex 起不来，所以先问它有哪些。
func codexReviewArgs(bin, dir string) ([]string, error) {
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		cmd.WaitDelay = time.Second // 超时后不等还占着输出的子进程
		return cmd.Output()
	}
	noFeatures := errors.New("这个版本的 Codex 查不到有哪些功能，不能保证只读，请先升级")
	features, err := run("features", "list")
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
	var off []string
	for _, name := range codexToolFeatures {
		if known[name] {
			off = append(off, "--disable", name)
		}
	}
	list, err := run(append(slices.Clone(off), "mcp", "list", "--json")...)
	var servers []struct {
		Name    string `json:"name"`
		Enabled *bool  `json:"enabled"` // 没给就按开着处理
	}
	// null 能解析成功，但不是我们认识的列表。
	if err != nil || json.Unmarshal(list, &servers) != nil || servers == nil {
		return nil, errors.New("查不到 Codex 配置了哪些 MCP 工具，不能保证只读")
	}
	// 有新版本时 Codex 会先停下来问要不要更新，审查就卡在那里了，所以关掉。
	args := append([]string{"--sandbox", "read-only", "--ask-for-approval", "never", "-c", "check_for_update_on_startup=false"}, off...)
	for _, s := range servers {
		if s.Enabled != nil && !*s.Enabled {
			continue
		}
		if !codexServerName.MatchString(s.Name) {
			return nil, fmt.Errorf("关不掉 Codex 的 MCP 工具 %q，不能保证只读", s.Name)
		}
		args = append(args, "-c", "mcp_servers."+s.Name+".enabled=false")
	}
	// 用独立的进程，不接到共用的后台服务上：hook 要带着这个终端的环境变量回来。
	help, err := run("--help")
	if err != nil {
		return nil, noFeatures
	}
	if strings.Contains(string(help), "--no-daemon") {
		args = append(args, "--no-daemon")
	}
	return args, nil
}

// reviewerCommand 组装审查方的启动命令。sessionID 非空时接回那个会话，prompt 非空时是第一句话。
func reviewerCommand(ag Agent, dir, patchDir, sessionID, prompt string) ([]string, error) {
	bin, ok := ResolveAgentBinary(ag.Bin)
	if !ok {
		return nil, fmt.Errorf("没有安装 %s", reviewAgentTitle(ag.Name))
	}
	// 经过 sh 才会用终端里的 PATH 找程序，走到我们的 shim，hook 才接得上。
	// Agent 退出终端就跟着结束，不像主终端那样回到 Shell。
	argv := []string{"/bin/sh", "-c", `exec "$@"`, "_", ag.Bin}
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
		args, err := codexReviewArgs(bin, dir)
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
