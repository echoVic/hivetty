package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/echoVic/hivetty/engine"
)

// addReviewLoopRoutes 注册审查循环的接口：GET 查询，POST 开始，POST /continue 继续（或把看过的意见发给作者），DELETE 停止。
// 都返回 {"loop": …}，还没有过审查时是 null。
func addReviewLoopRoutes(mux *http.ServeMux, wm *engine.WorkspaceManager, workspace func(http.ResponseWriter, *http.Request) (*engine.Workspace, bool)) {
	const path = "/api/v1/workspaces/{wid}/review-loop"
	decode := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("body 必须为 JSON: %w", err))
			return false
		}
		return true
	}
	reply := func(w http.ResponseWriter, l engine.ReviewLoop, err error) {
		if err != nil {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, map[string]*engine.ReviewLoop{"loop": &l})
	}
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			writeJSON(w, map[string]*engine.ReviewLoop{"loop": ws.ReviewLoop()})
		}
	})
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		var req engine.ReviewLoopRequest
		if ws, ok := workspace(w, r); ok && decode(w, r, &req) {
			l, err := wm.StartReviewLoop(ws.ID, req)
			reply(w, l, err)
		}
	})
	mux.HandleFunc("POST "+path+"/continue", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Findings []engine.ReviewFinding `json:"findings"` // 用户改过以后的意见，不带表示照原样
		}
		if ws, ok := workspace(w, r); ok && decode(w, r, &body) {
			l, err := wm.ContinueReviewLoop(ws.ID, body.Findings)
			reply(w, l, err)
		}
	})
	mux.HandleFunc("DELETE "+path, func(w http.ResponseWriter, r *http.Request) {
		if ws, ok := workspace(w, r); ok {
			l, err := wm.StopReviewLoop(ws.ID)
			reply(w, l, err)
		}
	})
}
