package main

import (
	"net/http"

	"agentor/engine"
	"agentor/server"
)

// sessionJSON 别名，兼容 main 包内其他引用。
type sessionJSON = server.SessionJSON

func toSessionJSON(s *engine.Session) server.SessionJSON {
	return server.ToSessionJSON(s)
}

// addSessionRoutes 转发到 server.AddSessionRoutes。
func addSessionRoutes(mux *http.ServeMux, sm *engine.SessionManager) {
	server.AddSessionRoutes(mux, sm)
}
