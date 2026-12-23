package engine

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseDevCommands(t *testing.T) {
	for in, want := range map[string][]string{
		`{}`:                    nil,
		`{"run": null}`:         nil,
		`{"run": ""}`:           nil,
		`{"run": " pnpm dev "}`: {"repo: pnpm dev"},
		`{"run": {"web": "pnpm dev", "api": "go run .", "空": " "}}`: {"repo:web pnpm dev", "repo:api go run ."},
	} {
		cmds, err := parseDevCommands([]byte(in))
		var got []string
		for _, c := range cmds {
			got = append(got, c.ID+" "+c.Command)
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q %v，应为 %q", in, got, err, want)
		}
	}
	for _, in := range []string{`{"run": 1}`, `{"run": ["a"]}`, `{"run": {"web": 1}}`, `{`} {
		if _, err := parseDevCommands([]byte(in)); err == nil {
			t.Errorf("%s 应报错", in)
		}
	}
}

func TestDetectDevCommand(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"":               {"README.md": ""},
		"npm run dev":    {"package.json": `{"scripts":{"start":"x","dev":"vite"}}`},
		"pnpm run dev":   {"package.json": `{"scripts":{"dev":"vite"}}`, "pnpm-lock.yaml": ""},
		"yarn run start": {"package.json": `{"packageManager":"yarn@4.1.0","scripts":{"start":"x","build":"y"}}`},
	} {
		dir := t.TempDir()
		for name, body := range files {
			writeFile(t, filepath.Join(dir, name), body)
		}
		if got := detectDevCommand(dir); got != want {
			t.Errorf("%v: %q，应为 %q", files, got, want)
		}
	}
}

func TestDevURLFromOutput(t *testing.T) {
	out := "Docs: http://localhost:9999/docs\n  ➜  Local:   http://localhost:5173/app/\n  ➜  Network: http://10.0.0.2:5173/\n"
	if got := devURLFromOutput(out, []int{5173}); got != "http://localhost:5173/app/" {
		t.Errorf("应取真的在监听的那个: %q", got)
	}
	if got := devURLFromOutput("Listening on http://0.0.0.0:8000 (Press CTRL+C)", []int{8000}); got != "http://localhost:8000" {
		t.Errorf("0.0.0.0 打不开，应换成 localhost: %q", got)
	}
	if got := devURLFromOutput("https://localhost:3000.", []int{3000}); got != "https://localhost:3000" {
		t.Errorf("句末的标点不算网址: %q", got)
	}
	if got := devURLFromOutput("server started", []int{3000}); got != "" {
		t.Errorf("没打印网址: %q", got)
	}
}

func devFixture(t *testing.T, cfg string) (*WorkspaceManager, *Workspace, string) {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh")
	repo := newGitRepoForSessions(t)
	if cfg != "" {
		writeFile(t, filepath.Join(repo, ".hivetty.json"), cfg)
	}
	m := newWorkspaceTestManager(t, repo)
	w, err := m.Create(CreateWorkspaceRequest{Agent: "cat", Kind: WorkspaceKindLocal, Dir: repo})
	if err != nil {
		t.Fatal(err)
	}
	return m, w, repo
}

func TestStartDevServerAsksOnceForRepoCommands(t *testing.T) {
	m, w, repo := devFixture(t, `{"run": {"web": "echo web-up; sleep 30", "api": "echo api-up; sleep 30"}}`)
	info, err := m.DevServer(w.ID)
	if err != nil || len(info.Commands) != 2 || info.Commands[0].Name != "web" || info.Commands[0].Approved || !info.Preview {
		t.Fatalf("应按写的顺序列出、还没同意: %+v %v", info, err)
	}
	if _, err := m.StartDevServer(w.ID, "", ""); !errors.Is(err, ErrDevNeedsApproval) || len(w.Terminals()) != 1 {
		t.Fatalf("没同意过不该运行: %v", err)
	}
	if _, err := m.StartDevServer(w.ID, "", "echo other"); !errors.Is(err, ErrDevNeedsApproval) {
		t.Fatalf("同意的不是这条命令，不该运行: %v", err)
	}
	web, err := m.StartDevServer(w.ID, "", info.Commands[0].Command)
	if err != nil || web.Role != TerminalRoleDev || web.DevID != "repo:web" || web.Title != "web" {
		t.Fatalf("启动: %+v %v", web, err)
	}
	waitFor(t, 5*time.Second, "命令运行", func() bool { return strings.Contains(string(web.PTY.Tail(4096)), "web-up") })
	if again, err := m.StartDevServer(w.ID, "repo:web", ""); err != nil || again != web {
		t.Fatalf("已经在跑应返回同一个终端，也不再问: %v", err)
	}
	if _, err := m.StartDevServer(w.ID, "repo:api", ""); !errors.Is(err, ErrDevNeedsApproval) {
		t.Fatalf("另一条命令要另外同意: %v", err)
	}
	if st, _ := w.DetectTerminalState(web); st != AgentStateIdle {
		t.Fatalf("开发服务器不该影响工作区状态: %s", st)
	}

	// 退出后再启动，换掉旧终端。
	_ = web.PTY.StopGraceful(time.Second)
	next, err := m.StartDevServer(w.ID, "repo:web", "")
	if err != nil || next == web || len(w.Terminals()) != 2 {
		t.Fatalf("应换成新终端: %v %d", err, len(w.Terminals()))
	}
	// 命令一改就重新问。
	writeFile(t, filepath.Join(repo, ".hivetty.json"), `{"run": {"web": "echo changed"}}`)
	_ = m.CloseTerminal(w.ID, next.ID)
	if _, err := m.StartDevServer(w.ID, "", ""); !errors.Is(err, ErrDevNeedsApproval) {
		t.Fatalf("命令改过应重新确认: %v", err)
	}
	writeFile(t, filepath.Join(repo, ".hivetty.json"), `{"run": [1]}`)
	if _, err := m.DevServer(w.ID); err == nil || !strings.Contains(err.Error(), ".hivetty.json") {
		t.Fatalf("写错了应说是哪个文件: %v", err)
	}
}

func TestDevServerUserCommand(t *testing.T) {
	m, w, repo := devFixture(t, "")
	writeFile(t, filepath.Join(repo, "package.json"), `{"scripts":{"dev":"vite"}}`)
	info, err := m.DevServer(w.ID)
	if err != nil || len(info.Commands) != 1 || info.Commands[0].Source != DevSourceDetected {
		t.Fatalf("应认出 package.json 里的命令: %+v %v", info, err)
	}
	if _, err := m.StartDevServer(w.ID, "", info.Commands[0].Command); err == nil {
		t.Fatal("猜出来的命令不能直接运行")
	}
	cmd, off := " echo mine; pwd; sleep 30 ", false
	if err := m.SetDevServer(w.ID, &cmd, &off); err != nil {
		t.Fatal(err)
	}
	if info, _ = m.DevServer(w.ID); len(info.Commands) != 1 || info.Commands[0].ID != DevSourceUser || info.Preview {
		t.Fatalf("应改用自己的命令: %+v", info)
	}
	term, err := m.StartDevServer(w.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "在仓库目录里运行", func() bool { return strings.Contains(string(term.PTY.Tail(4096)), filepath.Base(repo)) })
	empty := ""
	if err := m.SetDevServer(w.ID, &empty, nil); err != nil {
		t.Fatal(err)
	}
	if info, _ = m.DevServer(w.ID); info.Commands[0].Source != DevSourceDetected || info.Preview {
		t.Fatalf("清空后回到认出来的命令，预览开关不变: %+v", info)
	}
}

func TestDevServerReportsURL(t *testing.T) {
	python := "/usr/bin/python3"
	if _, err := os.Stat(python); err != nil {
		t.Skip("没有 python3")
	}
	m, w, _ := devFixture(t, "")
	// 端口 0 由系统分配，不和别的程序撞。
	cmd := python + ` -c 'import http.server as h; s=h.HTTPServer(("127.0.0.1",0),h.SimpleHTTPRequestHandler); print("ready http://127.0.0.1:%d/x/" % s.server_port, flush=True); s.serve_forever()'`
	if err := m.SetDevServer(w.ID, &cmd, nil); err != nil {
		t.Fatal(err)
	}
	term, err := m.StartDevServer(w.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var url string
	waitFor(t, 20*time.Second, "网址", func() bool {
		for _, ti := range w.Info().Terminals {
			if ti.ID == term.ID {
				url = ti.URL
			}
		}
		return url != ""
	})
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, "/x/") {
		t.Fatalf("应用它自己打印的网址: %q", url)
	}
	// 存盘的是普通 shell：重启电脑后不会自己把服务再跑起来。
	for _, pw := range m.snapshotState().Workspaces {
		for _, pt := range pw.Terminals {
			if pt.ID == term.ID && pt.Role != "shell" {
				t.Fatalf("存盘的角色应是 shell: %q", pt.Role)
			}
		}
	}
}

// 升级时进程原样交给新 daemon，它得还认得这是开发服务器，▶ 才不会再起一个。
func TestDevServerSurvivesHandoff(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	dir := plainDir(t, "proj")
	old := newWorkspaceTestManager(t, dir)
	w, err := old.Create(CreateWorkspaceRequest{Agent: "sh", Kind: WorkspaceKindLocal})
	if err != nil {
		t.Fatal(err)
	}
	cmd := "sleep 60"
	if err := old.SetDevServer(w.ID, &cmd, nil); err != nil {
		t.Fatal(err)
	}
	term, err := old.StartDevServer(w.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	pid := term.PTY.Pid()
	h, err := old.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	next := newWorkspaceTestManager(t, dir)
	if _, adopted, err := next.RestoreHandoff(crossExec(t, h)); err != nil || adopted != 2 {
		t.Fatalf("交接: %d %v", adopted, err)
	}
	got, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := got.Terminal(term.ID)
	if err != nil || again.PTY.Pid() != pid || again.Role != TerminalRoleDev || again.DevID != DevSourceUser {
		t.Fatalf("应还是那个开发服务器: %+v %v", again, err)
	}
}
