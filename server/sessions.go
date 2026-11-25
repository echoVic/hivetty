// Package server 提供 v3 会话与 WebSocket 终端的 HTTP 路由，
// 供 daemon 二进制、GUI 内嵌 daemon 和测试共用，避免测试手抄一份简化路由。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"agentor/engine"
	"github.com/coder/websocket"
)

// TerminalJSON 是会话内一个终端的对外视图。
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

// SessionJSON 是会话对外视图（id/name/branch/dir/agent/alive/exit_code 与 M0 兼容）。
type SessionJSON struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	Branch        string                      `json:"branch"`
	Dirty         bool                        `json:"dirty,omitempty"`
	Dir           string                      `json:"dir"`
	Cwd           string                      `json:"cwd,omitempty"`
	DirEntries    []engine.DirEntry           `json:"dir_entries,omitempty"`
	Ports         []int                       `json:"ports,omitempty"`
	StatusText    string                      `json:"status_text,omitempty"`
	UnreadCount   int                         `json:"unread_count,omitempty"`
	LastNotify    *engine.SessionNotification `json:"last_notify,omitempty"`
	Agent         string                      `json:"agent"`
	Alive         bool                        `json:"alive"`
	ExitCode      int                         `json:"exit_code"`
	Kind          string                      `json:"kind"`
	Epoch         int                         `json:"epoch"`
	AgentState    string                      `json:"agent_state"`
	ActiveCmd     string                      `json:"active_cmd,omitempty"`
	DetectedAgent string                      `json:"detected_agent,omitempty"`
	StateReason   engine.StateReason          `json:"state_reason"`
	ReviewState   string                      `json:"review_state"`
	ReviewNote    string                      `json:"review_note"`
	Terminals     []TerminalJSON              `json:"terminals"`
	CreatedAt     time.Time                   `json:"created_at"`
}

func toTerminalJSON(t engine.TerminalInfo) TerminalJSON {
	return TerminalJSON{
		ID: t.ID, Role: t.Role, Title: t.Title,
		Cwd: t.Cwd, Branch: t.Branch, Dirty: t.Dirty, LiveTitle: t.LiveTitle,
		Alive: t.Alive, ExitCode: t.ExitCode, Gen: t.Gen, Cols: t.Cols, Rows: t.Rows,
	}
}

// ToSessionJSON 把会话转成对外视图。
func ToSessionJSON(s *engine.Session) SessionJSON {
	info := s.Info()
	out := SessionJSON{
		ID: info.ID, Name: info.Name, Branch: info.Branch, Dirty: info.Dirty,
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

// AddSessionRoutes 注册 v3 会话、终端 WebSocket、评审与回传路由。
func AddSessionRoutes(mux *http.ServeMux, sm *engine.SessionManager) {
	session := func(w http.ResponseWriter, r *http.Request) (*engine.Session, bool) {
		s, err := sm.Get(r.PathValue("sid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return nil, false
		}
		return s, true
	}

	mux.HandleFunc("GET /api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, sm.Agents())
	})

	mux.HandleFunc("POST /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string `json:"name"`
			Agent  string `json:"agent"`
			Branch string `json:"branch"`
			Prompt string `json:"prompt"`
			Kind   string `json:"kind"`
			Dir    string `json:"dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		agents := sm.Agents()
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
		s, err := sm.Create(engine.CreateSessionRequest{
			Name: body.Name, Agent: body.Agent, Branch: body.Branch, Prompt: body.Prompt, Kind: body.Kind, Dir: body.Dir,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		log.Printf("agentord: v3 会话 %s（agent=%s，kind=%s，branch=%s，dir=%s）", s.ID, s.Agent, s.Kind, s.Branch, s.Dir)
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("GET /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		ss := sm.List()
		out := make([]SessionJSON, 0, len(ss))
		for _, s := range ss {
			out = append(out, ToSessionJSON(s))
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}", func(w http.ResponseWriter, r *http.Request) {
		if s, ok := session(w, r); ok {
			writeJSON(w, ToSessionJSON(s))
		}
	})

	mux.HandleFunc("PATCH /api/v1/sessions/{sid}", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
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
			if _, err := sm.Rename(s.ID, *body.Name); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
		if body.StatusText != nil {
			if _, err := sm.SetStatus(s.ID, *body.StatusText); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/notify", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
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
		if _, err := sm.Notify(s.ID, body.Title, body.Body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/read", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		if _, err := sm.ClearUnread(s.ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("DELETE /api/v1/sessions/{sid}", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		if err := sm.Archive(s.ID); err != nil {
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

	mux.HandleFunc("POST /api/v1/sessions/{sid}/restart", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		if _, err := sm.Restart(s.ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}/terminals", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		info := s.Info()
		out := make([]TerminalJSON, 0, len(info.Terminals))
		for _, t := range info.Terminals {
			out = append(out, toTerminalJSON(t))
		}
		writeJSON(w, out)
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/terminals", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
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
		t, err := sm.AddTerminalInDir(s.ID, body.Role, body.Title, body.Dir, nil)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		for _, ti := range s.Info().Terminals {
			if ti.ID == t.ID {
				writeJSON(w, toTerminalJSON(ti))
				return
			}
		}
		writeJSON(w, TerminalJSON{ID: t.ID, Role: t.Role, Title: t.Title, Alive: true})
	})

	mux.HandleFunc("DELETE /api/v1/sessions/{sid}/terminals/{tid}", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		if err := sm.CloseTerminal(s.ID, r.PathValue("tid")); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}/terminals/{tid}/ws", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		term, err := s.Terminal(r.PathValue("tid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		serveTerminalWS(w, r, term)
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}/diff", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		res, err := sm.Diff(s.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, res)
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/review", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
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
		if _, err := sm.SetReview(s.ID, body.Verdict, body.Note); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/send-back", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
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
		if _, err := sm.SendBack(s.ID, body.Comments, body.Note, body.Submit); err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("POST /api/v1/sessions/{sid}/merge", func(w http.ResponseWriter, r *http.Request) {
		s, ok := session(w, r)
		if !ok {
			return
		}
		out, err := sm.Merge(s.ID)
		if err != nil {
			code := "merge_failed"
			if errors.Is(err, engine.ErrNotApproved) {
				code = "not_approved"
			}
			writeJSONStatus(w, http.StatusConflict, map[string]any{"error": code, "message": err.Error()})
			return
		}
		writeJSON(w, map[string]string{"merged": s.Branch, "output": out})
	})

	// hook：agent/脚本上报状态（working/blocked/idle）、通知与摘要控制，不触发合并/评审。
	mux.HandleFunc("POST /api/v1/hook", func(w http.ResponseWriter, r *http.Request) {
		var ev engine.HookEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if _, err := sm.Get(ev.SessionID); err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		accepted, err := sm.ApplyHookEvent(ev)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, map[string]bool{"accepted": accepted})
	})
}

// NewStandaloneMux 返回只含会话能力的 daemon 路由（healthz + agents + v1），
// 供 agentor -daemon 与 GUI 内嵌兜底使用。
func NewStandaloneMux(orch *engine.Orchestrator, sm *engine.SessionManager) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "repo": orch.RepoDir(), "git": orch.IsGitRepo()})
	})
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, sm.Agents())
	})
	AddSessionRoutes(mux, sm)
	return mux
}

// serveTerminalWS 把一个终端 PTY 通过 WebSocket 双向转发：
// 二进制帧 = PTY 字节；文本帧 = JSON 控制消息（ready/exit/resize_echo/pong 下行，input/resize/ping 上行）。
func serveTerminalWS(w http.ResponseWriter, r *http.Request, term *engine.SessionTerminal) {
	upgrader := &websocket.AcceptOptions{InsecureSkipVerify: true}
	c, err := websocket.Accept(w, r, upgrader)
	if err != nil {
		log.Printf("agentord: ws upgrade: %v", err)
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
