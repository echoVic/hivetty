// Package server 提供 v3 M0 的会话与 WebSocket 终端 HTTP 路由，
// 供 daemon 二进制和根包测试共用，避免测试手抄一份简化路由。
package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"agentor/engine"
	"github.com/coder/websocket"
)

// SessionJSON 是会话对外视图。
type SessionJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Branch   string `json:"branch"`
	Dir      string `json:"dir"`
	Agent    string `json:"agent"`
	Alive    bool   `json:"alive"`
	ExitCode int    `json:"exit_code"`
}

func ToSessionJSON(s *engine.Session) SessionJSON {
	return SessionJSON{
		ID: s.ID, Name: s.Name, Branch: s.Branch,
		Dir: s.Dir, Agent: s.Agent,
		Alive: s.Alive(), ExitCode: s.ExitCode(),
	}
}

type TerminalJSON struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// wsReadLimit 允许 8MB 帧（scrollback 上限 1MB，留余量给粘贴）。
const wsReadLimit = 8 << 20

// AddSessionRoutes 注册 v3 M0 的会话与 WS 终端路由。
func AddSessionRoutes(mux *http.ServeMux, sm *engine.SessionManager) {
	mux.HandleFunc("POST /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string `json:"name"`
			Agent  string `json:"agent"`
			Branch string `json:"branch"`
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return
		}
		if body.Agent == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("agent 不能为空"))
			return
		}
		s, err := sm.Create(engine.CreateSessionRequest{
			Name: body.Name, Agent: body.Agent, Branch: body.Branch, Prompt: body.Prompt,
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		log.Printf("agentord: v3 会话 %s（agent=%s，branch=%s）", s.ID, s.Agent, s.Branch)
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
		s, err := sm.Get(r.PathValue("sid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, ToSessionJSON(s))
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}/terminals", func(w http.ResponseWriter, r *http.Request) {
		s, err := sm.Get(r.PathValue("sid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		cols, rows := s.PTY().Size()
		writeJSON(w, []TerminalJSON{{ID: "agent", Role: "agent", Cols: cols, Rows: rows}})
	})

	mux.HandleFunc("GET /api/v1/sessions/{sid}/terminals/{tid}/ws", func(w http.ResponseWriter, r *http.Request) {
		s, err := sm.Get(r.PathValue("sid"))
		if err != nil {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		upgrader := &websocket.AcceptOptions{InsecureSkipVerify: true}
		c, err := websocket.Accept(w, r, upgrader)
		if err != nil {
			log.Printf("agentord: ws upgrade: %v", err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(wsReadLimit)

		pt := s.PTY()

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
	})
}

// MustJSON 公开给测试用。
func MustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// writeJSON / writeErr 与 cmd/agentord 里保持一致的最小实现。
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	http.Error(w, err.Error(), code)
}
