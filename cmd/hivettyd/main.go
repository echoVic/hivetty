// hivettyd — hivetty 的 headless daemon。
//
// 以 HTTP / WebSocket API 暴露工作区与引擎能力，不依赖任何 GUI：
//   - REST：工作区、终端管理、Agent 列表、Diff / 评审 / 回传 / 合并
//   - WebSocket：终端 PTY 双向字节流
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/echoVic/hivetty/engine"
	"github.com/echoVic/hivetty/engine/vtscreen"
	"github.com/echoVic/hivetty/remote"
	"github.com/echoVic/hivetty/server"
)

var (
	port      = flag.Int("port", 18080, "监听端口（仅绑定 127.0.0.1）")
	repo      = flag.String("repo", "", "自定义仓库目录（空则使用演示仓库）")
	demo      = flag.Bool("demo", false, "启动时自动初始化演示仓库并创建两个 demo worktree 工作区")
	stateFile = flag.String("state", "", "daemon 持久化状态文件路径（默认自动按端口保存，-demo 模式禁用）")
	noRestore = flag.Bool("no-restore", false, "启动时不自动恢复持久化工作区")
)

// agentFlag 收集可重复的 -agent 参数（自定义 agent 注册）。
type agentFlag struct{ specs []string }

func (f *agentFlag) String() string { return strings.Join(f.specs, ",") }
func (f *agentFlag) Set(v string) error {
	f.specs = append(f.specs, v)
	return nil
}

func main() {
	var customAgents agentFlag
	var agentEnvFlag agentFlag
	flag.Var(&customAgents, "agent", "注册自定义 CLI agent：name=bin[:arg[:arg…]]（可重复）")
	flag.Var(&agentEnvFlag, "agentenv", "给已注册 CLI agent 注入环境变量：name=KEY=VAL（可重复，多个变量写多条；真实 agent 用它们直连自定义端点，如 claude=ANTHROPIC_BASE_URL=http://127.0.0.1:9101）")
	flag.Parse()

	repoDir := strings.TrimSpace(*repo)
	if repoDir != "" {
		repoDir = engine.ExpandHomePath(repoDir)
	} else if !*demo {
		if cwd, err := os.Getwd(); err == nil && cwd != "" && cwd != "/" {
			if root, ok := engine.DetectMainGitRoot(cwd); ok {
				repoDir = root
			} else {
				repoDir = cwd
			}
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			repoDir = home
		}
	}

	orch, err := engine.New(repoDir)
	if err != nil {
		log.Fatalf("hivettyd: %v", err)
	}

	base := engine.DemoBaseDir()
	if repoDir != "" {
		// -repo 指定主仓库目录：演示环境根目录取其父目录，保证 worktree 相邻
		base = filepath.Dir(repoDir)
	}
	if *demo {
		// 仅 -demo 模式写入内嵌的 demo-agent.sh 并注册 demo agent。
		if _, err := engine.WriteDemoAgent(base); err != nil {
			log.Fatalf("hivettyd: 写入 demo-agent.sh: %v", err)
		}
	}
	agents, err := buildAgents(base, *demo, customAgents.specs, agentEnvFlag.specs)
	if err != nil {
		log.Fatalf("hivettyd: %v", err)
	}
	log.Printf("hivettyd: 已注册 agents: %s", agentNames(agents))

	// 先占住端口再恢复：恢复可能要好几秒，这时连上来的等着就行；端口已经有 daemon 在用时，
	// 也不会先把同一批会话再恢复一遍。
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("hivettyd: %v", err)
	}

	if err := vtscreen.Register(); err != nil {
		log.Printf("hivettyd: libghostty-vt 屏幕快照不可用，回退为 raw scrollback: %v", err)
	}

	wm := engine.NewWorkspaceManager(orch, agents)
	wm.SetDaemonAddr(addr)
	defer wm.CloseAll()

	if !*demo {
		stPath := strings.TrimSpace(*stateFile)
		if stPath == "" && os.Getenv("HIVETTY_NO_STATE") != "1" {
			stPath = engine.DefaultDaemonStatePath(addr)
		}
		if stPath != "" {
			wm.SetStatePath(stPath)
			if !*noRestore {
				if n, rerr := wm.Restore(); rerr != nil {
					log.Printf("hivettyd: 恢复持久化工作区失败: %v", rerr)
				} else if n > 0 {
					log.Printf("hivettyd: 已恢复 %d 个持久化工作区", n)
				}
			}
		}
	}

	if *demo {
		if err := orch.InitDemoRepo(); err != nil {
			log.Fatalf("hivettyd: 初始化演示仓库: %v", err)
		}
		for _, spec := range []struct{ name, branch string }{
			{name: "修复登录 Bug", branch: "feat/demo-1"},
			{name: "新增支付回调", branch: "feat/demo-2"},
		} {
			ws, err := wm.Create(engine.CreateWorkspaceRequest{
				Name:   spec.name,
				Branch: spec.branch,
				Agent:  "demo",
				Kind:   engine.WorkspaceKindWorktree,
			})
			if err != nil {
				log.Fatalf("hivettyd: 创建演示工作区 %s: %v", spec.name, err)
			}
			log.Printf("hivettyd: 已启动演示工作区 %s（%s，worktree %s）", ws.ID, ws.Name, ws.Branch)
		}
	} else {
		log.Printf("hivettyd: 等待 API 调用（repo=%s）", orch.RepoDir())
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("hivettyd: 监听 %s", addr)
	var extra []func(*http.ServeMux)
	gw := remote.StartForDaemon(ctx, wm, addr, "hivettyd")
	wm.StartKeepAwake(ctx, gw.KeepAwakeLinger)
	if gw != nil {
		extra = append(extra, gw.RegisterLocalRoutes)
	}
	srv := &http.Server{
		Handler:           server.NewStandaloneMux(orch, wm, extra...),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	case err := <-errCh:
		if err != nil {
			log.Fatal(err)
		}
	}
}

// buildAgents 合并内置注册表（按需包含 demo + PATH 探测的真实 agent）与 -agent 自定义项，
// 并应用 -agentenv 注入的环境变量（name=KEY=VAL，按 agent 名匹配）。
func buildAgents(baseDir string, includeDemo bool, specs []string, envSpecs []string) ([]engine.Agent, error) {
	agents := engine.DefaultAgents(baseDir)
	if includeDemo {
		agents = append(agents, engine.DemoAgent(baseDir))
	}
	byName := make(map[string]bool, len(agents))
	for _, a := range agents {
		byName[a.Name] = true
	}
	for _, s := range specs {
		a, err := engine.ParseAgentSpec(s)
		if err != nil {
			return nil, err
		}
		if byName[a.Name] {
			return nil, fmt.Errorf("hivettyd: agent %q 已注册，不能覆盖", a.Name)
		}
		agents = append(agents, a)
		byName[a.Name] = true
	}
	// 应用 -agentenv：name=KEY=VAL
	envIdx := make(map[string]int, len(agents)) // name -> agents 下标
	for i, a := range agents {
		envIdx[a.Name] = i
	}
	for _, s := range envSpecs {
		name, kv, ok := strings.Cut(s, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("hivettyd: -agentenv %q 无效，格式应为 name=KEY=VAL", s)
		}
		key, val, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("hivettyd: -agentenv %q 无效，格式应为 name=KEY=VAL", s)
		}
		idx, ok := envIdx[name]
		if !ok {
			return nil, fmt.Errorf("hivettyd: -agentenv 指定的 agent %q 未注册", name)
		}
		agents[idx].Env = append(agents[idx].Env, key+"="+val)
	}
	return agents, nil
}

func agentNames(agents []engine.Agent) string {
	names := make([]string, 0, len(agents))
	for _, a := range agents {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}
