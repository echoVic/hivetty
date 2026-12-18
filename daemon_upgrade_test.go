package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// serveUpgradeRoute 挂上升级入口，收到的请求交给 handle 处理并回它给的错误。
func serveUpgradeRoute(t *testing.T, handle func(daemonUpgradeRequest) error) *httptest.Server {
	t.Helper()
	upgrades := make(chan daemonUpgradeRequest)
	mux := http.NewServeMux()
	daemonUpgradeRoute(upgrades)(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case req := <-upgrades:
				req.reply <- handle(req)
			case <-done:
				return
			}
		}
	}()
	return srv
}

func postUpgrade(t *testing.T, srv *httptest.Server, body string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/daemon/upgrade", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// 界面在升级请求里带上自己的程序路径，daemon 换成那一份，而不是自己启动时的那一份。
func TestDaemonUpgradeRouteTakesTargetProgram(t *testing.T) {
	got := make(chan string, 4)
	srv := serveUpgradeRoute(t, func(req daemonUpgradeRequest) error {
		got <- req.exe
		return nil
	})

	if resp := postUpgrade(t, srv, `{"exe":"/Applications/Hivetty.app/Contents/MacOS/Hivetty"}`, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("带程序路径的升级请求状态 %d", resp.StatusCode)
	}
	if exe := <-got; exe != "/Applications/Hivetty.app/Contents/MacOS/Hivetty" {
		t.Fatalf("daemon 收到的目标程序 = %q", exe)
	}

	// 旧界面发的是 {}：换成 daemon 自己的程序，和以前一样。
	if resp := postUpgrade(t, srv, `{}`, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("不带程序路径的升级请求状态 %d", resp.StatusCode)
	}
	if exe := <-got; exe != "" {
		t.Fatalf("不带路径时目标程序应为空，实际 %q", exe)
	}
}

func TestDaemonUpgradeRouteRejectsBadRequests(t *testing.T) {
	srv := serveUpgradeRoute(t, func(req daemonUpgradeRequest) error {
		t.Errorf("不该交给 daemon 处理的请求: %+v", req)
		return nil
	})
	// 浏览器发起的请求一定带 Origin；本机的界面不带。网页不能让 daemon 换程序。
	if resp := postUpgrade(t, srv, `{}`, map[string]string{"Origin": "https://example.com"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("带 Origin 的请求应被拒绝，状态 %d", resp.StatusCode)
	}
	if resp := postUpgrade(t, srv, `{"exe":"relative/Hivetty"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("相对路径应被拒绝，状态 %d", resp.StatusCode)
	}
	if resp := postUpgrade(t, srv, `not json`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("不是 JSON 的请求应被拒绝，状态 %d", resp.StatusCode)
	}
	time.Sleep(50 * time.Millisecond)
}

func TestDaemonUpgradeTarget(t *testing.T) {
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := daemonUpgradeTarget(""); err != nil || got != own {
		t.Fatalf("没指定时应换成自己的程序：%q, %v", got, err)
	}
	if got, err := daemonUpgradeTarget("/Applications/Hivetty.app/Contents/MacOS/../MacOS/Hivetty"); err != nil || got != "/Applications/Hivetty.app/Contents/MacOS/Hivetty" {
		t.Fatalf("指定的路径应清理后使用：%q, %v", got, err)
	}
	if _, err := daemonUpgradeTarget("Hivetty"); err == nil {
		t.Fatalf("相对路径应报错")
	}
}
