// Package server 提供工作区与 WebSocket 终端的 HTTP 路由，
// 供 daemon 二进制、GUI 内嵌 daemon 和测试共用，避免测试手抄一份简化路由。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/echoVic/hivetty/engine"
)

// TerminalJSON 是工作区内一个终端的对外视图。
type TerminalJSON struct {
	ID             string                 `json:"id"`
	Role           string                 `json:"role"`
	Title          string                 `json:"title"`
	Cwd            string                 `json:"cwd,omitempty"`
	Branch         string                 `json:"branch,omitempty"`
	Dirty          bool                   `json:"dirty,omitempty"`
	LiveTitle      string                 `json:"live_title,omitempty"`
	Alive          bool                   `json:"alive"`
	ExitCode       int                    `json:"exit_code"`
	Gen            int                    `json:"gen"` // 主终端每次重启 +1，客户端据此重连
	Cols           int                    `json:"cols"`
	Rows           int                    `json:"rows"`
	AgentState     string                 `json:"agent_state"`
	ActiveCmd      string                 `json:"active_cmd,omitempty"`
	DetectedAgent  string                 `json:"detected_agent,omitempty"`
	StateReason    engine.StateReason     `json:"state_reason"`
	StatusKind     string                 `json:"status_kind,omitempty"`
	StatusProgress *int                   `json:"status_progress,omitempty"`
	SubTasks       []engine.ProgramStatus `json:"sub_tasks,omitempty"`
	AgentSessionID string                 `json:"agent_session_id,omitempty"`
	ResumeAgent    string                 `json:"resume_agent,omitempty"`
	Resumed        bool                   `json:"resumed,omitempty"`
	DevID          string                 `json:"dev_id,omitempty"`
	URL            string                 `json:"url,omitempty"`
}

// WorkspaceJSON 是工作区对外视图。
type WorkspaceJSON struct {
	ID             string                        `json:"id"`
	Name           string                        `json:"name"`
	Branch         string                        `json:"branch"`
	BaseBranch     string                        `json:"base_branch,omitempty"`
	RepoRoot       string                        `json:"repo_root,omitempty"`
	Dirty          bool                          `json:"dirty,omitempty"`
	DiffAdd        int                           `json:"diff_add,omitempty"`
	DiffDel        int                           `json:"diff_del,omitempty"`
	DiffFiles      int                           `json:"diff_files,omitempty"`
	Ahead          int                           `json:"ahead,omitempty"`
	Behind         int                           `json:"behind,omitempty"`
	Dir            string                        `json:"dir"`
	SSHHost        string                        `json:"ssh_host,omitempty"`
	RemoteDir      string                        `json:"remote_dir,omitempty"`
	KeepRemote     bool                          `json:"keep_remote,omitempty"`
	Cwd            string                        `json:"cwd,omitempty"`
	DirEntries     []engine.DirEntry             `json:"dir_entries,omitempty"`
	Ports          []int                         `json:"ports,omitempty"`
	StatusText     string                        `json:"status_text,omitempty"`
	UnreadCount    int                           `json:"unread_count,omitempty"`
	LastNotify     *engine.WorkspaceNotification `json:"last_notify,omitempty"`
	Agent          string                        `json:"agent"`
	Alive          bool                          `json:"alive"`
	ExitCode       int                           `json:"exit_code"`
	Kind           string                        `json:"kind"`
	Epoch          int                           `json:"epoch"`
	AgentState     string                        `json:"agent_state"`
	ActiveCmd      string                        `json:"active_cmd,omitempty"`
	DetectedAgent  string                        `json:"detected_agent,omitempty"`
	StateReason    engine.StateReason            `json:"state_reason"`
	StatusKind     string                        `json:"status_kind,omitempty"`
	StatusProgress *int                          `json:"status_progress,omitempty"`
	SubTasks       []engine.ProgramStatus        `json:"sub_tasks,omitempty"`
	AgentSessionID string                        `json:"agent_session_id,omitempty"`
	ResumeAgent    string                        `json:"resume_agent,omitempty"`
	Resumed        bool                          `json:"resumed,omitempty"`
	ReviewState    string                        `json:"review_state"`
	ReviewNote     string                        `json:"review_note"`
	ReviewLoop     *engine.ReviewLoop            `json:"review_loop,omitempty"`
	Terminals      []TerminalJSON                `json:"terminals"`
	CreatedAt      time.Time                     `json:"created_at"`
}

func toTerminalJSON(t engine.TerminalInfo) TerminalJSON {
	return TerminalJSON{
		ID: t.ID, Role: t.Role, Title: t.Title,
		Cwd: t.Cwd, Branch: t.Branch, Dirty: t.Dirty, LiveTitle: t.LiveTitle,
		Alive: t.Alive, ExitCode: t.ExitCode, Gen: t.Gen, Cols: t.Cols, Rows: t.Rows,
		AgentState: t.AgentState, ActiveCmd: t.ActiveCmd, DetectedAgent: t.DetectedAgent, StateReason: t.StateReason,
		StatusKind: t.StatusKind, StatusProgress: t.StatusProgress, SubTasks: t.SubTasks,
		AgentSessionID: t.AgentSessionID, ResumeAgent: t.ResumeAgent, Resumed: t.Resumed,
		DevID: t.DevID, URL: t.URL,
	}
}

// ToWorkspaceJSON 把工作区转成对外视图。
func ToWorkspaceJSON(w *engine.Workspace) WorkspaceJSON {
	info := w.Info()
	out := WorkspaceJSON{
		ID: info.ID, Name: info.Name, Branch: info.Branch, BaseBranch: info.BaseBranch, RepoRoot: info.RepoRoot, Dirty: info.Dirty,
		DiffAdd: info.DiffAdd, DiffDel: info.DiffDel, DiffFiles: info.DiffFiles, Ahead: info.Ahead, Behind: info.Behind,
		Dir: info.Dir, SSHHost: info.SSHHost, RemoteDir: info.RemoteDir, KeepRemote: info.KeepRemote, Cwd: info.Cwd, DirEntries: info.DirEntries,
		Ports: info.Ports, StatusText: info.StatusText,
		UnreadCount: info.UnreadCount, LastNotify: info.LastNotify,
		Agent: info.Agent, Alive: info.Alive, ExitCode: info.ExitCode, Kind: info.Kind, Epoch: info.Epoch,
		AgentState: info.AgentState, ActiveCmd: info.ActiveCmd, DetectedAgent: info.DetectedAgent, StateReason: info.StateReason,
		StatusKind: info.StatusKind, StatusProgress: info.StatusProgress, SubTasks: info.SubTasks,
		AgentSessionID: info.AgentSessionID, ResumeAgent: info.ResumeAgent, Resumed: info.Resumed,
		ReviewState: info.ReviewState, ReviewNote: info.ReviewNote, ReviewLoop: info.Review, CreatedAt: info.CreatedAt,
		Terminals: make([]TerminalJSON, 0, len(info.Terminals)),
	}
	for _, t := range info.Terminals {
		out.Terminals = append(out.Terminals, toTerminalJSON(t))
	}
	return out
}

// wsReadLimit 允许 8MB 帧（scrollback 上限 1MB，留余量给粘贴）。
const wsReadLimit = 8 << 20

// AddWorkspaceRoutes 注册工作区、终端 WebSocket、评审与回传路由（/api/v1/workspaces）。
func AddWorkspaceRoutes(mux *http.ServeMux, wm *engine.WorkspaceManager) {
	workspace := func(w http.ResponseWriter, r *http.Request) (*engine.Workspace, bool) {
		ws, err := wm.Get(r.PathValue("wid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return nil, false
		}
		return ws, true
	}
	// localWorkspace 与 workspace 相同，但拒绝没有本机目录的 SSH 工作区。
	localWorkspace := func(w http.ResponseWriter, r *http.Request) (*engine.Workspace, bool) {
		ws, ok := workspace(w, r)
		if !ok {
			return nil, false
		}
		if err := ws.RequireLocal(); err != nil {
			writeErr(w, http.StatusConflict, err)
			return nil, false
		}
		return ws, true
	}

	mux.HandleFunc("GET /api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, wm.Agents())
	})
	mux.HandleFunc("POST /api/v1/agents/rescan", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, wm.RescanAgents())
	})

	// hook：agent/脚本上报状态（working/blocked/idle）、通知与摘要控制，不触发合并/评审。
	mux.HandleFunc("POST /api/v1/hook", func(w http.ResponseWriter, r *http.Request) {
		var ev engine.HookEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if _, err := wm.Get(strings.TrimSpace(ev.WorkspaceID)); err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		accepted, err := wm.ApplyHookEvent(ev)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]bool{"accepted": accepted})
	})

	addReviewLoopRoutes(mux, wm, workspace)

	const prefix = "/api/v1/workspaces"
	mux.HandleFunc("POST "+prefix, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name            string `json:"name"`
			Agent           string `json:"agent"`
			Branch          string `json:"branch"`
			BaseBranch      string `json:"base_branch"`
			Prompt          string `json:"prompt"`
			Kind            string `json:"kind"`
			Dir             string `json:"dir"`
			ResumeSessionID string `json:"resume_session_id"`
			ResumeAgent     string `json:"resume_agent"`
			SSHHost         string `json:"ssh_host,omitempty"`
			RemoteDir       string `json:"remote_dir,omitempty"`
			RemoteWorktree  bool   `json:"remote_worktree,omitempty"`
			KeepRemote      bool   `json:"keep_remote,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		agents := wm.Agents()
		if body.Agent == "" {
			for _, a := range agents {
				if a.Name == "shell" {
					body.Agent = "shell"
					break
				}
			}
		}
		if body.Agent == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("agent 不能为空"))
			return
		}
		known := body.Kind == engine.WorkspaceKindSSH // 装没装在远端，本机不知道
		for _, a := range agents {
			if a.Name == body.Agent {
				known = true
			}
		}
		if !known {
			for _, a := range wm.RescanAgents() {
				if a.Name == body.Agent {
					known = true
					break
				}
			}
		}
		if !known {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("未知 agent %q", body.Agent))
			return
		}
		ws, err := wm.Create(engine.CreateWorkspaceRequest{
			Name: body.Name, Agent: body.Agent, Branch: body.Branch, BaseBranch: body.BaseBranch, Prompt: body.Prompt, Kind: body.Kind, Dir: body.Dir,
			ResumeSessionID: body.ResumeSessionID, ResumeAgent: body.ResumeAgent,
			SSHHost: body.SSHHost, RemoteDir: body.RemoteDir, RemoteWorktree: body.RemoteWorktree, KeepRemote: body.KeepRemote,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		log.Printf("hivettyd: 工作区 %s（agent=%s，kind=%s，branch=%s，dir=%s）", ws.ID, ws.Agent, ws.Kind, ws.Branch, ws.Dir)
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) {
		wsList := wm.List()
		out := make([]WorkspaceJSON, 0, len(wsList))
		for _, ws := range wsList {
			out = append(out, ToWorkspaceJSON(ws))
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("GET "+prefix+"/{wid}", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			writeJSON(w, ToWorkspaceJSON(ws))
		}
	})

	mux.HandleFunc("PATCH "+prefix+"/{wid}", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Name       *string `json:"name"`
			StatusText *string `json:"status_text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if body.Name == nil && body.StatusText == nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("name 与 status_text 不能同时省略"))
			return
		}
		if body.Name != nil {
			if _, err := wm.Rename(ws.ID, *body.Name); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
		if body.StatusText != nil {
			if _, err := wm.SetStatus(ws.ID, *body.StatusText); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/notify", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			// Push 为 false 时不推到手机；不带时推。
			Push *bool `json:"push"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		notify := wm.Notify
		if body.Push != nil && !*body.Push {
			notify = wm.NotifyWithoutPush
		}
		if _, err := notify(ws.ID, body.Title, body.Body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/read", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		if _, err := wm.ClearUnread(ws.ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	// fetch=1：先从远端获取最新提交再看分支合并了没有，会慢几秒。
	mux.HandleFunc("GET "+prefix+"/{wid}/archive-preview", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		p, err := wm.PreviewArchive(r.Context(), ws.ID, r.URL.Query().Get("fetch") == "1")
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, p)
	})

	mux.HandleFunc("DELETE "+prefix+"/{wid}", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		// keep_worktree=1：只关闭工作区，Worktree 目录和分支留在磁盘上（有未提交改动时的出口）。
		if v := r.URL.Query().Get("keep_worktree"); v == "1" || strings.EqualFold(v, "true") {
			if err := wm.CloseKeepingWorktree(ws.ID); err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			writeJSON(w, map[string]bool{"ok": true})
			return
		}
		// delete_branch=<commit>：同时删除工作区的分支，前提是它还停在 archive-preview 里看到的那个提交。
		res, err := wm.ArchiveWith(ws.ID, engine.ArchiveOptions{DeleteBranchAt: strings.TrimSpace(r.URL.Query().Get("delete_branch"))})
		if err != nil {
			var de *engine.DirtyWorktreeError
			if errors.As(err, &de) {
				writeJSONStatus(w, http.StatusConflict, map[string]any{
					"error": "dirty_worktree", "message": err.Error(), "files": de.Files,
				})
				return
			}
			if errors.Is(err, engine.ErrBranchMoved) {
				writeJSONStatus(w, http.StatusConflict, map[string]any{"error": "branch_moved", "message": err.Error()})
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, struct {
			OK bool `json:"ok"`
			engine.ArchiveResult
		}{true, res})
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/restart", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var opts engine.RestartOptions
		if r.Body != nil {
			err := json.NewDecoder(r.Body).Decode(&opts)
			if err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
				return
			}
		}
		if _, err := wm.RestartWithOptions(ws.ID, opts); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("GET "+prefix+"/{wid}/terminals", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		info := ws.Info()
		out := make([]TerminalJSON, 0, len(info.Terminals))
		for _, t := range info.Terminals {
			out = append(out, toTerminalJSON(t))
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/terminals", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Role    string   `json:"role"`
			Title   string   `json:"title"`
			Dir     string   `json:"dir"`
			Split   string   `json:"split"`
			Command []string `json:"command"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
				return
			}
		}
		t, err := wm.AddTerminalSplit(ws.ID, body.Role, body.Title, body.Dir, body.Split, body.Command)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		for _, ti := range ws.Info().Terminals {
			if ti.ID == t.ID {
				writeJSON(w, toTerminalJSON(ti))
				return
			}
		}
		writeJSON(w, TerminalJSON{ID: t.ID, Role: t.Role, Title: t.Title, Alive: true})
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/run", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Command        []string `json:"command"`
			ShellCmd       string   `json:"shell_cmd"`
			Title          string   `json:"title"`
			Dir            string   `json:"dir"`
			Split          string   `json:"split"`
			Wait           bool     `json:"wait"`
			TimeoutMs      int      `json:"timeout_ms"`
			TimeoutSeconds float64  `json:"timeout_seconds"`
			TailLines      int      `json:"tail_lines"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		var timeout time.Duration
		if body.TimeoutMs > 0 {
			timeout = time.Duration(body.TimeoutMs) * time.Millisecond
		} else if body.TimeoutSeconds > 0 {
			timeout = time.Duration(body.TimeoutSeconds * float64(time.Second))
		}
		res, err := wm.Run(r.Context(), ws.ID, engine.RunOptions{
			Command:   body.Command,
			ShellCmd:  body.ShellCmd,
			Title:     body.Title,
			Dir:       body.Dir,
			Split:     body.Split,
			Wait:      body.Wait,
			Timeout:   timeout,
			TailLines: body.TailLines,
		})
		if err != nil {
			if res.TerminalID != "" && errors.Is(err, r.Context().Err()) {
				writeJSON(w, res)
				return
			}
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("GET "+prefix+"/{wid}/dev-server", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		info, err := wm.DevServer(ws.ID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, info)
	})
	// 改用户自己的启动命令，没带的字段不动。
	mux.HandleFunc("PUT "+prefix+"/{wid}/dev-server", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Command *string `json:"command"`
			Preview *bool   `json:"preview"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if err := wm.SetDevServer(ws.ID, body.Command, body.Preview); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		info, err := wm.DevServer(ws.ID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, info)
	})
	// 启动：approve 是用户刚看过并同意的命令原文，仓库带来的命令头一次运行时要有。停止就是关掉那个终端。
	mux.HandleFunc("POST "+prefix+"/{wid}/dev-server", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			ID      string `json:"id"`
			Approve string `json:"approve"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		t, err := wm.StartDevServer(ws.ID, body.ID, body.Approve)
		if errors.Is(err, engine.ErrDevNeedsApproval) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "needs_approval", "message": err.Error()})
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]string{"workspace_id": ws.ID, "terminal_id": t.ID, "title": t.Title})
	})

	mux.HandleFunc("DELETE "+prefix+"/{wid}/terminals/{tid}", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		if err := wm.CloseTerminal(ws.ID, r.PathValue("tid")); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("GET "+prefix+"/{wid}/terminals/{tid}/ws", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		term, err := ws.Terminal(r.PathValue("tid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		serveTerminalWS(w, r, term)
	})

	handleOutput := func(w http.ResponseWriter, r *http.Request, wid, tid string) {
		q := r.URL.Query()
		lines, _ := strconv.Atoi(q.Get("lines"))
		maxBytes, _ := strconv.Atoi(q.Get("bytes"))
		raw := q.Get("raw") == "1" || strings.EqualFold(q.Get("raw"), "true")
		out, err := wm.Output(wid, tid, engine.OutputOptions{
			Lines:    lines,
			MaxBytes: maxBytes,
			Raw:      raw,
		})
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, out)
	}
	handleInput := func(w http.ResponseWriter, r *http.Request, wid, tid string) {
		var req struct {
			engine.InputRequest
			WhenReady bool `json:"when_ready"` // 等终端能收消息了再发
			TimeoutMs int  `json:"timeout_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		var err error
		if req.WhenReady && !req.Force {
			timeout := time.Duration(req.TimeoutMs) * time.Millisecond
			if timeout <= 0 {
				timeout = 10 * time.Minute
			}
			err = wm.InputWhenReady(r.Context(), wid, tid, req.InputRequest, min(timeout, 2*time.Hour))
		} else {
			err = wm.Input(wid, tid, req.InputRequest)
		}
		if err != nil {
			var busy *engine.TerminalBusyError
			if errors.As(err, &busy) {
				writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "terminal_busy", "message": err.Error()})
				return
			}
			if strings.Contains(err.Error(), "已退出") {
				writeErr(w, http.StatusConflict, err)
				return
			}
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	}
	handleWait := func(w http.ResponseWriter, r *http.Request, wid, tid string) {
		var body struct {
			States         []string `json:"states"`
			Pattern        string   `json:"pattern"`
			TimeoutMs      int      `json:"timeout_ms"`
			TimeoutSeconds float64  `json:"timeout_seconds"`
			TailLines      int      `json:"tail_lines"`
		}
		if r.Body != nil {
			err := json.NewDecoder(r.Body).Decode(&body)
			if err != nil && !errors.Is(err, io.EOF) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
				return
			}
		}
		var timeout time.Duration
		if body.TimeoutMs > 0 {
			timeout = time.Duration(body.TimeoutMs) * time.Millisecond
		} else if body.TimeoutSeconds > 0 {
			timeout = time.Duration(body.TimeoutSeconds * float64(time.Second))
		}
		res, err := wm.Wait(r.Context(), wid, tid, engine.WaitOptions{
			States:    body.States,
			Pattern:   body.Pattern,
			Timeout:   timeout,
			TailLines: body.TailLines,
		})
		if err != nil {
			if strings.Contains(err.Error(), "pattern") {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, res)
	}

	mux.HandleFunc("GET "+prefix+"/{wid}/output", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			tid := strings.TrimSpace(r.URL.Query().Get("tid"))
			handleOutput(w, r, ws.ID, tid)
		}
	})
	mux.HandleFunc("GET "+prefix+"/{wid}/terminals/{tid}/output", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			handleOutput(w, r, ws.ID, r.PathValue("tid"))
		}
	})
	mux.HandleFunc("POST "+prefix+"/{wid}/input", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			handleInput(w, r, ws.ID, strings.TrimSpace(r.URL.Query().Get("tid")))
		}
	})
	mux.HandleFunc("POST "+prefix+"/{wid}/terminals/{tid}/input", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			handleInput(w, r, ws.ID, r.PathValue("tid"))
		}
	})
	mux.HandleFunc("POST "+prefix+"/{wid}/wait", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			handleWait(w, r, ws.ID, strings.TrimSpace(r.URL.Query().Get("tid")))
		}
	})
	mux.HandleFunc("POST "+prefix+"/{wid}/terminals/{tid}/wait", func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			handleWait(w, r, ws.ID, r.PathValue("tid"))
		}
	})

	// SSE 实时事件流（支持 ?workspace_id=ws-xxx&types=terminal.state,notification）。
	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
			return
		}
		filterWID := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		var filterTypes map[string]bool
		if rawTypes := strings.TrimSpace(r.URL.Query().Get("types")); rawTypes != "" {
			filterTypes = make(map[string]bool)
			for _, tp := range strings.Split(rawTypes, ",") {
				if tr := strings.TrimSpace(tp); tr != "" {
					filterTypes[tr] = true
				}
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		evCh, unsub := wm.SubscribeEvents()
		defer unsub()

		_, _ = fmt.Fprint(w, "event: ready\ndata: {\"ok\":true}\n\n")
		flusher.Flush()

		keepalive := time.NewTicker(20 * time.Second)
		defer keepalive.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepalive.C:
				_, _ = fmt.Fprint(w, ": keepalive\n\n")
				flusher.Flush()
			case ev := <-evCh:
				if filterWID != "" && ev.WorkspaceID != filterWID {
					continue
				}
				if len(filterTypes) > 0 && !filterTypes[ev.Type] {
					continue
				}
				payload, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, payload)
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("GET "+prefix+"/{wid}/diff", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		res, err := wm.Diff(ws.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/review", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Verdict string `json:"verdict"`
			Note    string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if _, err := engine.ParseVerdict(body.Verdict); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if _, err := wm.SetReview(ws.ID, body.Verdict, body.Note); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/send-back", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Comments []engine.SendBackComment `json:"comments"`
			Note     string                   `json:"note"`
			Submit   bool                     `json:"submit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if _, err := wm.SendBack(ws.ID, body.Comments, body.Note, body.Submit); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/merge", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		out, err := wm.Merge(ws.ID)
		if err != nil {
			code := "merge_failed"
			if errors.Is(err, engine.ErrNotApproved) {
				code = "not_approved"
			}
			writeJSONStatus(w, http.StatusConflict, map[string]any{"error": code, "message": err.Error()})
			return
		}
		base := ws.BaseBranch
		if base == "" {
			base = "main"
		}
		writeJSON(w, map[string]string{"merged": ws.Branch, "base_branch": base, "output": out})
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/diff/revert-hunk", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Patch string `json:"patch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		dir := ws.EffectiveDir()
		if err := engine.RevertDiffHunk(dir, body.Patch); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		ws.InvalidateDiffStat()
		writeJSON(w, ToWorkspaceJSON(ws))
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/git/commit", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Message string `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		hash, err := engine.CommitWorkspaceChanges(ws.EffectiveDir(), body.Message)
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		ws.InvalidateDiffStat()
		writeJSON(w, map[string]any{
			"hash":      hash,
			"workspace": ToWorkspaceJSON(ws),
		})
	})

	mux.HandleFunc("GET "+prefix+"/{wid}/git/pr", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		info := ws.Info()
		pr, err := engine.QueryPRStatus(r.Context(), info.Dir, info.Branch)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]any{"pr": pr})
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/git/pr", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := localWorkspace(w, r)
		if !ok {
			return
		}
		var body struct {
			Title      string `json:"title"`
			Body       string `json:"body"`
			BaseBranch string `json:"base_branch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		info := ws.Info()
		base := strings.TrimSpace(body.BaseBranch)
		if base == "" {
			base = info.BaseBranch
		}
		pr, err := engine.CreatePullRequest(r.Context(), info.Dir, body.Title, body.Body, base)
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, map[string]any{"pr": pr})
	})

	mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"keep_awake": wm.KeepAwake()})
	})
	mux.HandleFunc("PUT /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			KeepAwake *struct {
				Enabled bool `json:"enabled"`
			} `json:"keep_awake"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if body.KeepAwake != nil {
			if err := wm.SetKeepAwake(body.KeepAwake.Enabled); err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
		}
		writeJSON(w, map[string]any{"keep_awake": wm.KeepAwake()})
	})

	mux.HandleFunc("POST /api/v1/state/save", func(w http.ResponseWriter, r *http.Request) {
		if err := wm.SaveState(); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/v1/state/restore", func(w http.ResponseWriter, r *http.Request) {
		n, err := wm.Restore()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		wsList := wm.List()
		out := make([]WorkspaceJSON, 0, len(wsList))
		for _, ws := range wsList {
			out = append(out, ToWorkspaceJSON(ws))
		}
		writeJSON(w, map[string]any{
			"restored":   n,
			"workspaces": out,
		})
	})
}

var (
	healthExtraMu sync.RWMutex
	healthExtra   func() map[string]any
)

// SetHealthInfo 设置 /healthz 额外返回的字段（daemon 的版本号、是否支持升级交接等）；每次请求时现算。
func SetHealthInfo(extra func() map[string]any) {
	healthExtraMu.Lock()
	healthExtra = extra
	healthExtraMu.Unlock()
}

// NewStandaloneMux 返回只含工作区能力的 daemon 路由（healthz + /api/v1），
// 供 hivettyd、hivetty -daemon 与 GUI 内嵌兜底使用。extra 用于挂载可选模块的路由（如远程访问管理接口）。
func NewStandaloneMux(orch *engine.Orchestrator, wm *engine.WorkspaceManager, extra ...func(*http.ServeMux)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		info := map[string]any{"ok": true, "repo": orch.RepoDir(), "git": orch.IsGitRepo()}
		healthExtraMu.RLock()
		extra := healthExtra
		healthExtraMu.RUnlock()
		if extra != nil {
			for k, v := range extra() {
				info[k] = v
			}
		}
		writeJSON(w, info)
	})
	AddWorkspaceRoutes(mux, wm)
	for _, add := range extra {
		add(mux)
	}
	return withUILanguage(mux)
}

// withUILanguage 记下界面通过请求头告诉 daemon 的界面语言（见 engine.SetUILanguage）。
func withUILanguage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lang := r.Header.Get(engine.UILanguageHeader); lang != "" {
			engine.SetUILanguage(lang)
		}
		next.ServeHTTP(w, r)
	})
}

// serveTerminalWS 把一个终端 PTY 通过 WebSocket 双向转发：
// 二进制帧 = PTY 字节；文本帧 = JSON 控制消息（ready/exit/resize_echo/pong 下行，input/resize/ping 上行）。
func serveTerminalWS(w http.ResponseWriter, r *http.Request, term *engine.WorkspaceTerminal) {
	upgrader := &websocket.AcceptOptions{InsecureSkipVerify: true}
	c, err := websocket.Accept(w, r, upgrader)
	if err != nil {
		log.Printf("hivettyd: ws upgrade: %v", err)
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(wsReadLimit)

	pt := term.PTY
	errCh := make(chan error, 4)
	pongCh := make(chan struct{}, 4)

	if m, cols, rows, notifyCh, unsub, ok := pt.SubscribeMirror(); ok {
		defer unsub()
		ready := map[string]any{
			"type":   "ready",
			"cols":   cols,
			"rows":   rows,
			"format": "mirror",
		}
		if err := c.Write(r.Context(), websocket.MessageText, MustJSON(ready)); err != nil {
			return
		}
		sentCols, sentRows := cols, rows
		sendFrame := func() (bool, error) {
			frame, fCols, fRows, due := pt.MirrorFrame(m)
			if fCols > 0 && fRows > 0 && (fCols != sentCols || fRows != sentRows) {
				b, _ := json.Marshal(map[string]any{"type": "resize_echo", "cols": fCols, "rows": fRows})
				if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
					return false, err
				}
				sentCols, sentRows = fCols, fRows
			}
			if len(frame) > 0 {
				if err := c.Write(r.Context(), websocket.MessageBinary, frame); err != nil {
					return false, err
				}
			}
			return due, nil
		}
		initialDue, err := sendFrame()
		if err != nil {
			return
		}

		// 单写者 goroutine：按镜像帧变更串行下发 resize_echo、镜像帧、pong 与退出通知。
		go func() {
			var dueTimer *time.Timer
			var dueCh <-chan time.Time
			defer func() {
				if dueTimer != nil {
					dueTimer.Stop()
				}
			}()
			armDue := func(due bool) {
				if !due {
					return
				}
				if dueTimer == nil {
					dueTimer = time.NewTimer(25 * time.Millisecond)
				} else {
					if !dueTimer.Stop() {
						select {
						case <-dueTimer.C:
						default:
						}
					}
					dueTimer.Reset(25 * time.Millisecond)
				}
				dueCh = dueTimer.C
			}
			armDue(initialDue)

			for {
				select {
				case <-r.Context().Done():
					errCh <- r.Context().Err()
					return
				case <-pongCh:
					pong := map[string]any{"type": "pong"}
					if err := c.Write(r.Context(), websocket.MessageText, MustJSON(pong)); err != nil {
						errCh <- err
						return
					}
				case <-dueCh:
					dueCh = nil
					due, err := sendFrame()
					if err != nil {
						errCh <- err
						return
					}
					armDue(due)
				case _, open := <-notifyCh:
					if !open {
						_, _ = sendFrame()
						_, code := pt.Exited()
						exitMsg := map[string]any{"type": "exit", "code": code}
						_ = c.Write(r.Context(), websocket.MessageText, MustJSON(exitMsg))
						errCh <- nil
						return
					}
					due, err := sendFrame()
					if err != nil {
						errCh <- err
						return
					}
					armDue(due)
				}
			}
		}()
	} else {
		snap, cols, rows, format, streamCh, unsub := pt.SubscribeStream()
		defer unsub()

		ready := map[string]any{
			"type":             "ready",
			"cols":             cols,
			"rows":             rows,
			"format":           format,
			"scrollback_bytes": len(snap),
		}
		if err := c.Write(r.Context(), websocket.MessageText, MustJSON(ready)); err != nil {
			return
		}
		if len(snap) > 0 {
			if err := c.Write(r.Context(), websocket.MessageBinary, snap); err != nil {
				return
			}
		}

		// 单写者 goroutine：严格按服务端顺序串行下发二进制字节流、resize_echo 与 pong，
		// 防止并发写导致尺寸变更与字节流乱序，也确保 WS 写入线程安全。
		go func() {
			for {
				select {
				case <-r.Context().Done():
					errCh <- r.Context().Err()
					return
				case <-pongCh:
					pong := map[string]any{"type": "pong"}
					if err := c.Write(r.Context(), websocket.MessageText, MustJSON(pong)); err != nil {
						errCh <- err
						return
					}
				case ev, ok := <-streamCh:
					if !ok {
						_, code := pt.Exited()
						exitMsg := map[string]any{"type": "exit", "code": code}
						_ = c.Write(r.Context(), websocket.MessageText, MustJSON(exitMsg))
						errCh <- nil
						return
					}
					if ev.Cols > 0 && ev.Rows > 0 {
						b, _ := json.Marshal(map[string]any{"type": "resize_echo", "cols": ev.Cols, "rows": ev.Rows})
						if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
							errCh <- err
							return
						}
						continue
					}
					if len(ev.Data) > 0 {
						if err := c.Write(r.Context(), websocket.MessageBinary, ev.Data); err != nil {
							errCh <- err
							return
						}
					}
				}
			}
		}()
	}

	go func() {
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				errCh <- err
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			switch msg["type"] {
			case "input":
				if d, ok := msg["data"].(string); ok {
					pt.Write([]byte(d))
				}
			case "resize":
				cCols, _ := msg["cols"].(float64)
				cRows, _ := msg["rows"].(float64)
				if cCols > 0 && cRows > 0 {
					pt.Resize(int(cCols), int(cRows))
				}
			case "clear":
				pt.ClearScreen()
			case "ping":
				select {
				case pongCh <- struct{}{}:
				default:
				}
			}
		}
	}()

	<-errCh
}

// MustJSON 公开给测试用。
func MustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr 统一返回 {"error": "<code>", "message": "..."}。
func writeErr(w http.ResponseWriter, status int, err error) {
	code := "error"
	switch status {
	case http.StatusBadRequest:
		code = "bad_request"
	case http.StatusNotFound:
		code = "not_found"
	case http.StatusConflict:
		code = "conflict"
	case http.StatusInternalServerError:
		code = "internal"
	}
	writeJSONStatus(w, status, map[string]string{"error": code, "message": err.Error()})
}
