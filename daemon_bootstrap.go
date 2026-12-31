package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/engine/vtscreen"
	"github.com/echoVic/hivetty/remote"
	"github.com/echoVic/hivetty/server"
)

var bootstrapEnvOnce sync.Once

// bootstrapProcessEnv 在 macOS Finder 双击启动 .app（PATH 只有基础系统目录、cwd 为 /）时，
// 从用户登录 shell 同步完整 PATH 并补充常见开发者工具目录，确保 git / claude / codex / opencode 可被探测。
func bootstrapProcessEnv() {
	bootstrapEnvOnce.Do(func() {
		if runtime.GOOS != "darwin" || os.Getenv("HIVETTY_SKIP_SHELL_PATH") == "1" {
			return
		}
		if exe, err := os.Executable(); err == nil && strings.HasSuffix(filepath.Base(exe), ".test") {
			return
		}
		sanitizeInheritedTerminalEnv()
		curPath := os.Getenv("PATH")
		shouldProbe := isAppBundleProcess() || !pathContainsDeveloperBins(curPath)
		shellPath := ""
		if shouldProbe {
			shellPath = readLoginShellPath(engine.DefaultShell(), 1500*time.Millisecond)
		}
		var extras []string
		if shellPath != "" {
			extras = append(extras, strings.Split(shellPath, string(os.PathListSeparator))...)
		}
		extras = append(extras, existingDirEntries(commonDeveloperPathDirs())...)
		merged := mergePathEntries(curPath, extras...)
		if merged != "" && merged != curPath {
			_ = os.Setenv("PATH", merged)
		}
	})
}

func isAppBundleProcess() bool {
	exe, err := engine.ProgramPath()
	if err != nil {
		return false
	}
	return strings.Contains(filepath.ToSlash(exe), ".app/Contents/MacOS/")
}

func pathContainsDeveloperBins(pathEnv string) bool {
	for _, entry := range filepath.SplitList(pathEnv) {
		c := filepath.Clean(strings.TrimSpace(entry))
		if c == "/opt/homebrew/bin" || c == "/usr/local/bin" {
			return true
		}
	}
	return false
}

func commonDeveloperPathDirs() []string {
	dirs := []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
		"/usr/local/sbin",
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".claude", "local"),
			filepath.Join(home, "go", "bin"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
		)
	}
	dirs = append(dirs, "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	return dirs
}

func existingDirEntries(dirs []string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

func readLoginShellPath(shellBin string, timeout time.Duration) string {
	shellBin = strings.TrimSpace(shellBin)
	if shellBin == "" {
		return ""
	}
	const marker = "__HIVETTY_PATH__"
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var args []string
	switch filepath.Base(shellBin) {
	case "zsh", "bash", "fish":
		args = []string{"-l", "-c", fmt.Sprintf("printf '%s%%s%s' \"$PATH\"", marker, marker)}
	default:
		args = []string{"-c", fmt.Sprintf("printf '%s%%s%s' \"$PATH\"", marker, marker)}
	}
	cmd := exec.CommandContext(ctx, shellBin, args...)
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	s := string(out)
	start := strings.Index(s, marker)
	if start < 0 {
		return ""
	}
	s = s[start+len(marker):]
	end := strings.Index(s, marker)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(s[:end])
}

func isForeignShimPathDir(p string) bool {
	norm := strings.TrimRight(strings.ToLower(filepath.ToSlash(strings.TrimSpace(p))), "/")
	if norm == "" {
		return false
	}
	return strings.Contains(norm, "/cmux-cli-shims") ||
		strings.Contains(norm, "/.cmuxterm/") ||
		strings.HasSuffix(norm, "/.cmuxterm") ||
		strings.HasSuffix(norm, "/cmux.app/contents/resources/bin")
}

func sanitizeInheritedTerminalEnv() {
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		switch {
		case strings.HasPrefix(k, "CMUX_"), strings.HasPrefix(k, "GHOSTTY_"), strings.HasPrefix(k, "HERDR_"):
			_ = os.Unsetenv(k)
		case k == "TMUX" || k == "TMUX_PANE" || k == "TERM_PROGRAM_VERSION":
			_ = os.Unsetenv(k)
		case k == "TERMINFO":
			low := strings.ToLower(filepath.ToSlash(v))
			if strings.Contains(low, "cmux.app") || strings.Contains(low, "ghostty.app") {
				_ = os.Unsetenv(k)
			}
		}
	}
	curPath := os.Getenv("PATH")
	cleaned := mergePathEntries(curPath)
	if cleaned != curPath {
		_ = os.Setenv("PATH", cleaned)
	}
}

func mergePathEntries(curPath string, extras ...string) string {
	seen := make(map[string]struct{})
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if p != "/" {
			p = strings.TrimRight(p, string(os.PathSeparator))
		}
		if isForeignShimPathDir(p) {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, p := range filepath.SplitList(curPath) {
		add(p)
	}
	for _, p := range extras {
		add(p)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// filterMacOSLaunchArgs 过滤 macOS LaunchServices 注入的 -psn_* 参数，避免 flag.Parse() 报错。
func filterMacOSLaunchArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "-psn_") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func isUsableDir(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func resolveStartDir(flagRepo, cwd, homeDir, lastDir string) string {
	dir := engine.ExpandHomePath(strings.TrimSpace(flagRepo))
	if dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
		if root, ok := engine.DetectMainGitRoot(dir); ok {
			return root
		}
		return dir
	}

	cwd = strings.TrimSpace(cwd)
	badCwd := cwd == "" || cwd == "/" || strings.Contains(filepath.ToSlash(cwd), ".app/Contents")
	if badCwd {
		lastDir = engine.ExpandHomePath(strings.TrimSpace(lastDir))
		if isUsableDir(lastDir) {
			cwd = lastDir
		} else if isUsableDir(homeDir) {
			cwd = homeDir
		} else {
			return "."
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	if root, ok := engine.DetectMainGitRoot(cwd); ok {
		return root
	}
	return cwd
}

// resolveRepoDir 确定启动工作目录：显式 -repo 优先，若 Finder 双击导致 cwd 为 / 或 .app 内部，
// 则依次回退到上次活跃目录与 $HOME；在 git 仓库内自动定位主仓库根目录（绝不自动 git init）。
func resolveRepoDir(flagRepo, layoutPath string) string {
	cwd, _ := os.Getwd()
	homeDir, _ := os.UserHomeDir()
	lastDir := readLastWorkspaceDir(layoutPath)
	return resolveStartDir(flagRepo, cwd, homeDir, lastDir)
}

func normalizeListenAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	if addr == "" {
		return "127.0.0.1:18080"
	}
	return addr
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(normalizeListenAddr(addr))
	if err != nil {
		host = normalizeListenAddr(addr)
	}
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1", "":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// handoff 非空表示这是升级交接后的新 daemon：工作区按交接内容重建，终端接回仍在运行的进程。
func buildDaemonComponents(repoDir, listenAddr string, handoff *engine.DaemonHandoff) (*engine.Orchestrator, *engine.WorkspaceManager, error) {
	if err := vtscreen.Register(); err != nil {
		log.Printf("hivettyd: libghostty-vt 屏幕快照不可用，回退为 raw scrollback: %v", err)
	}
	orch, err := engine.New(repoDir)
	if err != nil {
		return nil, nil, err
	}
	agents := engine.DefaultAgents("")
	wm := engine.NewWorkspaceManager(orch, agents)
	wm.SetDaemonAddr(listenAddr)
	if stPath := daemonStatePath(listenAddr); stPath != "" {
		wm.SetStatePath(stPath)
		if handoff != nil {
			n, adopted, rerr := wm.RestoreHandoff(handoff)
			log.Printf("hivettyd: 升级交接完成：恢复 %d 个工作区，接回 %d/%d 个终端（err=%v）", n, adopted, len(handoff.Terminals), rerr)
		} else if n, rerr := wm.Restore(); rerr != nil {
			log.Printf("hivettyd: 恢复持久化工作区失败: %v", rerr)
		} else if n > 0 {
			log.Printf("hivettyd: 已恢复 %d 个持久化工作区", n)
		}
	}
	return orch, wm, nil
}

// daemonStatePath 返回 daemon 的状态文件，空表示不保存也不恢复。go test 进程里不碰真的，测试可以换成自己的。
var daemonStatePath = func(listenAddr string) string {
	if isGoTestDaemon() || os.Getenv("HIVETTY_NO_STATE") == "1" {
		return ""
	}
	return engine.DefaultDaemonStatePath(listenAddr)
}

func isGoTestDaemon() bool {
	if len(os.Args) > 0 && strings.HasSuffix(filepath.Base(os.Args[0]), ".test") {
		return true
	}
	if exe, err := os.Executable(); err == nil && strings.HasSuffix(filepath.Base(exe), ".test") {
		return true
	}
	return false
}

// remoteRoutes 启动远程网关并返回它的本机管理路由；go test 进程里不启动，避免读写真实配置目录。
func remoteRoutes(ctx context.Context, wm *engine.WorkspaceManager, listenAddr string) []func(*http.ServeMux) {
	if isGoTestDaemon() {
		return nil
	}
	gw := remote.StartForDaemon(ctx, wm, listenAddr, applicationVersion())
	wm.StartKeepAwake(ctx, gw.KeepAwakeLinger)
	if gw == nil {
		return nil
	}
	return []func(*http.ServeMux){gw.RegisterLocalRoutes}
}

// runDaemonMode 以无头常驻 daemon 形态运行（供 `hivetty -daemon` 使用）。
func runDaemonMode(addr, repoFlag string) error {
	listenAddr := normalizeListenAddr(addr)
	repoDir := resolveRepoDir(repoFlag, defaultLayoutPath(listenAddr))
	// 升级交接：上一个版本的 daemon exec 成了本进程，把终端和监听端口留了下来。
	taken := takeDaemonHandoff(listenAddr)
	var engineHandoff *engine.DaemonHandoff
	if taken != nil {
		engineHandoff = taken.Engine
	}
	// 先占住端口再恢复：恢复可能要好几秒，这时连上来的等着就行；端口已经有 daemon 在用时，
	// 也不会先把同一批会话再恢复一遍。
	ln, err := daemonListener(listenAddr, taken)
	if err != nil {
		return err
	}
	defer ln.Close()
	if exe, err := os.Executable(); err == nil {
		removeOldDaemonCopies(listenAddr, exe)
	}
	orch, wm, err := buildDaemonComponents(repoDir, listenAddr, engineHandoff)
	if err != nil {
		return err
	}
	defer wm.CloseAll()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	upgrades := make(chan daemonUpgradeRequest)
	exeAtStart := statOwnExecutable()
	server.SetHealthInfo(func() map[string]any {
		return map[string]any{
			"version": applicationVersion(), "handoff": engine.HandoffVersion, "pid": os.Getpid(),
			"exe_changed": exeAtStart.changed(), "exe": exeAtStart.path, "own_copy": runsFromOwnCopy(),
		}
	})
	routes := append(remoteRoutes(ctx, wm, listenAddr), daemonUpgradeRoute(upgrades))
	srv := &http.Server{
		Handler:           server.NewStandaloneMux(orch, wm, routes...),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("hivettyd: 监听 %s（dir=%s, git=%v, version=%s）", listenAddr, repoDir, orch.IsGitRepo(), applicationVersion())
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	for {
		select {
		case <-ctx.Done():
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			return srv.Shutdown(shutCtx)
		case err := <-errCh:
			return err
		case req := <-upgrades:
			// 成功时本进程已被新程序替换，不会走到下一行。
			err := execNewDaemon(wm, ln, listenAddr, req.exe)
			log.Printf("hivettyd: 升级交接没有成功，继续运行: %v", err)
			req.reply <- err
		}
	}
}

// ensureDaemon 确保本地或远端 daemon 可达：
//  1. 先探活 /healthz，已运行则直接复用（关窗后重开秒恢复）
//  2. 未运行且为本机回环地址时，拉起自身 `-daemon`，使终端会话在关闭 GUI 后依然存活：
//     macOS 上交给 launchd，其它系统以脱离会话的子进程（setsid）方式
//  3. 若脱离拉起失败（例如 go run 临时产物等），降级为进程内嵌 daemon；系统服务还在跑它就接着等
func ensureDaemon(cli *client.Client, addr, repoDir string, autostart bool) (func(), error) {
	if _, err := cli.HealthInfo(); err == nil {
		return nil, nil
	}
	listenAddr := normalizeListenAddr(addr)
	if !autostart || !isLoopbackAddr(listenAddr) {
		return nil, fmt.Errorf("daemon 未运行（%s）", listenAddr)
	}

	if err := spawnDetachedDaemon(listenAddr, repoDir); err == nil {
		// 更新后第一次启动要让系统扫描新文件，会话多时还要一个个恢复，都可能超过 2.5 秒。
		// 这时在界面进程里另起一个 daemon 只会更糟：退出应用时会话跟着全没了。
		up := func() bool { _, err := cli.HealthInfo(); return err == nil }
		running := func() bool { return daemonServiceRunning(listenAddr) }
		if waitDaemonUp(up, running, 2500*time.Millisecond, 30*time.Second) {
			return nil, nil
		}
	}

	return startEmbeddedDaemon(listenAddr, repoDir)
}

// waitDaemonUp 等到 up 报告 daemon 起来了。过了 patience 还没起来时，只要 running 说系统服务还在跑它，
// 就接着等，最多等 limit。
func waitDaemonUp(up, running func() bool, patience, limit time.Duration) bool {
	start := time.Now()
	for !up() {
		if waited := time.Since(start); waited >= limit || waited >= patience && !running() {
			return false
		}
		time.Sleep(min(50*time.Millisecond, patience))
	}
	return true
}

func spawnDetachedDaemon(addr, repoDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	logDir := filepath.Join(cacheDir, "hivetty")
	_ = os.MkdirAll(logDir, 0o755)
	logPath := filepath.Join(logDir, "daemon.log")

	// macOS 上交给 launchd 启动，退出 GUI 时系统不会把 daemon 当成 GUI 的残留进程一起杀掉。
	if err := spawnDaemonService(exe, addr, repoDir, logPath); err == nil {
		return nil
	} else if !errors.Is(err, errors.ErrUnsupported) {
		log.Printf("hivetty: 通过系统服务启动 daemon 失败，改为直接启动: %v", err)
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "-daemon", "-addr", addr, "-repo", repoDir)
	cmd.Dir = repoDir
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachSysProcAttr()
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()
	go func() { _ = cmd.Wait() }()
	return nil
}

func startEmbeddedDaemon(addr, repoDir string) (func(), error) {
	ln, err := net.Listen("tcp", addr) // 先占住端口再恢复，和 runDaemonMode 一样
	if err != nil {
		return nil, err
	}
	orch, wm, err := buildDaemonComponents(repoDir, addr, nil)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{
		Handler:           server.NewStandaloneMux(orch, wm, remoteRoutes(ctx, wm, addr)...),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("hivetty: 内嵌 daemon 异常退出: %v", err)
		}
	}()
	return func() {
		cancel()
		ctx, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelShutdown()
		_ = srv.Shutdown(ctx)
		wm.CloseAll()
	}, nil
}
