package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/ui"
)

func TestKeepAwakeSetting(t *testing.T) {
	var on atomic.Bool
	on.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/settings" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPut {
			var body struct {
				KeepAwake struct{ Enabled bool } `json:"keep_awake"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			on.Store(body.KeepAwake.Enabled)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keep_awake": client.KeepAwake{Supported: true, Enabled: on.Load(), Active: on.Load()}})
	}))
	defer srv.Close()

	a := newTestWorkbench()
	a.cli = client.New(srv.URL)
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	a.settingsTab, a.fontOpen, a.agentScanned = 1, true, true
	tt := ui.NewTester(a.view, 1240, 760)
	if tt.HasText("Agent 干活时不让电脑睡眠") {
		t.Fatal("daemon 不支持（还没读到）时不该显示")
	}
	st, err := a.cli.KeepAwake()
	if err != nil {
		t.Fatal(err)
	}
	a.update(func() { a.keepAwake = st })
	tt.Frame()
	if !tt.HasText("Agent 干活时不让电脑睡眠") || !tt.Checked("Agent 干活时不让电脑睡眠") {
		t.Fatalf("应显示并勾上: %q", tt.Texts())
	}
	saveShot(t, tt, "keep-awake")
	if err := tt.Click("Agent 干活时不让电脑睡眠"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for on.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if on.Load() {
		t.Fatal("关掉的设置没有存到 daemon")
	}
}
