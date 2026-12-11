package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// AgentUpdate describes a published release and an optional command for updating
// the detected installation. Err reports a failed lookup for a supported agent.
type AgentUpdate struct {
	Latest    string
	Available bool
	Command   string
	Err       error
}

// CheckAgentUpdates checks installed agents against public release metadata. It
// omits unsupported agents and installations without a comparable local version.
func CheckAgentUpdates(ctx context.Context, scans []AgentScanResult) map[string]AgentUpdate {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return checkAgentUpdates(ctx, scans, http.DefaultClient)
}

func checkAgentUpdates(ctx context.Context, scans []AgentScanResult, client *http.Client) map[string]AgentUpdate {
	results := make(map[string]AgentUpdate)
	seen := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, scan := range scans {
		if !scan.Installed || seen[scan.Name] {
			continue
		}
		installed, ok := parseAgentReleaseVersion(scan.Name, scan.Version)
		if !ok {
			continue
		}
		route := agentUpdateRouteFor(scan)
		if route.source.url == "" {
			continue
		}
		seen[scan.Name] = true
		wg.Go(func() {
			raw, err := route.source.fetch(ctx, client)
			update := AgentUpdate{Err: err}
			if err == nil {
				latest, valid := parseAgentReleaseVersion(scan.Name, raw)
				if !valid || (latest.prerelease != "" && !route.source.allowPrerelease) {
					update.Err = fmt.Errorf("%s: invalid release version %.100q", route.source.url, raw)
				} else {
					update.Latest = latest.display
					update.Available = installed.compare(latest) < 0
					// A preview install may be deliberately tracking a different
					// channel. Only give it a command for an explicit preview route.
					if update.Available && (installed.prerelease == "" || route.source.allowPrerelease) {
						update.Command = route.commandFor(latest.display)
					}
				}
			}
			mu.Lock()
			results[scan.Name] = update
			mu.Unlock()
		})
	}
	wg.Wait()
	return results
}

type agentReleaseFormat uint8

const (
	agentReleaseJSON agentReleaseFormat = iota
	agentReleaseText
	agentReleaseNPM
	agentReleaseGitHub
	agentReleasePyPI
	agentReleaseBrewFormula
	agentReleaseBrewCask
	agentReleaseCursorInstaller
)

type agentReleaseSource struct {
	url             string
	format          agentReleaseFormat
	packageName     string
	repo            string
	allowPrerelease bool
}

func npmAgentRelease(pkg, tag string) agentReleaseSource {
	return agentReleaseSource{
		url:         "https://registry.npmjs.org/" + url.PathEscape(pkg) + "/" + tag,
		format:      agentReleaseNPM,
		packageName: pkg,
	}
}

func gitHubAgentRelease(repo string) agentReleaseSource {
	return agentReleaseSource{
		url:    "https://api.github.com/repos/" + repo + "/releases/latest",
		format: agentReleaseGitHub,
		repo:   repo,
	}
}

func pypiAgentRelease(pkg string) agentReleaseSource {
	return agentReleaseSource{
		url:         "https://pypi.org/pypi/" + pkg + "/json",
		format:      agentReleasePyPI,
		packageName: pkg,
	}
}

func textAgentRelease(endpoint string) agentReleaseSource {
	return agentReleaseSource{url: endpoint, format: agentReleaseText}
}

func (source agentReleaseSource) fetch(ctx context.Context, client *http.Client) (string, error) {
	resp, err := getAgentRelease(ctx, client, source.url)
	if err != nil {
		return "", err
	}
	if source.format == agentReleaseGitHub && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) {
		resp.Body.Close()
		return source.gitHubLatestTag(ctx, client)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", source.url, resp.StatusCode)
	}
	const maxReleaseMetadata = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseMetadata+1))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", source.url, err)
	}
	if len(body) > maxReleaseMetadata {
		return "", fmt.Errorf("%s: release metadata exceeds %d bytes", source.url, maxReleaseMetadata)
	}
	switch source.format {
	case agentReleaseText:
		return strings.TrimSpace(string(body)), nil
	case agentReleaseCursorInstaller:
		if match := cursorInstallerRelease.FindSubmatch(body); match != nil {
			return string(match[1]), nil
		}
		return "", fmt.Errorf("%s: missing Cursor CLI download version", source.url)
	}

	var release struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Info       struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"info"`
		Versions struct {
			Stable string `json:"stable"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		return "", fmt.Errorf("decode %s: %w", source.url, err)
	}
	switch source.format {
	case agentReleaseNPM:
		if release.Name != source.packageName {
			return "", fmt.Errorf("%s: unexpected package %q", source.url, release.Name)
		}
	case agentReleaseGitHub:
		if release.Draft || release.Prerelease {
			return "", fmt.Errorf("%s: expected a published stable release", source.url)
		}
		return release.Tag, nil
	case agentReleasePyPI:
		if release.Info.Name != source.packageName {
			return "", fmt.Errorf("%s: unexpected package %q", source.url, release.Info.Name)
		}
		return release.Info.Version, nil
	case agentReleaseBrewFormula:
		return release.Versions.Stable, nil
	case agentReleaseBrewCask:
		// Some casks append a separate build identifier after a comma.
		version, _, _ := strings.Cut(release.Version, ",")
		return version, nil
	}
	return release.Version, nil
}

func getAgentRelease(ctx context.Context, client *http.Client, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Hivetty-Agent-Updates")
	return client.Do(req)
}

// GitHub's public latest-release URL redirects to the same stable tag without
// using the REST API quota. Only consume the redirect, never the release page.
func (source agentReleaseSource) gitHubLatestTag(ctx context.Context, client *http.Client) (string, error) {
	redirectClient := *client
	redirectClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := "https://github.com/" + source.repo + "/releases/"
	resp, err := getAgentRelease(ctx, &redirectClient, base+"latest")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusFound {
		if target, err := resp.Location(); err == nil && target.Scheme == "https" && target.Host == "github.com" {
			if tag, ok := strings.CutPrefix(target.Path, "/"+source.repo+"/releases/tag/"); ok {
				return tag, nil
			}
		}
	}
	return "", fmt.Errorf("%s: no published release redirect (HTTP %d)", base+"latest", resp.StatusCode)
}

type agentUpdateRoute struct {
	source       agentReleaseSource
	command      string
	npmSpec      string
	pinToVersion bool
}

func (route agentUpdateRoute) commandFor(latest string) string {
	if route.npmSpec != "" {
		return route.command + " " + route.npmSpec + "@" + latest
	}
	if route.pinToVersion {
		return route.command + " " + latest
	}
	return route.command
}

type agentBrewPackage struct {
	token  string
	cask   bool
	greedy bool
}

// These packages ship the catalogued CLI. Some have their own version stream.
var agentBrewPackages = map[string][]agentBrewPackage{
	"claude":       {{token: "claude-code", cask: true}, {token: "claude-code@latest", cask: true}},
	"codex":        {{token: "codex", cask: true}},
	"gemini":       {{token: "gemini-cli"}},
	"opencode":     {{token: "opencode"}},
	"copilot":      {{token: "copilot-cli", cask: true, greedy: true}, {token: "copilot-cli@prerelease", cask: true, greedy: true}},
	"pi":           {{token: "pi-coding-agent"}},
	"kimi":         {{token: "kimi-cli"}, {token: "kimi-code"}},
	"qwen":         {{token: "qwen-code"}},
	"aider":        {{token: "aider"}},
	"grok":         {{token: "grok-build", cask: true}},
	"agy":          {{token: "antigravity-cli", cask: true}},
	"goose":        {{token: "block-goose-cli"}},
	"hermes":       {{token: "hermes-agent"}},
	"cline":        {{token: "cline"}},
	"cursor-agent": {{token: "cursor-cli", cask: true}},
}

func agentUpdateRouteFor(scan AgentScanResult) agentUpdateRoute {
	// Resolve links before looking for vendor or package-manager directories.
	// A name under ~/.local/bin or /opt/homebrew/bin alone is ambiguous.
	var resolved, launcher string
	if filepath.IsAbs(scan.BinPath) && isExecutableFile(scan.BinPath) {
		resolved, _ = filepath.EvalSymlinks(scan.BinPath)
		if dir, err := filepath.EvalSymlinks(filepath.Dir(scan.BinPath)); err == nil {
			launcher = filepath.Join(dir, filepath.Base(scan.BinPath))
		}
	}
	if brew, ok := brewAgentUpdateRoute(scan.Name, resolved, scan.Version); ok {
		return brew
	}
	home, _ := os.UserHomeDir()
	if canonical, err := filepath.EvalSymlinks(home); err == nil {
		home = canonical
	}
	homePath := ""
	if home != "" && resolved != "" {
		homePath, _ = strings.CutPrefix(filepath.ToSlash(resolved), filepath.ToSlash(home)+"/")
	}
	native := func(source agentReleaseSource, updater string, recognized bool) agentUpdateRoute {
		route := agentUpdateRoute{source: source}
		if recognized {
			route.command = quoteAgentUpdatePath(scan.BinPath) + " " + updater
		}
		return route
	}
	npmPrefix, npmPath := globalAgentNPMPath(launcher, resolved)
	// A directly scanned package entry point can have a different binary
	// occupying the same prefix's bin directory. Leave that install alone.
	if npmPrefix != "" && launcher == resolved && scan.Bin != "" {
		globalBin := filepath.Join(npmPrefix, "bin", scan.Bin)
		if _, err := os.Lstat(globalBin); !os.IsNotExist(err) {
			if target, err := filepath.EvalSymlinks(globalBin); err != nil || target != resolved {
				npmPath = ""
			}
		}
	}
	npm := func(pkg, tag string) agentUpdateRoute {
		route := agentUpdateRoute{source: npmAgentRelease(pkg, tag)}
		if strings.HasPrefix(npmPath, pkg+"/") {
			route.command = "npm install -g"
			if pkg == "@earendil-works/pi-coding-agent" {
				route.command += " --ignore-scripts"
			}
			route.command += " --prefix " + quoteAgentUpdatePath(npmPrefix)
			route.npmSpec = pkg
		}
		return route
	}

	switch scan.Name {
	case "claude":
		if strings.HasPrefix(npmPath, "@anthropic-ai/claude-code/") {
			return npm("@anthropic-ai/claude-code", "stable")
		}
		return native(textAgentRelease("https://downloads.claude.ai/claude-code-releases/stable"), "update",
			filepath.Dir(homePath) == ".local/share/claude/versions" && launcher == filepath.Join(home, ".local/bin/claude"))
	case "codex":
		return npm("@openai/codex", "latest")
	case "gemini":
		return npm("@google/gemini-cli", "latest")
	case "opencode":
		if route := npm("opencode-ai", "latest"); route.npmSpec != "" {
			return route
		}
		// OpenCode 1's installer follows the npm tag. The GitHub latest
		// release can be OpenCode 2, which requires an explicit migration.
		version, _ := parseAgentUpdateVersion(scan.Version)
		if version.core[0] == "0" || version.core[0] == "1" {
			route := native(npmAgentRelease("opencode-ai", "latest"), "upgrade", homePath == ".opencode/bin/opencode")
			route.pinToVersion = route.command != ""
			return route
		}
		return agentUpdateRoute{source: gitHubAgentRelease("anomalyco/opencode")}
	case "copilot":
		return npm("@github/copilot", "latest")
	case "pi":
		if agentNodePackageMatches(resolved, "@mariozechner/pi-coding-agent") {
			return npm("@mariozechner/pi-coding-agent", "latest")
		}
		if homePath == ".pi/agent/bin/pi" && isRegularAgentFile(filepath.Join(home, ".pi/agent/install/managed-install.json")) {
			return native(agentReleaseSource{url: "https://pi.dev/api/installer/releases/latest"}, "update", true)
		}
		return npm("@earendil-works/pi-coding-agent", "latest")
	case "kimi":
		if agentNodePackageMatches(resolved, "@moonshot-ai/kimi-code") {
			return npm("@moonshot-ai/kimi-code", "latest")
		}
		// The old Python CLI and the current JS CLI both expose `kimi`.
		if strings.HasSuffix(filepath.ToSlash(resolved), "/tools/kimi-cli/bin/kimi") {
			return agentUpdateRoute{source: pypiAgentRelease("kimi-cli")}
		}
		if homePath == ".kimi-code/bin/kimi" {
			return native(textAgentRelease("https://cdn.kimi.com/kimi-code/latest"), "upgrade", true)
		}
	case "qwen":
		return npm("@qwen-code/qwen-code", "latest")
	case "aider":
		return agentUpdateRoute{source: pypiAgentRelease("aider-chat")}
	case "amp":
		if homePath == ".amp/bin/amp" {
			return native(textAgentRelease("https://static.ampcode.com/cli/cli-version.txt"), "update", true)
		}
		if agentNodePackageMatches(resolved, "@sourcegraph/amp") {
			return npm("@sourcegraph/amp", "latest")
		}
		return npm("@ampcode/cli", "latest")
	case "grok":
		// The catalog's third-party package, xAI's standalone CLI, and its
		// unified CLI expose the same binary name but use different feeds.
		for _, pkg := range []string{"@vibe-kit/grok-cli", "@xai-official/grok"} {
			if agentNodePackageMatches(resolved, pkg) {
				return npm(pkg, "latest")
			}
		}
		if strings.HasPrefix(homePath, ".grok/downloads/agent-host-") {
			return native(textAgentRelease("https://x.ai/cli/unified/latest"), "update", true)
		}
		if strings.HasPrefix(homePath, ".grok/downloads/grok-") {
			return native(textAgentRelease("https://x.ai/cli/stable"), "update", true)
		}
	case "agy":
		if (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && (runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64") {
			return agentUpdateRoute{source: agentReleaseSource{
				url: "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/" + runtime.GOOS + "_" + runtime.GOARCH + ".json",
			}}
		}
	case "goose":
		return agentUpdateRoute{source: gitHubAgentRelease("aaif-goose/goose")}
	case "hermes":
		return native(gitHubAgentRelease("NousResearch/hermes-agent"), "update", homePath == ".hermes/hermes-agent/.hermes/bin/hermes")
	case "openclaw":
		// Its updater preserves the configured channel and runs the migrations
		// required by old installs. A bare npm reinstall can skip those steps.
		route := native(npmAgentRelease("openclaw", "latest"), "update", strings.HasPrefix(npmPath, "openclaw/"))
		if route.command != "" {
			route.command = "env NPM_CONFIG_PREFIX=" + quoteAgentUpdatePath(npmPrefix) + " " + route.command
		}
		return route
	case "cursor-agent":
		if !strings.HasPrefix(homePath, ".grok/downloads/") {
			// The Cursor CLI cask's livecheck uses the same installer metadata.
			return agentUpdateRoute{source: agentReleaseSource{
				url: "https://cursor.com/install", format: agentReleaseCursorInstaller,
			}}
		}
	case "cline":
		return npm("cline", "latest")
	}
	return agentUpdateRoute{}
}

func brewAgentUpdateRoute(name, resolved, installed string) (agentUpdateRoute, bool) {
	if name == "opencode" {
		prefix, version, ok := homebrewAgentPrefix(resolved, "Cellar", "opencode-v2")
		if ok {
			// The official tap builds the same V2 CLI as GitHub releases.
			route := agentUpdateRoute{source: gitHubAgentRelease("anomalyco/opencode")}
			if !strings.HasPrefix(version, "HEAD") && !brewAgentPinned(prefix, "opencode-v2", false) {
				route.command = brewAgentUpgradeCommand(prefix, "--formula", "anomalyco/tap/opencode-v2")
			}
			return route, true
		}
	}
	for _, pkg := range agentBrewPackages[name] {
		directory, category, flag, format := "Cellar", "formula", "--formula", agentReleaseBrewFormula
		if pkg.cask {
			directory, category, flag, format = "Caskroom", "cask", "--cask", agentReleaseBrewCask
		}
		prefix, version, ok := homebrewAgentPrefix(resolved, directory, pkg.token)
		if !ok {
			continue
		}
		route := agentUpdateRoute{source: agentReleaseSource{
			url:             "https://formulae.brew.sh/api/" + category + "/" + pkg.token + ".json",
			format:          format,
			allowPrerelease: strings.HasSuffix(pkg.token, "@prerelease"),
		}}
		if strings.HasPrefix(version, "HEAD") || brewAgentPinned(prefix, pkg.token, pkg.cask) {
			return route, true
		}
		// The published formula crossed to OpenCode 2. An older install may
		// still need the upstream's explicit migration and backup steps.
		old, _ := parseAgentUpdateVersion(installed)
		if name == "opencode" && (old.core[0] == "0" || old.core[0] == "1") {
			return route, true
		}
		if pkg.greedy {
			flag += " --greedy"
		}
		route.command = brewAgentUpgradeCommand(prefix, flag, pkg.token)
		return route, true
	}
	return agentUpdateRoute{}, false
}

func homebrewAgentPrefix(resolved, directory, token string) (prefix, version string, ok bool) {
	prefix, rest, found := strings.Cut(filepath.ToSlash(resolved), "/"+directory+"/"+token+"/")
	version, _, hasFile := strings.Cut(rest, "/")
	return prefix, version, found && hasFile && filepath.IsAbs(prefix)
}

func brewAgentPinned(prefix, token string, cask bool) bool {
	directory := "pinned"
	if cask {
		directory = "pinned_casks"
	}
	_, err := os.Lstat(filepath.Join(prefix, "var", "homebrew", directory, token))
	return err == nil
}

func brewAgentUpgradeCommand(prefix, flags, token string) string {
	brew := filepath.Join(prefix, "bin", "brew")
	if !isExecutableFile(brew) {
		return ""
	}
	return quoteAgentUpdatePath(brew) + " upgrade " + flags + " " + token
}

// A project or alternative package-manager installation can identify its
// package's release stream even when it cannot be upgraded with global npm.
func agentNodePackageMatches(resolved, pkg string) bool {
	return strings.Contains(filepath.ToSlash(resolved), "/node_modules/"+pkg+"/")
}

func globalAgentNPMPath(launcher, resolved string) (prefix, packagePath string) {
	// A global Unix npm install links <prefix>/bin into the package tree at
	// <prefix>/lib/node_modules. Project .bin, pnpm, Bun and Brew wrappers can
	// also lead to node_modules and require a different upgrade route.
	prefix, packagePath, ok := strings.Cut(filepath.ToSlash(resolved), "/lib/node_modules/")
	if !ok || !filepath.IsAbs(prefix) {
		return "", ""
	}
	for _, part := range strings.Split(prefix, "/") {
		switch part {
		case "node_modules", "Cellar", "Caskroom", ".bun", ".pnpm", ".volta":
			return "", ""
		}
	}
	if launcher != resolved && filepath.Dir(launcher) != filepath.Join(prefix, "bin") {
		return "", ""
	}
	return prefix, packagePath
}

func isRegularAgentFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func quoteAgentUpdatePath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
}

var (
	agentUpdateSemVer      = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
	cursorInstallerRelease = regexp.MustCompile(`(?m)^DOWNLOAD_URL="https://downloads\.cursor\.com/lab/([0-9]{4}\.[0-9]{1,2}\.[0-9]{1,2}-[0-9a-f]+)/`)
	cursorReleaseVersion   = regexp.MustCompile(`^([0-9]{4})\.([0-9]{1,2})\.([0-9]{1,2})-[0-9a-f]+$`)
	ampReleaseVersion      = regexp.MustCompile(`^(0\.0\.[1-9][0-9]*)-g[0-9a-f]+$`)
)

type agentUpdateVersion struct {
	display    string
	core       [3]string
	prerelease string
}

func parseAgentUpdateVersion(raw string) (agentUpdateVersion, bool) {
	raw = strings.TrimSpace(raw)
	match := agentUpdateSemVer.FindStringSubmatch(raw)
	if match == nil {
		return agentUpdateVersion{}, false
	}
	for _, id := range strings.Split(match[4], ".") {
		if len(id) > 1 && id[0] == '0' && numericAgentVersionID(id) {
			return agentUpdateVersion{}, false
		}
	}
	return agentUpdateVersion{strings.TrimPrefix(raw, "v"), [3]string{match[1], match[2], match[3]}, match[4]}, true
}

func parseAgentReleaseVersion(name, raw string) (agentUpdateVersion, bool) {
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "v")
	switch name {
	case "amp":
		if match := ampReleaseVersion.FindStringSubmatch(raw); match != nil {
			// Amp uses a timestamp for precedence and a commit hash for identity.
			version, ok := parseAgentUpdateVersion(match[1])
			version.display = raw
			return version, ok
		}
	case "cursor-agent":
		if match := cursorReleaseVersion.FindStringSubmatch(raw); match != nil {
			// Commit hashes are unordered. Compare the dates and keep the hash
			// for display so a different same-day build never implies an upgrade.
			return agentUpdateVersion{display: raw, core: [3]string{match[1], strings.TrimLeft(match[2], "0"), strings.TrimLeft(match[3], "0")}}, true
		}
	}
	return parseAgentUpdateVersion(raw)
}

func (v agentUpdateVersion) compare(other agentUpdateVersion) int {
	for i, number := range v.core {
		if cmp := compareAgentVersionNumber(number, other.core[i]); cmp != 0 {
			return cmp
		}
	}
	if v.prerelease == other.prerelease {
		return 0
	}
	if v.prerelease == "" {
		return 1
	}
	if other.prerelease == "" {
		return -1
	}
	left, right := strings.Split(v.prerelease, "."), strings.Split(other.prerelease, ".")
	for i := range min(len(left), len(right)) {
		a, b := left[i], right[i]
		aNumeric, bNumeric := numericAgentVersionID(a), numericAgentVersionID(b)
		var cmp int
		switch {
		case aNumeric && bNumeric:
			cmp = compareAgentVersionNumber(a, b)
		case aNumeric:
			cmp = -1
		case bNumeric:
			cmp = 1
		default:
			cmp = strings.Compare(a, b)
		}
		if cmp != 0 {
			return cmp
		}
	}
	return cmp.Compare(len(left), len(right))
}

func numericAgentVersionID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func compareAgentVersionNumber(a, b string) int {
	if cmp := cmp.Compare(len(a), len(b)); cmp != 0 {
		return cmp
	}
	return strings.Compare(a, b)
}
