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

func main() {
	flag.Parse()

	orch, err := engine.New(*repo)
	if err != nil {
		log.Fatalf("agentord: %v", err)
	}
	runner := engine.NewRunner()

	if *demo {
		base := engine.DemoBaseDir()
		if *repo != "" {
			// -repo 指定主仓库目录：演示环境根目录取其父目录，保证 worktree 相邻
			base = filepath.Dir(*repo)
		}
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
		Handler:           newMux(orch, runner),
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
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

func newMux(orch *engine.Orchestrator, runner *engine.Runner) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"repo":%q}`, orch.RepoDir())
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
