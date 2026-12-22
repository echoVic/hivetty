package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// useFakeRemote 让 ssh 在本机执行远端命令，家目录换成一个临时目录，返回这个目录。
// 每次连接的参数记在 args 文件里；before 是执行远端命令之前跑的脚本。
func useFakeRemote(t *testing.T, before string) (home, args string) {
	t.Helper()
	home, args = t.TempDir(), filepath.Join(t.TempDir(), "args")
	useFakeSSH(t, `echo "$*" >> `+args+`
while [ "$1" != -- ]; do shift; done
shift 2
HOME=`+home+`; export HOME; cd
echo "Welcome to the dev machine"
`+before+`
exec /bin/sh -c "$*"`)
	return home, args
}

func writeRemote(t *testing.T, home, name, content string, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUploadSSHFiles(t *testing.T) {
	home, args := useFakeRemote(t, "")
	src := t.TempDir()
	big := strings.Repeat("\x00\xff图", 5000)
	a := writeRemote(t, src, "x/截图 $(touch pwned)'!\\.png", big, 0o600)
	b := writeRemote(t, src, "y/截图 $(touch pwned)'!\\.png", "", 0o600)

	got, err := UploadSSHFiles(context.Background(), "me@dev:2222", []string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] == got[1] || mustRead(t, got[0]) != big || mustRead(t, got[1]) != "" {
		t.Fatalf("上传结果不对: %q", got)
	}
	for _, p := range got {
		if !strings.HasPrefix(p, home+"/.cache/hivetty/uploads/") || filepath.Base(p) != filepath.Base(a) {
			t.Errorf("远端路径 = %q", p)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "pwned")); err == nil {
		t.Error("文件名被当成命令执行了")
	}
	line := mustRead(t, args)
	for _, want := range []string{"BatchMode=yes", "ClearAllForwardings=yes", "RemoteCommand=none", "-p 2222 -- me@dev "} {
		if !strings.Contains(line, want) {
			t.Errorf("ssh 参数缺少 %q: %s", want, line)
		}
	}
}

func TestUploadSSHFilesPrunesOldUploads(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	old := writeRemote(t, home, ".cache/hivetty/uploads/old/a.png", "a", 0o600)
	recent := writeRemote(t, home, ".cache/hivetty/uploads/recent/a.png", "a", 0o600)
	past := time.Now().Add(-9 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Dir(old), past, past); err != nil {
		t.Fatal(err)
	}
	if _, err := UploadSSHFiles(context.Background(), "dev", []string{recent}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("一周前的上传没有清理")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("清理了最近的上传")
	}
}

func TestSSHScriptErrors(t *testing.T) {
	f := writeRemote(t, t.TempDir(), "a", "a", 0o600)
	useFakeSSH(t, `echo "me@dev: Permission denied (publickey)." >&2; exit 255`)
	if _, err := UploadSSHFiles(context.Background(), "dev", []string{f}); err == nil || !strings.Contains(err.Error(), "免密登录") || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("连不上时的错误 = %v", err)
	}
	if _, err := UploadSSHFiles(context.Background(), "dev", []string{filepath.Dir(f)}); err == nil {
		t.Error("应拒绝目录")
	}
	useFakeSSH(t, `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := UploadSSHFiles(ctx, "dev", []string{f}); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("超时没有生效: %v %v", err, time.Since(start))
	}
}

const remoteClaudeSettings = `{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`

func TestSetSSHAgentHooks(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	ctx := context.Background()
	if _, err := SetSSHAgentHooks(ctx, "dev", true); err == nil || !strings.Contains(err.Error(), "~/.claude") {
		t.Fatalf("没有 agent 时应报错，实际 %v", err)
	}

	// settings.json 是指向 dotfiles 的符号链接，权限 0600。
	real := writeRemote(t, home, "dotfiles/settings.json", remoteClaudeSettings, 0o600)
	link := filepath.Join(home, ".claude/settings.json")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	codex := writeRemote(t, home, ".codex/config.toml", "model = \"gpt\"\n[tools]\nx = 1\n", 0o644)

	res, err := SetSSHAgentHooks(ctx, "dev", true)
	if err != nil || !res.Claude || !res.Codex || res.CodexCustom {
		t.Fatalf("接入结果 %+v %v", res, err)
	}
	bin := home + "/.hivetty/agent-status"
	if st, err := os.Stat(bin); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("上报脚本 %v %v", st, err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Error("符号链接被换成了普通文件")
	}
	if st, _ := os.Stat(real); st.Mode().Perm() != 0o600 {
		t.Errorf("权限变成了 %v", st.Mode())
	}
	installed := mustRead(t, real)
	if !strings.Contains(installed, bin+" hook claude Stop") || !strings.Contains(installed, "say done") || !strings.Contains(installed, `"opus"`) {
		t.Errorf("settings.json = %s", installed)
	}
	if mustRead(t, real+".hivetty-bak") != remoteClaudeSettings {
		t.Error("没有备份原文件")
	}
	if !strings.HasPrefix(mustRead(t, codex), "model = \"gpt\"\nnotify = [\""+bin+"\"") {
		t.Errorf("config.toml = %s", mustRead(t, codex))
	}

	if _, err := SetSSHAgentHooks(ctx, "dev", true); err != nil || mustRead(t, real) != installed {
		t.Errorf("重复接入应不变: %v", err)
	}
	if _, err := SetSSHAgentHooks(ctx, "dev", false); err != nil {
		t.Fatal(err)
	}
	var want, got any
	_ = json.Unmarshal([]byte(remoteClaudeSettings), &want)
	_ = json.Unmarshal([]byte(mustRead(t, real)), &got)
	w, _ := json.Marshal(want)
	g, _ := json.Marshal(got)
	if string(w) != string(g) || strings.Contains(mustRead(t, codex), "notify") {
		t.Errorf("移除后没有还原: %s\n%s", g, mustRead(t, codex))
	}
	if strings.Contains(mustRead(t, bin), "7501") {
		t.Error("移除后脚本仍会上报")
	}
}

func TestSetSSHAgentHooksLeavesOthersAlone(t *testing.T) {
	home, _ := useFakeRemote(t, "")
	foreign := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/Applications/Hivetty.app/hivettyctl hook claude Stop"}]}]}}`
	p := writeRemote(t, home, ".claude/settings.json", foreign, 0o644)
	for _, enable := range []bool{true, false} {
		if _, err := SetSSHAgentHooks(context.Background(), "dev", enable); err == nil || mustRead(t, p) != foreign {
			t.Errorf("enable=%v：动了另一个 Hivetty 的 hooks（%v）", enable, err)
		}
	}
	writeRemote(t, home, ".claude/settings.json", "{broken", 0o644)
	if _, err := SetSSHAgentHooks(context.Background(), "dev", true); err == nil || mustRead(t, p) != "{broken" || strings.Contains(err.Error(), os.TempDir()) {
		t.Errorf("损坏的配置应原样保留: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	custom := "notify = [\"my-notify\"]\n"
	c := writeRemote(t, home, ".codex/config.toml", custom, 0o644)
	res, err := SetSSHAgentHooks(context.Background(), "dev", true)
	if err != nil || !res.CodexCustom || res.Codex || mustRead(t, c) != custom {
		t.Errorf("用户自己的 notify 应保留: %+v %v", res, err)
	}
}

func TestSetSSHAgentHooksDetectsConcurrentEdit(t *testing.T) {
	// 第二次连接（写入）之前，配置被别人改了。
	home, args := useFakeRemote(t, "")
	useFakeRemoteEdit := `[ "$(wc -l < ` + args + `)" -gt 1 ] && echo '{"theirs":1}' > "$HOME/.claude/settings.json"`
	useFakeSSH(t, `echo x >> `+args+`
while [ "$1" != -- ]; do shift; done
shift 2
HOME=`+home+`; export HOME
`+useFakeRemoteEdit+`
exec /bin/sh -c "$*"`)
	p := writeRemote(t, home, ".claude/settings.json", remoteClaudeSettings, 0o644)
	if _, err := SetSSHAgentHooks(context.Background(), "dev", true); err == nil {
		t.Error("应报错")
	}
	if got := mustRead(t, p); got != "{\"theirs\":1}\n" {
		t.Errorf("覆盖了别人的改动: %s", got)
	}
}

// 真实流程：装好的脚本由脱离终端的 hook 进程执行，状态要从 SSH 终端回到工作区。
func TestSSHAgentStatusReachesWorkspace(t *testing.T) {
	m, _ := newSSHTestManager(t)
	w := createSSH(t, m)
	events, unsub := m.SubscribeEvents()
	defer unsub()
	script := filepath.Join(t.TempDir(), "agent-status")
	writeExecutableScript(t, script, string(sshAgentStatusScript))
	hook := func(event, payload string) {
		t.Helper()
		// python 的 start_new_session 等于 setsid：hook 没有控制终端，只能沿父进程找。
		line := `python3 -c 'import subprocess,sys;subprocess.run([sys.argv[1],"hook","claude",sys.argv[2]],input=sys.argv[3].encode(),start_new_session=True)' ` +
			script + ` ` + event + ` '` + payload + "'\n"
		if _, err := w.PTY().Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	state := func(want, detail string) {
		t.Helper()
		waitFor(t, 8*time.Second, "状态 "+want, func() bool {
			got, r := w.DetectState()
			return got == want && r.Source == "osc7501" && strings.Contains(r.Detail, detail)
		})
	}
	hook("PreToolUse", `{"tool_input":{"x":"\"tool_name\":\"Evil\""},"tool_name":"Bash"}`)
	state(AgentStateWorking, "Running Bash")
	time.Sleep(900 * time.Millisecond) // 让状态监视先看到 working
	hook("Stop", `{"last_assistant_message":"secret"}`)
	state(AgentStateDone, "")
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type != EventNotification {
				continue
			}
			if ev.Data["title"] != "Claude" || ev.Data["push"] != true {
				t.Fatalf("通知 = %+v", ev)
			}
			if info := w.Info(); info.UnreadCount != 1 {
				t.Fatalf("未读 = %d", info.UnreadCount)
			}
			hook("SessionEnd", `{}`)
			waitFor(t, 8*time.Second, "状态清除", func() bool { root, _ := w.PTY().ProgramStatus(); return root == nil })
			return
		case <-deadline:
			t.Fatal("没有收到完成通知")
		}
	}
}

func TestSSHAgentStatusStale(t *testing.T) {
	now := time.Now()
	ago := func(s float64) time.Time { return now.Add(-time.Duration(s * float64(time.Second))) }
	for _, c := range []struct {
		name            string
		app, state      string
		at, lastIn, out time.Time
		want            bool
	}{
		{"还在刷新画面", "claude", AgentStateWorking, ago(60), ago(60), ago(1), false},
		{"按 Esc 后安静了", "claude", AgentStateWorking, ago(60), ago(20), ago(19), true},
		{"刚开始", "claude", AgentStateWorking, ago(2), ago(2), ago(30), false},
		{"等确认，没人动", "claude", AgentStateBlocked, ago(60), ago(90), ago(60), false},
		{"只移动了选项", "claude", AgentStateBlocked, ago(60), ago(10), ago(9.9), false},
		{"答复后继续工作", "claude", AgentStateBlocked, ago(60), ago(10), ago(1), true},
		{"Claude Code 自己上报的", "claude-code", AgentStateWorking, ago(60), ago(20), ago(19), true},
		{"别的程序不受影响", "make", AgentStateWorking, ago(60), ago(60), ago(60), false},
	} {
		if got := sshAgentStatusStale(&ProgramStatus{App: c.app, State: c.state, UpdatedAt: c.at}, c.lastIn, c.out, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestSSHWorkspaceInputUploadsImages(t *testing.T) {
	m, _ := newSSHTestManager(t)
	w := createSSH(t, m)
	home, _ := useFakeRemote(t, "")
	img := writeRemote(t, t.TempDir(), "photo.png", "PNG", 0o600)
	if err := m.Input(w.ID, "", InputRequest{Images: []string{img}}); err != nil {
		t.Fatal(err)
	}
	// shell 回显长路径时会折行，去掉空白再比。
	screen := func() string { return strings.Join(strings.Fields(string(w.PTY().Scrollback())), "") }
	waitFor(t, 5*time.Second, "粘贴远端路径", func() bool { return strings.Contains(screen(), home+"/.cache/hivetty/uploads/") })
	if strings.Contains(screen(), img) {
		t.Error("粘贴了本机路径")
	}
}

// tmux 会吞掉不认识的序列，所以要写给连着 tmux 的终端，而不是 agent 自己所在的终端。
func TestSSHAgentStatusWritesToTmuxClient(t *testing.T) {
	m, _ := newSSHTestManager(t)
	pane, client := createSSH(t, m), createSSH(t, m)
	dir := t.TempDir()
	script, ttyFile := filepath.Join(dir, "agent-status"), filepath.Join(dir, "tty")
	writeExecutableScript(t, script, string(sshAgentStatusScript))
	writeExecutableScript(t, filepath.Join(dir, "tmux"), "#!/bin/sh\n[ \"$1 $2 $3\" = 'list-clients -t %7' ] && cat "+ttyFile+"\n")
	if _, err := client.PTY().Write([]byte("tty > " + ttyFile + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "客户端终端", func() bool { b, _ := os.ReadFile(ttyFile); return strings.HasPrefix(string(b), "/dev/") })
	cmd := "echo '{\"notification_type\":\"elicitation_dialog\"}' | TMUX=x TMUX_PANE=%7 PATH=" + dir + ":$PATH " + script + " hook claude Notification\n"
	if _, err := pane.PTY().Write([]byte(cmd)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "等待回答", func() bool {
		st, r := client.DetectState()
		return st == AgentStateBlocked && r.Rule == "question"
	})
	if root, _ := pane.PTY().ProgramStatus(); root != nil {
		t.Errorf("状态写到了 tmux 窗格里: %+v", root)
	}
}
