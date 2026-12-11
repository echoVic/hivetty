package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// AgentCatalogEntry 描述一个主流 CLI coding agent 的识别与一键安装元信息。
type AgentCatalogEntry struct {
	Name          string   `json:"name"`
	DisplayName   string   `json:"display_name"`
	Bin           string   `json:"bin"`
	Args          []string `json:"args,omitempty"`
	Interactive   []string `json:"interactive,omitempty"`
	Desc          string   `json:"desc"`
	InstallCmd    string   `json:"install_cmd"`
	DocsURL       string   `json:"docs_url,omitempty"`
	SupportsHooks bool     `json:"supports_hooks,omitempty"`
}

// AgentScanResult 表示本机对单个主流 CLI agent 的自动探测结果。
type AgentScanResult struct {
	AgentCatalogEntry
	Installed bool   `json:"installed"`
	BinPath   string `json:"bin_path,omitempty"`
	Version   string `json:"version,omitempty"`
}

var semverExtractRe = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:\.\d+)*(?:[-+][A-Za-z0-9._+-]+)?)`)

// MainstreamAgentCatalog 返回 Hivetty 内置支持自动扫描与一键安装的主流 CLI coding agent 目录。
func MainstreamAgentCatalog() []AgentCatalogEntry {
	return []AgentCatalogEntry{
		{
			Name:          "claude",
			DisplayName:   "Claude Code",
			Bin:           "claude",
			Args:          []string{"-p"},
			Desc:          "Anthropic Claude Code（非交互 -p 模式；支持开箱 Hooks 与 Session 续接）",
			InstallCmd:    "curl -fsSL https://claude.ai/install.sh | bash",
			DocsURL:       "https://docs.anthropic.com/en/docs/claude-code",
			SupportsHooks: true,
		},
		{
			Name:          "codex",
			DisplayName:   "Codex",
			Bin:           "codex",
			Args:          []string{"exec"},
			Desc:          "OpenAI Codex CLI（exec 模式；支持开箱 Hooks 与 Session 续接）",
			InstallCmd:    "npm install -g @openai/codex",
			DocsURL:       "https://github.com/openai/codex",
			SupportsHooks: true,
		},
		{
			Name:        "gemini",
			DisplayName: "Gemini CLI",
			Bin:         "gemini",
			Args:        []string{"-p"},
			Desc:        "Google Gemini CLI",
			InstallCmd:  "npm install -g @google/gemini-cli",
			DocsURL:     "https://github.com/google-gemini/gemini-cli",
		},
		{
			Name:        "opencode",
			DisplayName: "OpenCode",
			Bin:         "opencode",
			Args:        []string{"run"},
			Desc:        "OpenCode 终端编程 Agent（支持 Session 续接）",
			InstallCmd:  "curl -fsSL https://opencode.ai/install | bash",
			DocsURL:     "https://opencode.ai",
		},
		{
			Name:        "copilot",
			DisplayName: "Copilot CLI",
			Bin:         "copilot",
			Args:        []string{"-p"},
			Desc:        "GitHub Copilot CLI",
			InstallCmd:  "npm install -g @github/copilot",
			DocsURL:     "https://github.com/github/copilot-cli",
		},
		{
			Name:        "pi",
			DisplayName: "Pi",
			Bin:         "pi",
			Args:        []string{"-p"},
			Desc:        "Pi Coding Agent",
			InstallCmd:  "npm install -g @mariozechner/pi-coding-agent",
			DocsURL:     "https://github.com/badlogic/pi-mono",
		},
		{
			Name:        "kimi",
			DisplayName: "Kimi Code",
			Bin:         "kimi",
			Args:        []string{"-p"},
			Desc:        "Moonshot Kimi Code CLI",
			InstallCmd:  "curl -L code.kimi.com/install.sh | bash",
			DocsURL:     "https://code.kimi.com",
		},
		{
			Name:        "qwen",
			DisplayName: "Qwen Code",
			Bin:         "qwen",
			Args:        []string{"-p"},
			Desc:        "Alibaba Qwen Code CLI",
			InstallCmd:  "npm install -g @qwen-code/qwen-code",
			DocsURL:     "https://github.com/QwenLM/qwen-code",
		},
		{
			Name:        "aider",
			DisplayName: "Aider",
			Bin:         "aider",
			Args:        []string{"--message"},
			Desc:        "Aider AI Pair Programming CLI",
			InstallCmd:  "python3 -m pip install -U aider-install && aider-install",
			DocsURL:     "https://aider.chat",
		},
		{
			Name:        "amp",
			DisplayName: "Amp",
			Bin:         "amp",
			Args:        []string{"-x"},
			Desc:        "Sourcegraph Amp Coding Agent",
			InstallCmd:  "curl -fsSL https://ampcode.com/install.sh | bash",
			DocsURL:     "https://ampcode.com",
		},
		{
			Name:        "grok",
			DisplayName: "Grok Build",
			Bin:         "grok",
			Args:        []string{"-p"},
			Desc:        "xAI Grok Build CLI",
			InstallCmd:  "npm install -g @vibe-kit/grok-cli",
			DocsURL:     "https://github.com/superagent-ai/grok-cli",
		},
		{
			Name:        "agy",
			DisplayName: "Antigravity CLI",
			Bin:         "agy",
			Args:        []string{"-p"},
			Desc:        "Antigravity CLI Coding Agent",
			InstallCmd:  "brew install --cask antigravity",
			DocsURL:     "https://antigravity.google",
		},
		{
			Name:        "goose",
			DisplayName: "Goose",
			Bin:         "goose",
			Args:        []string{"run", "-t"},
			Desc:        "Block Goose CLI Agent",
			InstallCmd:  "brew install block-goose-cli",
			DocsURL:     "https://block.github.io/goose/",
		},
		{
			Name:        "hermes",
			DisplayName: "Hermes Agent",
			Bin:         "hermes",
			Args:        []string{"-p"},
			Desc:        "Nous Research Hermes Agent",
			InstallCmd:  "curl -fsSL https://raw.githubusercontent.com/NousResearch/hermes-agent/main/scripts/install.sh | bash",
			DocsURL:     "https://github.com/NousResearch/hermes-agent",
		},
		{
			Name:        "openclaw",
			DisplayName: "OpenClaw",
			Bin:         "openclaw",
			Args:        []string{"agent", "-m"},
			Desc:        "OpenClaw CLI Agent",
			InstallCmd:  "npm install -g openclaw",
			DocsURL:     "https://openclaw.ai",
		},
		{
			Name:        "cursor-agent",
			DisplayName: "Cursor Agent",
			Bin:         "cursor-agent",
			Args:        []string{"-p"},
			Desc:        "Cursor CLI Agent",
			InstallCmd:  "curl https://cursor.com/install -fsS | bash",
			DocsURL:     "https://cursor.com/cli",
		},
		{
			Name:        "cline",
			DisplayName: "Cline CLI",
			Bin:         "cline",
			Args:        []string{"-p"},
			Desc:        "Cline CLI Agent",
			InstallCmd:  "npm install -g cline",
			DocsURL:     "https://cline.bot",
		},
	}
}

func isIgnoredShimDir(dir string) bool {
	slashed := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(dir))))
	return strings.Contains(slashed, "/.cmuxterm/cmux-cli-shims") ||
		strings.Contains(slashed, "/hivetty/shims") ||
		strings.HasSuffix(slashed, "/hivetty-test-shims") ||
		strings.Contains(slashed, "/hivetty-test-shims-")
}

func commonAgentSearchDirs() []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if seen[clean] || isIgnoredShimDir(clean) {
			return
		}
		seen[clean] = true
		dirs = append(dirs, clean)
	}

	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		add(entry)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		for _, sub := range []string{
			".local/bin",
			".claude/local",
			".grok/bin",
			".bun/bin",
			".cargo/bin",
			"go/bin",
			".npm-global/bin",
			".volta/bin",
		} {
			add(filepath.Join(home, sub))
		}
		if nvmMatches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin")); err == nil && len(nvmMatches) > 0 {
			sort.Sort(sort.Reverse(sort.StringSlice(nvmMatches)))
			for _, m := range nvmMatches {
				add(m)
			}
		}
	}
	for _, sysDir := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"} {
		add(sysDir)
	}
	return dirs
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// ResolveAgentBinary 探测可执行文件路径，跳过第三方包装 shim 与坏链，确保定位真实安装的可执行文件。
func ResolveAgentBinary(bin string) (string, bool) {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return "", false
	}
	if strings.ContainsRune(bin, '/') {
		if isIgnoredShimDir(filepath.Dir(bin)) {
			return "", false
		}
		if isExecutableFile(bin) {
			return bin, true
		}
		return "", false
	}
	for _, dir := range commonAgentSearchDirs() {
		cand := filepath.Join(dir, bin)
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

func isNonShimOnPATH(bin string) bool {
	p, err := exec.LookPath(bin)
	if err != nil {
		return false
	}
	return !isIgnoredShimDir(filepath.Dir(p))
}

// ParseAgentVersion 从 CLI `--version` 输出提取简洁版本号，并过滤错误提示文本。
func ParseAgentVersion(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		ln := strings.TrimSpace(line)
		if ln == "" {
			continue
		}
		low := strings.ToLower(ln)
		if strings.Contains(low, "not found") ||
			strings.Contains(low, "unavailable") ||
			strings.Contains(low, "unable to start") ||
			strings.HasPrefix(low, "error:") {
			return ""
		}
		if m := semverExtractRe.FindStringSubmatch(ln); len(m) == 2 {
			return m[1]
		}
		if len([]rune(ln)) <= 24 {
			return ln
		}
		rs := []rune(ln)
		return strings.TrimSpace(string(rs[:24])) + "…"
	}
	return ""
}

// ProbeAgentVersion 探测指定可执行文件的 `--version` 输出，超时自动返回空字符串。
func ProbeAgentVersion(ctx context.Context, binPath string) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(pCtx, binPath, "--version")
	out, err := cmd.CombinedOutput()
	if ver := ParseAgentVersion(string(out)); ver != "" {
		return ver
	}
	if err != nil {
		return ""
	}
	return ""
}

// ScanAgentCatalog 并发探测全部主流 CLI coding agent 的安装状态与版本号。
func ScanAgentCatalog(ctx context.Context) []AgentScanResult {
	entries := MainstreamAgentCatalog()
	results := make([]AgentScanResult, len(entries))
	var wg sync.WaitGroup
	for i, entry := range entries {
		results[i] = AgentScanResult{AgentCatalogEntry: entry}
		wg.Add(1)
		go func(idx int, ent AgentCatalogEntry) {
			defer wg.Done()
			if resolved, ok := ResolveAgentBinary(ent.Bin); ok {
				results[idx].Installed = true
				results[idx].BinPath = resolved
				results[idx].Version = ProbeAgentVersion(ctx, resolved)
			}
		}(i, entry)
	}
	wg.Wait()
	return results
}

func catalogEntryToAgent(entry AgentCatalogEntry, resolvedPath string) Agent {
	bin := entry.Bin
	if !entry.SupportsHooks && resolvedPath != "" && !isNonShimOnPATH(entry.Bin) {
		bin = resolvedPath
	}
	return Agent{
		Name:        entry.Name,
		DisplayName: entry.DisplayName,
		Bin:         bin,
		Args:        append([]string(nil), entry.Args...),
		Interactive: append([]string(nil), entry.Interactive...),
		KeepShell:   true,
		Desc:        entry.Desc,
		InstallCmd:  entry.InstallCmd,
		DocsURL:     entry.DocsURL,
	}
}

// LookupCatalogEntry 按标识查找内置目录项。
func LookupCatalogEntry(name string) (AgentCatalogEntry, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	for _, entry := range MainstreamAgentCatalog() {
		if strings.EqualFold(entry.Name, want) || strings.EqualFold(entry.Bin, want) {
			return entry, true
		}
	}
	return AgentCatalogEntry{}, false
}

// LookupCatalogAgent 根据内置目录生成可运行的 Agent 配置。
func LookupCatalogAgent(name string) (Agent, bool) {
	entry, ok := LookupCatalogEntry(name)
	if !ok {
		return Agent{}, false
	}
	resolved, _ := ResolveAgentBinary(entry.Bin)
	return catalogEntryToAgent(entry, resolved), true
}
