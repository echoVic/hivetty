package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func TestSSHWorkspaceOverHTTP(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n[ \"$1\" = -G ] && echo controlpath /x && exit 0\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	// 本机家目录是一个有未提交文件的 Git 仓库：SSH 工作区的 Dir 指向它，但不能在里面提交。
	home := t.TempDir()
	t.Setenv("HOME", home)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", home}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-b", "main")
	git("config", "user.name", "Hivetty Test")
	git("config", "user.email", "test@example.com")
	tracked := filepath.Join(home, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("baseline\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "tracked.txt")
	git("commit", "-m", "baseline")
	head := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(home, "note.txt"), []byte("local edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 一个能干净回退本机改动的补丁：守卫一旦丢失，回退接口就会改写这个文件。
	if err := os.WriteFile(tracked, []byte("local edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	revert, err := json.Marshal(map[string]string{"patch": git("diff", "--", "tracked.txt")})
	if err != nil {
		t.Fatal(err)
	}
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "shell", Bin: "/bin/sh"}})
	t.Cleanup(wm.CloseAll)
	mux := http.NewServeMux()
	AddWorkspaceRoutes(mux, wm)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cli := client.New(strings.TrimPrefix(srv.URL, "http://"))
	ws, err := cli.CreateWorkspace(client.CreateWorkspaceRequest{Agent: "shell", Kind: "ssh", SSHHost: "me@dev", RemoteDir: "~/w"})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Kind != "ssh" || ws.SSHHost != "me@dev" || ws.RemoteDir != "~/w" {
		t.Fatalf("返回的工作区异常: %+v", ws)
	}
	// Agent 装在远端，本机没有也能选；其余选项原样传到 engine。
	remote, err := cli.CreateWorkspace(client.CreateWorkspaceRequest{
		Agent: "claude", Kind: "ssh", SSHHost: "me@dev", RemoteDir: "~/w", RemoteWorktree: true, Branch: "feat/x", KeepRemote: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if remote.Agent != "claude" || remote.Branch != "feat/x" || !remote.KeepRemote || !strings.HasPrefix(remote.RemoteDir, "~/.hivetty/worktrees/w-") {
		t.Fatalf("返回的工作区异常: %+v", remote)
	}
	base := srv.URL + "/api/v1/workspaces/" + ws.ID
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/diff", ""},
		{"POST", "/diff/revert-hunk", string(revert)},
		{"POST", "/git/commit", `{"message":"must not commit"}`},
		{"GET", "/git/pr", ""},
		{"POST", "/git/pr", "{}"},
		{"POST", "/merge", "{}"},
	} {
		req, _ := http.NewRequest(c.method, base+c.path, strings.NewReader(c.body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		// 只看状态码不够：空补丁、空标题也会返回 409。
		if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), engine.ErrSSHUnsupported.Error()) {
			t.Errorf("%s %s = %d %s, want 409 %v", c.method, c.path, res.StatusCode, body, engine.ErrSSHUnsupported)
		}
	}
	if got, err := os.ReadFile(tracked); err != nil || string(got) != "local edit\n" {
		t.Errorf("本机文件被改写: %q, %v", got, err)
	}
	if got := git("rev-parse", "HEAD"); got != head {
		t.Errorf("本机仓库多了提交: %s -> %s", head, got)
	}
}
