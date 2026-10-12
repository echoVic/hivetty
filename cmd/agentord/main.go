// agentord — agentor 的 headless daemon。
//
// 以 HTTP/SSE API 暴露引擎能力，不依赖任何 GUI：
//   - REST：任务列表 / 详情 / 启动 / 停止
//   - SSE：任务实时输出流
//
// 默认以 --demo 模式启动：自动初始化演示仓库并并行拉起两个 demo-agent。
// 这也是"API-first"定位的关键组件：CI、命令行、其他产品都可以通过它驱动 agent 编排。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentor/engine"
)

var (
	port = flag.Int("port", 18080, "监听端口（仅绑定 127.0.0.1）")
	repo = flag.String("repo", "", "自定义仓库目录（空则使用演示仓库）")
	demo = flag.Bool("demo", true, "启动时自动初始化演示仓库并并行启动两个 demo-agent")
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
	var apiAgentsFlag agentFlag
	var agentEnvFlag agentFlag
	flag.Var(&customAgents, "agent", "注册自定义 CLI agent：name=bin[:arg[:arg…]]（可重复）")
	flag.Var(&agentEnvFlag, "agentenv", "给已注册 CLI agent 注入环境变量：name=KEY=VAL（可重复，多个变量写多条；真实 agent 用它们直连自定义端点，如 claude=ANTHROPIC_BASE_URL=http://127.0.0.1:9101）")
	flag.Var(&apiAgentsFlag, "apiagent", "注册内置 lightweight agent：name=protocol:model:baseURL（可重复，协议 openai|anthropic；key 从 AGENTOR_API_KEY 或 AGENTOR_<NAME>_API_KEY 读取）")
	flag.Parse()

	orch, err := engine.New(*repo)
	if err != nil {
		log.Fatalf("agentord: %v", err)
	}
	runner := engine.NewRunner()

	base := engine.DemoBaseDir()
	if *repo != "" {
		// -repo 指定主仓库目录：演示环境根目录取其父目录，保证 worktree 相邻
		base = filepath.Dir(*repo)
	}
	agents, err := buildAgents(base, customAgents.specs, agentEnvFlag.specs)
	if err != nil {
		log.Fatalf("agentord: %v", err)
	}
	apiAgents, err := buildAPIAgents(apiAgentsFlag.specs)
	if err != nil {
		log.Fatalf("agentord: %v", err)
	}
	log.Printf("agentord: 已注册 agents: %s（含 API：%s）", agentNames(agents), apiAgentNames(apiAgents))

	if *demo {
		tasks, err := engine.SetupDemoTasksIn(base)
		if err != nil {
			log.Fatalf("agentord: 初始化演示任务: %v", err)
		}
		for _, tk := range tasks {
			if err := runner.Add(tk); err != nil {
				log.Fatalf("agentord: 登记任务 %s: %v", tk.ID, err)
			}
			if err := runner.Start(tk.ID); err != nil {
				log.Fatalf("agentord: 启动任务 %s: %v", tk.ID, err)
			}
			log.Printf("agentord: 已启动 %s（%s，worktree %s）", tk.ID, tk.Name, tk.Branch)
		}
	} else {
		log.Printf("agentord: 非 demo 模式，等待 API 调用（repo=%s）", orch.RepoDir())
	}

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	log.Printf("agentord: 监听 %s", addr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           newMux(orch, runner, agents, apiAgents),
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// buildAgents 合并内置注册表（demo + PATH 探测的真实 agent）与 -agent 自定义项，
// 并应用 -agentenv 注入的环境变量（name=KEY=VAL，按 agent 名匹配）。
func buildAgents(baseDir string, specs []string, envSpecs []string) ([]engine.Agent, error) {
	agents := engine.DefaultAgents(baseDir)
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
			return nil, fmt.Errorf("agentord: agent %q 已注册，不能覆盖", a.Name)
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
			return nil, fmt.Errorf("agentord: -agentenv %q 无效，格式应为 name=KEY=VAL", s)
		}
		key, val, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("agentord: -agentenv %q 无效，格式应为 name=KEY=VAL", s)
		}
		idx, ok := envIdx[name]
		if !ok {
			return nil, fmt.Errorf("agentord: -agentenv 指定的 agent %q 未注册", name)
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

// buildAPIAgents 解析 -apiagent 规格并绑定 API key：
// 优先 AGENTOR_<NAME>_API_KEY，否则 AGENTOR_API_KEY（通用）。key 缺失时
// agent 仍注册（列表可见），但 Available=false 提示补 key。
func buildAPIAgents(specs []string) ([]engine.APIAgent, error) {
	out := make([]engine.APIAgent, 0, len(specs))
	byName := make(map[string]bool, len(specs))
	for _, s := range specs {
		ag, err := engine.ParseAPIAgentSpec(s)
		if err != nil {
			return nil, err
		}
		if byName[ag.Name] {
			return nil, fmt.Errorf("agentord: API agent %q 重复注册", ag.Name)
		}
		byName[ag.Name] = true
		if k := os.Getenv(ag.EnvKeyName()); k != "" {
			ag.APIKey = k
		} else if k := os.Getenv("AGENTOR_API_KEY"); k != "" {
			ag.APIKey = k
		}
		if ag.APIKey == "" {
			log.Printf("agentord: API agent %q 未配置 key（设 %s 或 AGENTOR_API_KEY），注册为不可用", ag.Name, ag.EnvKeyName())
		}
		out = append(out, ag)
	}
	return out, nil
}

func apiAgentNames(agents []engine.APIAgent) string {
	if len(agents) == 0 {
		return "（无）"
	}
	names := make([]string, 0, len(agents))
	for _, a := range agents {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

func allAgentNames(agents []engine.Agent, apiAgents []engine.APIAgent) string {
	names := make([]string, 0, len(agents)+len(apiAgents))
	for _, a := range agents {
		names = append(names, a.Name)
	}
	for _, a := range apiAgents {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

// ---------- HTTP 层 ----------

type taskJSON struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Branch   string        `json:"branch"`
	Dir      string        `json:"dir"`
	Status   engine.Status `json:"status"`
	ExitCode int           `json:"exitCode"`
	Review   engine.Review `json:"review"`
}

func toJSON(st engine.TaskInfo) taskJSON {
	return taskJSON{
		ID:       st.ID,
		Name:     st.Name,
		Branch:   st.Branch,
		Dir:      filepath.Base(st.Dir),
		Status:   st.Status,
		ExitCode: st.ExitCode,
	}
}

// withReview 给 taskJSON 补上评审状态。
func withReview(tj taskJSON, rv engine.Review) taskJSON {
	tj.Review = rv
	return tj
}

// agentView 是 CLI/内置 lightweight 两类 agent 的统一对外视图（API key 永不上传）。
type agentView struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"` // cli | builtin
	Bin       string   `json:"bin,omitempty"`
	Args      []string `json:"args,omitempty"`
	Desc      string   `json:"desc,omitempty"`
	Protocol  string   `json:"protocol,omitempty"`
	BaseURL   string   `json:"baseUrl,omitempty"`
	Model     string   `json:"model,omitempty"`
	HasKey    bool     `json:"hasKey,omitempty"`
	Available bool     `json:"available"`
}

func toAgentView(a engine.Agent) agentView {
	info := a.Info()
	return agentView{
		Name: info.Name, Type: "cli", Bin: info.Bin, Args: info.Args,
		Desc: info.Desc, Available: info.Available,
	}
}

func toAPIAgentView(a engine.APIAgent) agentView {
	info := a.Info()
	return agentView{
		Name: info.Name, Type: "builtin", Desc: info.Desc,
		Protocol: info.Protocol, BaseURL: info.BaseURL, Model: info.Model,
		HasKey: info.HasKey, Available: info.Available,
	}
}

func newMux(orch *engine.Orchestrator, runner *engine.Runner, agents []engine.Agent, apiAgents []engine.APIAgent) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"repo":%q}`, orch.RepoDir())
	})

	// ── agent 注册表 ──
	// GET /api/agents 列出已注册 agent（CLI + API，含可用性，供 UI/CLI 选择）
	agentByName := make(map[string]engine.Agent, len(agents))
	for _, a := range agents {
		agentByName[a.Name] = a
	}
	apiAgentByName := make(map[string]engine.APIAgent, len(apiAgents))
	for _, a := range apiAgents {
		apiAgentByName[a.Name] = a
	}
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) {
		out := make([]agentView, 0, len(agents)+len(apiAgents))
		for _, a := range agents {
			out = append(out, toAgentView(a))
		}
		for _, a := range apiAgents {
			out = append(out, toAPIAgentView(a))
		}
		writeJSON(w, out)
	})

	// ── 任务创建（真实 agent 接入入口）──
	// POST /api/tasks  body: {"name":"…","prompt":"…","agent":"demo|claude|deepseek…","branch":"可选","id":"可选"}
	// agent 为 API 型（-apiagent 注册）时：任务以进程内 RunFunc 运行，引擎直接与
	// LLM API 对话执行 agent 循环；否则为 CLI 型（worktree 内跑命令）。
	// 创建独立 worktree + 登记任务（pending），随后由 POST /api/tasks/{id}/start 启动。
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Branch string `json:"branch"`
			Agent  string `json:"agent"`
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if body.Name == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("name 不能为空"))
			return
		}
		if body.Prompt == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("prompt 不能为空"))
			return
		}
		id := body.ID
		if id == "" {
			id = engine.NewTaskID("task")
		}

		var tk engine.Task
		var err error
		if ag, ok := apiAgentByName[body.Agent]; ok {
			if ag.APIKey == "" {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("API agent %q 未配置 key（设 %s 或 AGENTOR_API_KEY）", ag.Name, ag.EnvKeyName()))
				return
			}
			// API agent：进程内运行（Runner 的 RunFunc 分支）
			tk, err = orch.SetupAPITask(id, body.Name, body.Branch, ag, body.Prompt)
		} else {
			ag, ok := agentByName[body.Agent]
			if !ok {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("未知 agent %q（可用: %s）", body.Agent, allAgentNames(agents, apiAgents)))
				return
			}
			tk, err = orch.SetupTask(id, body.Name, body.Branch, ag, body.Prompt)
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if err := runner.Add(tk); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		log.Printf("agentord: 已创建任务 %s（agent=%s，branch=%s）", tk.ID, body.Agent, tk.Branch)
		st, _ := runner.State(tk.ID)
		writeJSON(w, toJSON(st))
	})

	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		states := runner.Snapshot()
		out := make([]taskJSON, 0, len(states))
		for _, st := range states {
			rv, _ := runner.Review(st.ID)
			out = append(out, withReview(toJSON(st), rv))
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := runner.State(r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		rv, _ := runner.Review(st.ID)
		writeJSON(w, withReview(toJSON(st), rv))
	})

	mux.HandleFunc("POST /api/tasks/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := runner.Start(id); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		st, _ := runner.State(id)
		writeJSON(w, toJSON(st))
	})

	mux.HandleFunc("POST /api/tasks/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := runner.Stop(id); err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		st, _ := runner.State(id)
		writeJSON(w, toJSON(st))
	})

	mux.HandleFunc("GET /api/tasks/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		streamTask(w, r, runner)
	})

	// ── diff 评审工作流 ──
	// GET  /api/tasks/{id}/diff    采集 worktree 相对 main 的全部改动
	// GET  /api/tasks/{id}/review  当前评审结论
	// POST /api/tasks/{id}/review  提交评审 {"verdict":"approve|reject","note":"..."}
	// POST /api/tasks/{id}/merge   把任务分支合并回 main
	mux.HandleFunc("GET /api/tasks/{id}/diff", func(w http.ResponseWriter, r *http.Request) {
		st, err := runner.State(r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		res, err := engine.CollectDiff(st.Dir, st.Branch)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		res.TaskID = st.ID
		writeJSON(w, res)
	})

	mux.HandleFunc("GET /api/tasks/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		rv, err := runner.Review(r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, rv)
	})

	mux.HandleFunc("POST /api/tasks/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Verdict string `json:"verdict"`
			Note    string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		v, err := engine.ParseVerdict(body.Verdict)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		rv, err := runner.SetReview(r.PathValue("id"), v, body.Note)
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, rv)
	})

	mux.HandleFunc("POST /api/tasks/{id}/merge", func(w http.ResponseWriter, r *http.Request) {
		st, err := runner.State(r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if st.Status == engine.StatusRunning {
			writeErr(w, http.StatusConflict, fmt.Errorf("任务 %s 仍在运行，先停止再合并", st.ID))
			return
		}
		out, err := orch.MergeBranch(st.Task)
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, map[string]string{"merged": st.Branch, "output": out})
	})

	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// streamTask 以 SSE 推送任务状态与实时输出：
//
//	event: snapshot  任务当前状态
//	event: output    输出块（首个块为历史累积）
//	event: exit      任务退出（含退出码），随后连接关闭
func streamTask(w http.ResponseWriter, r *http.Request, runner *engine.Runner) {
	id := r.PathValue("id")
	if _, err := runner.State(id); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}

	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming 不支持"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	send := func(event, data string) {
		// SSE 规范：data 字段内的换行必须每行加 "data: " 前缀，
		// 否则客户端只会读到第一个空行之前的内容（多行输出直接丢失）。
		fmt.Fprintf(w, "event: %s\n", event)
		for _, l := range strings.Split(data, "\n") {
			fmt.Fprintf(w, "data: %s\n", l)
		}
		fmt.Fprint(w, "\n")
		fl.Flush()
	}

	// 1) 当前状态快照
	st, _ := runner.State(id)
	snap, _ := json.Marshal(taskJSON{
		ID: st.ID, Name: st.Name, Branch: st.Branch, Dir: filepath.Base(st.Dir),
		Status: st.Status, ExitCode: st.ExitCode,
	})
	send("snapshot", string(snap))

	// 2) 订阅输出流（Subscribe 会先投递已累积的历史输出）
	ch, err := runner.Subscribe(id)
	if err != nil {
		return
	}

	ticker := time.NewTicker(15 * time.Second) // SSE 心跳，防止代理断连
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-ch:
			if !ok {
				// 订阅关闭 = 任务已退出，推送退出事件
				if st, err := runner.State(id); err == nil {
					exit, _ := json.Marshal(taskJSON{
						ID: st.ID, Status: st.Status, ExitCode: st.ExitCode,
					})
					send("exit", string(exit))
				}
				return
			}
			send("output", string(b))
		case <-ticker.C:
			send("ping", `{}`)
		}
	}
}
