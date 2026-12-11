package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckAgentUpdates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		switch r.Host + r.URL.EscapedPath() {
		case "registry.npmjs.org/@openai%2Fcodex/latest":
			fmt.Fprint(w, `{"name":"@openai/codex","version":"1.10.0"}`)
		case "registry.npmjs.org/@google%2Fgemini-cli/latest":
			fmt.Fprint(w, `{"name":"@google/gemini-cli","version":"1.2.3+registry"}`)
		case "registry.npmjs.org/@github%2Fcopilot/latest":
			fmt.Fprint(w, `{"name":"@github/copilot","version":"1.3.0-beta.1"}`)
		case "registry.npmjs.org/@qwen-code%2Fqwen-code/latest":
			fmt.Fprint(w, `{"name":"@qwen-code/qwen-code","version":"1.3.0"}`)
		case "registry.npmjs.org/@ampcode%2Fcli/latest":
			fmt.Fprint(w, `{"name":"@ampcode/cli","version":"0.0.1796961643-g2f103c"}`)
		case "pypi.org/pypi/aider-chat/json":
			fmt.Fprint(w, `{"info":{"name":"aider-chat","version":"0.86.2"}}`)
		case "api.github.com/repos/aaif-goose/goose/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v1.63.0","draft":false,"prerelease":false}`)
		case "api.github.com/repos/NousResearch/hermes-agent/releases/latest":
			http.Error(w, "rate limit", http.StatusForbidden)
		case "github.com/NousResearch/hermes-agent/releases/latest":
			http.Redirect(w, r, "/NousResearch/hermes-agent/releases/tag/v1.1.0", http.StatusFound)
		default:
			t.Errorf("unexpected request %s%s", r.Host, r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	scans := []AgentScanResult{
		agentUpdateScan("codex", "v1.9.0", "/custom/bin/codex"),
		agentUpdateScan("gemini", "1.2.3+local", ""),
		agentUpdateScan("copilot", "1.2.0", ""),
		agentUpdateScan("qwen", "1.3.1-preview.2", ""),
		agentUpdateScan("amp", "0.0.1796000000-g1a2bc", ""),
		agentUpdateScan("aider", "0.86.0", ""),
		agentUpdateScan("goose", "1.62.0", ""),
		agentUpdateScan("hermes", "1.0.0", ""),
		agentUpdateScan("claude", "Unknown version", ""),
		agentUpdateScan("my-custom-agent", "1.2.3", ""),
		{AgentCatalogEntry: AgentCatalogEntry{Name: "cline"}, Version: "1.0.0"},
	}
	results := checkAgentUpdates(context.Background(), scans, agentUpdateTestClient(server))
	want := map[string]AgentUpdate{
		"codex":  {Latest: "1.10.0", Available: true},
		"gemini": {Latest: "1.2.3+registry"},
		"qwen":   {Latest: "1.3.0"},
		"amp":    {Latest: "0.0.1796961643-g2f103c", Available: true},
		"aider":  {Latest: "0.86.2", Available: true},
		"goose":  {Latest: "1.63.0", Available: true},
		"hermes": {Latest: "1.1.0", Available: true},
	}
	if len(results) != len(want)+1 {
		t.Fatalf("unexpected result keys: %+v", results)
	}
	for name, expected := range want {
		if got := results[name]; got != expected {
			t.Errorf("%s update = %+v, want %+v", name, got, expected)
		}
	}
	if got := results["copilot"]; got.Err == nil || got.Available || got.Latest != "" || got.Command != "" {
		t.Errorf("stable source served a prerelease: %+v", got)
	}
}

func TestCheckAgentUpdatesCommands(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	codex := agentUpdateLink(t, home, "npm/bin/codex", "npm/lib/node_modules/@openai/codex/bin/codex.js")
	opencode := agentUpdateExecutable(t, filepath.Join(home, ".opencode/bin/opencode"))
	agentUpdateExecutable(t, filepath.Join(home, "brew/bin/brew"))
	agy := agentUpdateLink(t, home, "brew/bin/agy", "brew/Caskroom/antigravity-cli/1.5.27,1234/agy")
	gemini := agentUpdateLink(t, home, "brew/bin/gemini", "brew/Cellar/gemini-cli/0.71.0/bin/gemini")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/@openai%2Fcodex/latest":
			fmt.Fprint(w, `{"name":"@openai/codex","version":"2.0.0"}`)
		case "/opencode-ai/latest":
			fmt.Fprint(w, `{"name":"opencode-ai","version":"1.19.6"}`)
		case "/api/cask/antigravity-cli.json":
			fmt.Fprint(w, `{"token":"antigravity-cli","version":"1.5.28,5974023193100288"}`)
		case "/api/formula/gemini-cli.json":
			fmt.Fprint(w, `{"name":"gemini-cli","versions":{"stable":"0.73.0","head":"HEAD"}}`)
		default:
			t.Errorf("unexpected URL %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	tests := []struct {
		scan AgentScanResult
		want AgentUpdate
	}{
		{agentUpdateScan("codex", "1.0.0", codex), AgentUpdate{Latest: "2.0.0", Available: true, Command: "npm install -g --prefix '" + home + "/npm' @openai/codex@2.0.0"}},
		{agentUpdateScan("codex", "2.0.0-alpha.1", codex), AgentUpdate{Latest: "2.0.0", Available: true}},
		{agentUpdateScan("opencode", "1.18.0", opencode), AgentUpdate{Latest: "1.19.6", Available: true, Command: "'" + opencode + "' upgrade 1.19.6"}},
		{agentUpdateScan("agy", "1.5.27", agy), AgentUpdate{Latest: "1.5.28", Available: true, Command: "'" + home + "/brew/bin/brew' upgrade --cask antigravity-cli"}},
		{agentUpdateScan("gemini", "0.71.0", gemini), AgentUpdate{Latest: "0.73.0", Available: true, Command: "'" + home + "/brew/bin/brew' upgrade --formula gemini-cli"}},
	}
	for _, test := range tests {
		t.Run(test.scan.Name+"/"+test.scan.Version, func(t *testing.T) {
			results := checkAgentUpdates(context.Background(), []AgentScanResult{test.scan}, agentUpdateTestClient(server))
			if got := results[test.scan.Name]; got != test.want {
				t.Errorf("update = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestCheckAgentUpdatesCursorBuilds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "cursor.com" || r.URL.Path != "/install" {
			t.Errorf("unexpected URL %s%s", r.Host, r.URL.Path)
		}
		fmt.Fprintln(w, `#!/bin/bash
DOWNLOAD_URL="https://downloads.cursor.com/lab/2026.12.02-ccc0aaa/${OS}/${ARCH}/agent-cli-package.tar.gz"`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		installed string
		available bool
	}{
		{"2026.11.30-fffffff", true},
		{"2026.12.02-bbb1bbb", false},
		{"2026.12.03-aaa0bbb", false},
	} {
		t.Run(tc.installed, func(t *testing.T) {
			scans := []AgentScanResult{agentUpdateScan("cursor-agent", tc.installed, "")}
			got := checkAgentUpdates(context.Background(), scans, agentUpdateTestClient(server))["cursor-agent"]
			if want := (AgentUpdate{Latest: "2026.12.02-ccc0aaa", Available: tc.available}); got != want {
				t.Errorf("Cursor update = %+v, want %+v", got, want)
			}
		})
	}
}

func TestCheckAgentUpdatesRejectsInvalidMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/@openai%2Fcodex/latest":
			fmt.Fprint(w, `{"name":"other","version":"1.10.0"}`)
		case "/repos/aaif-goose/goose/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v2.0.0","draft":true}`)
		case "/cline/latest":
			fmt.Fprint(w, `{"name":"cline","version":"1.2.3"} trailing bytes`)
		case "/@google%2Fgemini-cli/latest":
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		case "/@qwen-code%2Fqwen-code/latest":
			fmt.Fprint(w, `{"name":"@qwen-code/qwen-code","version":"2.0.0 $(false)"}`)
		default:
			t.Errorf("unexpected URL %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var scans []AgentScanResult
	for _, name := range []string{"codex", "goose", "cline", "gemini", "qwen"} {
		scans = append(scans, agentUpdateScan(name, "1.0.0", ""))
	}
	results := checkAgentUpdates(context.Background(), scans, agentUpdateTestClient(server))
	for _, scan := range scans {
		if got := results[scan.Name]; got.Err == nil || got.Available || got.Latest != "" || got.Command != "" {
			t.Errorf("%s accepted bad metadata: %+v", scan.Name, got)
		}
	}
}

func TestCheckAgentUpdatesConcurrentCancellation(t *testing.T) {
	started := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- r.URL.Path
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	scans := []AgentScanResult{agentUpdateScan("codex", "1.0.0", ""), agentUpdateScan("qwen", "1.0.0", "")}
	done := make(chan map[string]AgentUpdate, 1)
	go func() {
		done <- checkAgentUpdates(ctx, scans, agentUpdateTestClient(server))
	}()
	for range scans {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("both agents must start their HTTP lookup before cancellation")
		}
	}
	cancel()
	select {
	case results := <-done:
		for _, scan := range scans {
			if got := results[scan.Name]; !errors.Is(got.Err, context.Canceled) || got.Available || got.Command != "" {
				t.Errorf("%s cancellation = %+v", scan.Name, got)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("check did not return after cancellation")
	}
}

func TestAgentVersionPrecedence(t *testing.T) {
	for _, tc := range []struct {
		installed string
		latest    string
		order     int
	}{
		{"1.9.0", "1.10.0", -1},
		{"1.2.3-rc.9", "1.2.3-rc.10", -1},
		{"1.2.3-9", "1.2.3-alpha", -1},
		{"1.2.3-alpha", "1.2.3-alpha.1", -1},
		{"1.2.3-rc.1", "1.2.3", -1},
		{"1.2.3+abc", "v1.2.3+def", 0},
		{"1.3.0-beta", "1.2.9", 1},
		{"99999999999999999999.2.0", "999999999999999999999.0.0", -1},
	} {
		t.Run(tc.installed+"/"+tc.latest, func(t *testing.T) {
			installed, installedOK := parseAgentUpdateVersion(tc.installed)
			latest, latestOK := parseAgentUpdateVersion(tc.latest)
			if !installedOK || !latestOK {
				t.Fatalf("could not parse %q or %q", tc.installed, tc.latest)
			}
			if got := installed.compare(latest); got != tc.order {
				t.Errorf("comparison = %d, want %d", got, tc.order)
			}
		})
	}
	for _, invalid := range []string{"", "1.2", "1.2.3.4", "01.2.3", "1.2.3-beta.01", "1.2.3-", "1.2.3-a_b", "1.2.3+abc..def"} {
		if _, ok := parseAgentUpdateVersion(invalid); ok {
			t.Errorf("parsed invalid SemVer %q", invalid)
		}
	}
}

func TestCheckAgentUpdatesInstallRoutes(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	prefix := filepath.Join(home, "node's prefix")
	brew := filepath.Join(home, "brew")
	agentUpdateExecutable(t, filepath.Join(brew, "bin/brew"))
	claudeNative := agentUpdateLink(t, home, ".local/bin/claude", ".local/share/claude/versions/2.1.300")
	claudeBrew := agentUpdateLink(t, brew, "bin/claude", "Caskroom/claude-code@latest/2.1.300/claude")
	codexNPM := agentUpdateLink(t, prefix, "bin/codex", "lib/node_modules/@openai/codex/bin/codex.js")
	geminiBrew := agentUpdateLink(t, brew, "bin/gemini", "Cellar/gemini-cli/0.69.0/libexec/lib/node_modules/@google/gemini-cli/bundle/gemini.js")
	pinnedGemini := agentUpdateLink(t, home, "pinned-brew/bin/gemini", "pinned-brew/Cellar/gemini-cli/0.69.0/bin/gemini")
	agentUpdateExecutable(t, filepath.Join(home, "pinned-brew/bin/brew"))
	pin := filepath.Join(home, "pinned-brew/var/homebrew/pinned/gemini-cli")
	if err := os.MkdirAll(filepath.Dir(pin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../Cellar/gemini-cli/0.69.0", pin); err != nil {
		t.Fatal(err)
	}
	localGemini := agentUpdateLink(t, home, "workspace/node_modules/.bin/gemini", "workspace/node_modules/@google/gemini-cli/bundle/gemini.js")
	wrongPackage := agentUpdateLink(t, home, "bin/qwen", "lib/node_modules/@other/qwen-code/bin/qwen.js")
	piOld := agentUpdateLink(t, prefix, "bin/pi", "lib/node_modules/@mariozechner/pi-coding-agent/dist/cli.js")
	piProject := agentUpdateLink(t, home, "project/node_modules/.bin/pi", "project/node_modules/@mariozechner/pi-coding-agent/dist/cli.js")
	piNewPrefix := filepath.Join(home, "new-pi-prefix")
	piNew := filepath.Join(piNewPrefix, "lib/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js")
	agentUpdateExecutable(t, piNew)
	opencodeV1 := agentUpdateExecutable(t, filepath.Join(home, ".opencode/bin/opencode"))
	openclaw := agentUpdateLink(t, prefix, "bin/openclaw", "lib/node_modules/openclaw/openclaw.mjs")
	cursor := agentUpdateLink(t, brew, "bin/cursor-agent", "Caskroom/cursor-cli/2026.12.10-abc/dist-package/cursor-agent")
	kimiNative := agentUpdateExecutable(t, filepath.Join(home, ".kimi-code/bin/kimi"))
	ampNative := agentUpdateLink(t, home, ".local/bin/amp", ".amp/bin/amp")
	hermesNative := agentUpdateLink(t, home, ".local/bin/hermes", ".hermes/hermes-agent/.hermes/bin/hermes")
	piNative := agentUpdateLink(t, home, ".local/bin/pi", ".pi/agent/bin/pi")
	agentUpdateExecutable(t, filepath.Join(home, ".pi/agent/install/managed-install.json"))
	brewTapOpencode := agentUpdateLink(t, brew, "bin/opencode-v2", "Cellar/opencode-v2/2.4.0/bin/opencode")
	brewKimi := agentUpdateLink(t, brew, "bin/kimi", "Cellar/kimi-cli/1.51.0/libexec/bin/kimi")
	brewQwen := agentUpdateLink(t, brew, "bin/qwen", "Cellar/qwen-code/0.29.6/libexec/lib/node_modules/@qwen-code/qwen-code/cli-entry.js")
	brewGrok := agentUpdateLink(t, brew, "bin/grok", "Caskroom/grok-build/2.0.10/agent-host-2.0.10-macos-aarch64")
	pinnedAgy := agentUpdateLink(t, home, "pinned-brew/bin/agy", "pinned-brew/Caskroom/antigravity-cli/1.5.27,1234/agy")
	agentUpdateExecutable(t, filepath.Join(home, "pinned-brew/var/homebrew/pinned_casks/antigravity-cli"))
	brewCopilot := agentUpdateLink(t, brew, "bin/copilot", "Caskroom/copilot-cli/1.0.100/copilot")
	prefixWithOtherLauncher := filepath.Join(home, "shared-prefix")
	agentUpdateExecutable(t, filepath.Join(prefixWithOtherLauncher, "bin/codex"))
	directCodex := agentUpdateExecutable(t, filepath.Join(prefixWithOtherLauncher, "lib/node_modules/@openai/codex/bin/codex.js"))
	unknownBrew := agentUpdateLink(t, home, "brew-without-brew/bin/codex", "brew-without-brew/Caskroom/codex/0.170.0/bin/codex")
	brewOldOpencode := agentUpdateLink(t, brew, "bin/opencode", "Cellar/opencode/1.18.0/bin/opencode")
	kimiLegacy := agentUpdateLink(t, home, ".local/bin/kimi", ".local/share/uv/tools/kimi-cli/bin/kimi")
	grokLegacy := agentUpdateLink(t, prefix, "bin/grok", "lib/node_modules/@vibe-kit/grok-cli/dist/index.js")
	grokNative := agentUpdateLink(t, home, ".local/bin/grok", ".grok/downloads/agent-host-2.0.10-macos-aarch64")

	for _, tc := range []struct {
		name, installed, path, url, command string
	}{
		{"claude", "2.1.300", claudeNative, "https://downloads.claude.ai/claude-code-releases/stable", "'" + claudeNative + "' update"},
		{"claude", "2.1.300", claudeBrew, "https://formulae.brew.sh/api/cask/claude-code@latest.json", "'" + brew + "/bin/brew' upgrade --cask claude-code@latest"},
		{"codex", "0.170.0", codexNPM, "https://registry.npmjs.org/@openai%2Fcodex/latest", "npm install -g --prefix '" + home + "/node'\"'\"'s prefix' @openai/codex@9.0.0"},
		{"codex", "0.170.0", directCodex, "https://registry.npmjs.org/@openai%2Fcodex/latest", ""},
		{"codex", "0.170.0", unknownBrew, "https://formulae.brew.sh/api/cask/codex.json", ""},
		{"gemini", "0.69.0", geminiBrew, "https://formulae.brew.sh/api/formula/gemini-cli.json", "'" + brew + "/bin/brew' upgrade --formula gemini-cli"},
		{"gemini", "0.69.0", pinnedGemini, "https://formulae.brew.sh/api/formula/gemini-cli.json", ""},
		{"gemini", "0.69.0", localGemini, "https://registry.npmjs.org/@google%2Fgemini-cli/latest", ""},
		{"qwen", "0.29.0", wrongPackage, "https://registry.npmjs.org/@qwen-code%2Fqwen-code/latest", ""},
		{"pi", "0.73.0", piProject, "https://registry.npmjs.org/@mariozechner%2Fpi-coding-agent/latest", ""},
		{"pi", "0.73.0", piOld, "https://registry.npmjs.org/@mariozechner%2Fpi-coding-agent/latest", "npm install -g --prefix '" + home + "/node'\"'\"'s prefix' @mariozechner/pi-coding-agent@9.0.0"},
		{"pi", "1.8.0", piNew, "https://registry.npmjs.org/@earendil-works%2Fpi-coding-agent/latest", "npm install -g --ignore-scripts --prefix '" + piNewPrefix + "' @earendil-works/pi-coding-agent@9.0.0"},
		{"pi", "1.8.0", piNative, "https://pi.dev/api/installer/releases/latest", "'" + piNative + "' update"},
		{"opencode", "1.18.0", brewOldOpencode, "https://formulae.brew.sh/api/formula/opencode.json", ""},
		{"opencode", "1.18.0", opencodeV1, "https://registry.npmjs.org/opencode-ai/latest", "'" + opencodeV1 + "' upgrade 9.0.0"},
		{"opencode", "2.4.0", brewTapOpencode, "https://api.github.com/repos/anomalyco/opencode/releases/latest", "'" + brew + "/bin/brew' upgrade --formula anomalyco/tap/opencode-v2"},
		{"kimi", "1.51.0", brewKimi, "https://formulae.brew.sh/api/formula/kimi-cli.json", "'" + brew + "/bin/brew' upgrade --formula kimi-cli"},
		{"qwen", "0.29.6", brewQwen, "https://formulae.brew.sh/api/formula/qwen-code.json", "'" + brew + "/bin/brew' upgrade --formula qwen-code"},
		{"grok", "2.0.10", brewGrok, "https://formulae.brew.sh/api/cask/grok-build.json", "'" + brew + "/bin/brew' upgrade --cask grok-build"},
		{"agy", "1.5.27", pinnedAgy, "https://formulae.brew.sh/api/cask/antigravity-cli.json", ""},
		{"copilot", "1.0.100", brewCopilot, "https://formulae.brew.sh/api/cask/copilot-cli.json", "'" + brew + "/bin/brew' upgrade --cask --greedy copilot-cli"},
		{"openclaw", "1.0.0", openclaw, "https://registry.npmjs.org/openclaw/latest", "env NPM_CONFIG_PREFIX='" + home + "/node'\"'\"'s prefix' '" + home + "/node'\"'\"'s prefix/bin/openclaw' update"},
		{"amp", "0.0.1700000000-gcccaab", ampNative, "https://static.ampcode.com/cli/cli-version.txt", "'" + ampNative + "' update"},
		{"hermes", "1.0.0", hermesNative, "https://api.github.com/repos/NousResearch/hermes-agent/releases/latest", "'" + hermesNative + "' update"},
		{"cursor-agent", "2026.12.10-abc", cursor, "https://formulae.brew.sh/api/cask/cursor-cli.json", "'" + brew + "/bin/brew' upgrade --cask cursor-cli"},
		{"kimi", "2.9.0", kimiNative, "https://cdn.kimi.com/kimi-code/latest", "'" + kimiNative + "' upgrade"},
		{"kimi", "1.51.0", kimiLegacy, "https://pypi.org/pypi/kimi-cli/json", ""},
		{"grok", "0.0.33", grokLegacy, "https://registry.npmjs.org/@vibe-kit%2Fgrok-cli/latest", "npm install -g --prefix '" + home + "/node'\"'\"'s prefix' @vibe-kit/grok-cli@9.0.0"},
		{"grok", "2.0.10", grokNative, "https://x.ai/cli/unified/latest", "'" + grokNative + "' update"},
		{"grok", "1.0.92", "/somewhere/grok", "", ""},
	} {
		t.Run(tc.name+"/"+tc.installed, func(t *testing.T) {
			route := agentUpdateRouteFor(agentUpdateScan(tc.name, tc.installed, tc.path))
			if got := route.source.url; got != tc.url {
				t.Errorf("source = %q, want %q", got, tc.url)
			}
			if got := route.commandFor("9.0.0"); got != tc.command {
				t.Errorf("command = %q, want %q", got, tc.command)
			}
		})
	}
}

func agentUpdateScan(name, version, path string) AgentScanResult {
	entry, ok := LookupCatalogEntry(name)
	if !ok {
		entry = AgentCatalogEntry{Name: name, Bin: name}
	}
	return AgentScanResult{AgentCatalogEntry: entry, Installed: true, BinPath: path, Version: version}
}

func agentUpdateTestClient(server *httptest.Server) *http.Client {
	client := server.Client()
	client.Transport = agentUpdateRoundTripper(func(req *http.Request) (*http.Response, error) {
		local := req.Clone(req.Context())
		local.Host = req.URL.Host
		local.URL.Scheme = "http"
		local.URL.Host = server.Listener.Addr().String()
		resp, err := http.DefaultTransport.RoundTrip(local)
		if resp != nil {
			resp.Request = req
		}
		return resp, err
	})
	return client
}

type agentUpdateRoundTripper func(*http.Request) (*http.Response, error)

func (f agentUpdateRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func agentUpdateExecutable(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func agentUpdateLink(t *testing.T, root, name, target string) string {
	t.Helper()
	path := filepath.Join(root, name)
	agentUpdateExecutable(t, filepath.Join(root, target))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, target), path); err != nil {
		t.Fatal(err)
	}
	return path
}
