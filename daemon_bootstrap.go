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
	"strings"
	"syscall"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/server"
)

// resolveRepoDir 确定工作目录：显式 -repo 优先，否则沿 cwd 向上探测 git 根目录，
// 不在 git 仓库中则原样使用 cwd（绝不自动 git init）。
func resolveRepoDir(flagRepo string) string {
	dir := strings.TrimSpace(flagRepo)
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "."
		}
		dir = cwd
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if root, ok := engine.DetectGitRoot(dir); ok {
		return root
	}
	return dir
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

func buildDaemonComponents(repoDir, listenAddr string) (*engine.Orchestrator, *engine.WorkspaceManager, error) {
	orch, err := engine.New(repoDir)
	if err != nil {
		return nil, nil, err
	}
	base := engine.DemoBaseDir()
	if _, err := engine.WriteDemoAgent(base); err != nil {
		log.Printf("hivetty: 写入 demo-agent 失败（非致命）: %v", err)
	}
	agents := engine.DefaultAgents(base)
	wm := engine.NewWorkspaceManager(orch, agents)
	wm.SetDaemonAddr(listenAddr)
	return orch, wm, nil
}

// runDaemonMode 以无头常驻 daemon 形态运行（供 `hivetty -daemon` 使用）。
func runDaemonMode(addr, repoFlag string) error {
	listenAddr := normalizeListenAddr(addr)
	repoDir := resolveRepoDir(repoFlag)
	orch, wm, err := buildDaemonComponents(repoDir, listenAddr)
	if err != nil {
		return err
	}
	defer wm.CloseAll()

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           server.NewStandaloneMux(orch, wm),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("hivettyd: 监听 %s（dir=%s, git=%v）", listenAddr, repoDir, orch.IsGitRepo())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

// ensureDaemon 确保本地或远端 daemon 可达：
//  1. 先探活 /healthz，已运行则直接复用（关窗后重开秒恢复）
//  2. 未运行且为本机回环地址时，优先以脱离进程（setsid）方式拉起自身 `-daemon`，
//     使终端会话在关闭 GUI 后依然存活
//  3. 若脱离拉起失败（例如 go run 临时产物等），降级为进程内嵌 daemon
func ensureDaemon(cli *client.Client, addr, repoDir string, autostart bool) (func(), error) {
	if _, err := cli.HealthInfo(); err == nil {
		return nil, nil
	}
	listenAddr := normalizeListenAddr(addr)
	if !autostart || !isLoopbackAddr(listenAddr) {
		return nil, fmt.Errorf("daemon 未运行（%s）", listenAddr)
	}

	if err := spawnDetachedDaemon(listenAddr, repoDir); err == nil {
		deadline := time.Now().Add(2500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if _, herr := cli.HealthInfo(); herr == nil {
				return nil, nil
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	return startEmbeddedDaemon(listenAddr, repoDir)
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
	logFile, err := os.OpenFile(filepath.Join(logDir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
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
	orch, wm, err := buildDaemonComponents(repoDir, addr)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		wm.CloseAll()
		return nil, err
	}
	srv := &http.Server{
		Handler:           server.NewStandaloneMux(orch, wm),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("hivetty: 内嵌 daemon 异常退出: %v", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		wm.CloseAll()
	}, nil
}
