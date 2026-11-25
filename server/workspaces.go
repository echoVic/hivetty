// Package server 提供工作区与 WebSocket 终端的 HTTP 路由，
// 供 daemon 二进制、GUI 内嵌 daemon 和测试共用，避免测试手抄一份简化路由。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/echoVic/hivetty/engine"
)

// TerminalJSON 是工作区内一个终端的对外视图。
type TerminalJSON struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Dirty     bool   `json:"dirty,omitempty"`
	LiveTitle string `json:"live_title,omitempty"`
	Alive     bool   `json:"alive"`
	ExitCode  int    `json:"exit_code"`
	Gen       int    `json:"gen"` // 主终端每次重启 +1，客户端据此重连
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

// WorkspaceJSON 是工作区对外视图。
type WorkspaceJSON struct {
	ID            string                        `json:"id"`
	Name          string                        `json:"name"`
	Branch        string                        `json:"branch"`
	BaseBranch    string                        `json:"base_branch,omitempty"`
	RepoRoot      string                        `json:"repo_root,omitempty"`
	Dirty         bool                          `json:"dirty,omitempty"`
	DiffAdd       int                           `json:"diff_add,omitempty"`
	DiffDel       int                           `json:"diff_del,omitempty"`
	DiffFiles     int                           `json:"diff_files,omitempty"`
	Dir           string                        `json:"dir"`
	Cwd           string                        `json:"cwd,omitempty"`
	DirEntries    []engine.DirEntry             `json:"dir_entries,omitempty"`
	Ports         []int                         `json:"ports,omitempty"`
	StatusText    string                        `json:"status_text,omitempty"`
	UnreadCount   int                           `json:"unread_count,omitempty"`
	LastNotify    *engine.WorkspaceNotification `json:"last_notify,omitempty"`
	Agent         string                        `json:"agent"`
	Alive         bool                          `json:"alive"`
	ExitCode      int                           `json:"exit_code"`
	Kind          string                        `json:"kind"`
	Epoch         int                           `json:"epoch"`
	AgentState    string                        `json:"agent_state"`
	ActiveCmd     string                        `json:"active_cmd,omitempty"`
	DetectedAgent string                        `json:"detected_agent,omitempty"`
	StateReason   engine.StateReason            `json:"state_reason"`
	ReviewState   string                        `json:"review_state"`
	ReviewNote    string                        `json:"review_note"`
	Terminals     []TerminalJSON                `json:"terminals"`
	CreatedAt     time.Time                     `json:"created_at"`
}

func toTerminalJSON(t engine.TerminalInfo) TerminalJSON {
	return TerminalJSON{
		ID: t.ID, Role: t.Role, Title: t.Title,
		Cwd: t.Cwd, Branch: t.Branch, Dirty: t.Dirty, LiveTitle: t.LiveTitle,
		Alive: t.Alive, ExitCode: t.ExitCode, Gen: t.Gen, Cols: t.Cols, Rows: t.Rows,
	}
}

// ToWorkspaceJSON 把工作区转成对外视图。
func ToWorkspaceJSON(w *engine.Workspace) WorkspaceJSON {
	info := w.Info()
	out := WorkspaceJSON{
		ID: info.ID, Name: info.Name, Branch: info.Branch, BaseBranch: info.BaseBranch, RepoRoot: info.RepoRoot, Dirty: info.Dirty,
		DiffAdd: info.DiffAdd, DiffDel: info.DiffDel, DiffFiles: info.DiffFiles,
		Dir: info.Dir, Cwd: info.Cwd, DirEntries: info.DirEntries,
		Ports: info.Ports, StatusText: info.StatusText,
		UnreadCount: info.UnreadCount, LastNotify: info.LastNotify,
		Agent: info.Agent, Alive: info.Alive, ExitCode: info.ExitCode, Kind: info.Kind, Epoch: info.Epoch,
		AgentState: info.AgentState, ActiveCmd: info.ActiveCmd, DetectedAgent: info.DetectedAgent, StateReason: info.StateReason,
		ReviewState: info.ReviewState, ReviewNote: info.ReviewNote, CreatedAt: info.CreatedAt,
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

	mux.HandleFunc("GET /api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, wm.Agents())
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

	const prefix = "/api/v1/workspaces"
	mux.HandleFunc("POST "+prefix, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name       string `json:"name"`
			Agent      string `json:"agent"`
			Branch     string `json:"branch"`
			BaseBranch string `json:"base_branch"`
			Prompt     string `json:"prompt"`
			Kind       string `json:"kind"`
			Dir        string `json:"dir"`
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
		known := false
		for _, a := range agents {
			if a.Name == body.Agent {
				known = true
			}
		}
		if !known {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("未知 agent %q", body.Agent))
			return
		}
		ws, err := wm.Create(engine.CreateWorkspaceRequest{
			Name: body.Name, Agent: body.Agent, Branch: body.Branch, BaseBranch: body.BaseBranch, Prompt: body.Prompt, Kind: body.Kind, Dir: body.Dir,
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
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if _, err := wm.Notify(ws.ID, body.Title, body.Body); err != nil {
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

	mux.HandleFunc("DELETE "+prefix+"/{wid}", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		if err := wm.Archive(ws.ID); err != nil {
			var de *engine.DirtyWorktreeError
			if errors.As(err, &de) {
				writeJSONStatus(w, http.StatusConflict, map[string]any{
					"error": "dirty_worktree", "message": err.Error(), "files": de.Files,
				})
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST "+prefix+"/{wid}/restart", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
		if !ok {
			return
		}
		if _, err := wm.Restart(ws.ID); err != nil {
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
			Role  string `json:"role"`
			Title string `json:"title"`
			Dir   string `json:"dir"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
				return
			}
		}
		t, err := wm.AddTerminalInDir(ws.ID, body.Role, body.Title, body.Dir, nil)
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

	mux.HandleFunc("GET "+prefix+"/{wid}/diff", func(w http.ResponseWriter, r *http.Request) {
		ws, ok := workspace(w, r)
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
		ws, ok := workspace(w, r)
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
}

// NewStandaloneMux 返回只含工作区能力的 daemon 路由（healthz + /api/v1），
// 供 hivettyd、hivetty -daemon 与 GUI 内嵌兜底使用。
func NewStandaloneMux(orch *engine.Orchestrator, wm *engine.WorkspaceManager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "repo": orch.RepoDir(), "git": orch.IsGitRepo()})
	})
	AddWorkspaceRoutes(mux, wm)
	return mux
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

	cols, rows := pt.Size()
	ready := map[string]any{
		"type": "ready", "cols": cols, "rows": rows,
		"scrollback_bytes": len(pt.Scrollback()),
	}
	if err := c.Write(r.Context(), websocket.MessageText, MustJSON(ready)); err != nil {
		return
	}

	snap, sub := pt.Subscribe()
	if len(snap) > 0 {
		if err := c.Write(r.Context(), websocket.MessageBinary, snap); err != nil {
			return
		}
	}
	ctrlSub := pt.SubscribeCtrl()

	errCh := make(chan error, 4)

	go func() {
		for {
			select {
			case <-r.Context().Done():
				errCh <- r.Context().Err()
				return
			case data, ok := <-sub:
				if !ok {
					_, code := pt.Exited()
					exitMsg := map[string]any{"type": "exit", "code": code}
					_ = c.Write(r.Context(), websocket.MessageText, MustJSON(exitMsg))
					errCh <- nil
					return
				}
				if err := c.Write(r.Context(), websocket.MessageBinary, data); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

	go func() {
		for {
			select {
			case <-r.Context().Done():
				return
			case msg, ok := <-ctrlSub:
				if !ok {
					return
				}
				b, _ := json.Marshal(msg)
				if err := c.Write(r.Context(), websocket.MessageText, b); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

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
			case "ping":
				pong := map[string]any{"type": "pong"}
				_ = c.Write(r.Context(), websocket.MessageText, MustJSON(pong))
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
