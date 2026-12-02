package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteClientMethods(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pairing"):
			_, _ = w.Write([]byte(`{"url":"http://100.64.0.1:18090/#pair=abc&pk=def","expires_at":"2026-11-30T10:00:00Z"}`))
		default:
			_, _ = w.Write([]byte(`{"enabled":true,"bind_addr":"100.64.0.1","port":18090,"listening":true,"devices":[{"id":"dev-1","name":"手机"}],"addresses":[{"ip":"100.64.0.1","kind":"tailscale"}]}`))
		}
	}))
	defer srv.Close()
	c := New(srv.URL)

	st, err := c.RemoteStatus()
	if err != nil || !st.Enabled || len(st.Devices) != 1 || st.Addresses[0].Kind != "tailscale" {
		t.Fatalf("RemoteStatus: %+v err=%v", st, err)
	}
	if _, err := c.UpdateRemote(RemoteUpdate{Enabled: true, BindAddr: "100.64.0.1", Port: 18090}); err != nil {
		t.Fatalf("UpdateRemote: %v", err)
	}
	p, err := c.CreateRemotePairing("")
	if err != nil || !strings.Contains(p.URL, "#pair=abc") || p.ExpiresAt.IsZero() {
		t.Fatalf("CreateRemotePairing: %+v err=%v", p, err)
	}
	relayURL := "https://relay.example.dev"
	if _, err := c.UpdateRemote(RemoteUpdate{Enabled: true, Port: 18090, RelayURL: &relayURL}); err != nil {
		t.Fatalf("UpdateRemote: %v", err)
	}
	if _, err := c.CreateRemotePairing(RemoteViaRelay); err != nil {
		t.Fatalf("CreateRemotePairing: %v", err)
	}
	if err := c.RevokeRemoteDevice("dev-1"); err != nil {
		t.Fatalf("RevokeRemoteDevice: %v", err)
	}

	want := []string{
		"GET /api/v1/remote ",
		`PUT /api/v1/remote {"enabled":true,"bind_addr":"100.64.0.1","port":18090,"hostnames":null}`,
		"POST /api/v1/remote/pairing ",
		`PUT /api/v1/remote {"enabled":true,"bind_addr":"","port":18090,"hostnames":null,"relay_url":"https://relay.example.dev"}`,
		`POST /api/v1/remote/pairing {"via":"relay"}`,
		"DELETE /api/v1/remote/devices/dev-1 ",
	}
	if len(seen) != len(want) {
		t.Fatalf("请求数不符: %v", seen)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("第 %d 个请求应为 %q，实际 %q", i+1, want[i], seen[i])
		}
	}
}
