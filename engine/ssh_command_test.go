package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/engine/vtscreen"
)

// useFakeSSH 把 ssh 换成一段脚本。-G 查询统一回答没有配置保活、自己配了 ControlPath（不共享连接）。
func useFakeSSH(t *testing.T, body string) {
	t.Helper()
	setSSHBin(t, "if [ \"$1\" = -G ]; then echo 'serveraliveinterval 0'; echo 'controlpath /x'; exit 0; fi\n"+body)
}

func setSSHBin(t *testing.T, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ssh")
	writeExecutableScript(t, bin, "#!/bin/sh\n"+script+"\n")
	prev := sshBin
	sshBin = bin
	t.Cleanup(func() { sshBin = prev })
}

func TestParseSSHHost(t *testing.T) {
	for in, want := range map[string]sshTarget{
		"dev":             {dest: "dev"},
		" me@10.0.0.2 ":   {dest: "me@10.0.0.2"},
		"dev:2222":        {dest: "dev", port: "2222"},
		"me@dev:2222":     {dest: "me@dev", port: "2222"},
		"[fe80::1]:22":    {dest: "fe80::1", port: "22"},
		"me@[fe80::1]":    {dest: "me@fe80::1"},
		"fe80::1":         {dest: "fe80::1"},
		"a@corp.com@jump": {dest: "a@corp.com@jump"},
	} {
		got, err := parseSSHHost(in)
		if err != nil || got != want {
			t.Errorf("parseSSHHost(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", " ", "-oProxyCommand=touch", "me@-oX", "-l@dev", "@dev", "me@", "a b", "a\nb",
		"dev:", "dev:0", "dev:65536", "dev:x", "[fe80::1", "[fe80::1]x", "[]:22",
	} {
		if got, err := parseSSHHost(in); err == nil {
			t.Errorf("parseSSHHost(%q) 应报错，实际 %+v", in, got)
		}
	}
}

// useScriptSSH 把 ssh 换成一段脚本，-G 查询也交给脚本自己处理。
// HOME 换成临时目录，免得在真实的家目录里建 socket 目录；它的路径太长，所以默认不共享连接。
func useScriptSSH(t *testing.T, script string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	setSSHBin(t, script)
}

func TestBuildSSHCommand(t *testing.T) {
	argv, err := buildSSHCommand("me@dev:2222", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", "", sshBin, "-t", "-p", "2222", "--", "me@dev"}
	if got := argv[4:]; !slices.Equal(got, want) {
		t.Fatalf("ssh 参数 = %q, want %q", got, want)
	}
	argv, err = buildSSHCommand("dev", "~/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := argv[7:]; argv[4] != "" || !strings.HasPrefix(argv[5], "exec sh -c ") || !slices.Equal(got, []string{"-t", "--", "dev"}) {
		t.Fatalf("带远端目录的命令异常: %q", argv)
	}
	if _, err := buildSSHCommand("dev", "a\nb"); err == nil {
		t.Fatal("含控制字符的目录应报错")
	}
}

// 恢复时 daemon 还没开始监听，构造命令不能等任何外部进程。
func TestBuildSSHCommandRunsNothing(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	t.Setenv("RAN_FILE", ran)
	useScriptSSH(t, `echo x >> "$RAN_FILE"`)
	if _, err := buildSSHCommand("me@dev:2222", "~/work"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("buildSSHCommand 执行了 ssh: %v", err)
	}
}

func TestSSHWrapperAddsKeepAlive(t *testing.T) {
	const added = "-o\nServerAliveInterval=30\n"
	for _, c := range []struct{ name, probe, prefix string }{
		{"没配保活", "echo 'user me'; echo 'serveraliveinterval 0'", added},
		{"用户配了保活", "echo 'serveraliveinterval 60'", ""},
		{"查询失败", "echo 'serveraliveinterval 0'; exit 1", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			probed, ran := filepath.Join(dir, "probe"), filepath.Join(dir, "run")
			t.Setenv("PROBE_FILE", probed)
			t.Setenv("RUN_FILE", ran)
			useScriptSSH(t, `if [ "$1" = -G ]; then printf '%s\n' "$@" > "$PROBE_FILE"; `+c.probe+`; exit 0; fi
printf '%s\n' "$@" > "$RUN_FILE"`)
			argv, err := buildSSHCommand("me@dev:2222", "")
			if err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
				t.Fatalf("%v: %q", err, out)
			}
			const args = "-t\n-p\n2222\n--\nme@dev\n"
			for file, want := range map[string]string{probed: "-G\n" + args, ran: c.prefix + args} {
				if got, err := os.ReadFile(file); err != nil || string(got) != want {
					t.Errorf("%s 收到的参数 = %q, %v; want %q", filepath.Base(file), got, err, want)
				}
			}
		})
	}
}

func TestRemoteShellCommandEntersDirWithoutInjection(t *testing.T) {
	home := t.TempDir()
	home, _ = filepath.EvalSymlinks(home)
	login := filepath.Join(home, "login")
	writeExecutableScript(t, login, "#!/bin/sh\npwd\n")
	weird := `a b'c"d\e!f$(touch pwned);` + "`touch pwned`"
	mkdirAll(t, filepath.Join(home, weird))

	for _, sh := range []string{"sh", "bash", "zsh", "tcsh", "fish"} {
		bin, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		for dir, want := range map[string]string{
			"~":                        home,
			"~/" + weird:               filepath.Join(home, weird),
			filepath.Join(home, weird): filepath.Join(home, weird),
			"~/nope":                   home,
			`~/x\'; touch pwned; '`:    home,
		} {
			cmd := exec.Command(bin, "-c", sshTerminal{dir: dir}.startCommand())
			cmd.Dir = home
			cmd.Env = append(os.Environ(), "HOME="+home, "SHELL="+login)
			out, err := cmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Errorf("%s 进入 %q: %q, %v; want %q", sh, dir, out, err, want)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(home, "pwned")); err == nil {
		t.Fatal("目录里的内容被当成命令执行了")
	}
}

func TestSSHWrapperReconnectsOnlyAfter255(t *testing.T) {
	dir := t.TempDir()
	probes := filepath.Join(dir, "probes")
	t.Setenv("PROBE_FILE", probes)
	t.Setenv("COUNT_FILE", filepath.Join(dir, "n"))
	// 查询把 stdin 读光：没接 /dev/null 的话，回车会被它吃掉，连不上第二次。
	useScriptSSH(t, `if [ "$1" = -G ]; then cat >/dev/null; echo probe-noise >&2; echo x >> "$PROBE_FILE"; exit 0; fi
echo x >> "$COUNT_FILE"
[ "$(wc -l < "$COUNT_FILE")" -lt 3 ] && exit 255
exit 7`)
	argv, err := buildSSHCommand("dev", "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("\n\n")
	out, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Fatalf("退出码 = %d, want 7；输出 %q", code, out)
	}
	if n := strings.Count(string(out), "按回车重连"); n != 2 {
		t.Fatalf("应提示重连 2 次，实际 %d：%q", n, out)
	}
	if strings.Contains(string(out), "probe-noise") {
		t.Fatalf("查询的报错应丢掉: %q", out)
	}
	if got, err := os.ReadFile(probes); err != nil || string(got) != "x\n" {
		t.Fatalf("保活查询应只在启动时做一次: %q, %v", got, err)
	}
}

// 断线后复位终端的那串序列不能挪动光标，否则重连提示会盖掉前面的输出。
func TestSSHWrapperNoteKeepsEarlierOutput(t *testing.T) {
	const refused = "ssh: connect to host dev port 22: Connection refused"
	for _, c := range []struct {
		name, out  string
		keep, gone []string
	}{
		{"普通屏幕", `first\r\nsecond\r\n` + refused + `\r\n`, []string{"first", "second", refused}, nil},
		{"全屏程序里断线", `first\r\nsecond\r\n\033[?1049h\033[Hfullscreen`, []string{"first", "second"}, []string{"fullscreen"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			useFakeSSH(t, "printf '"+c.out+"'\nexit 255")
			argv, err := buildSSHCommand("dev", "")
			if err != nil {
				t.Fatal(err)
			}
			// 没有输入：提示打印完，read 读到 EOF 就退出。
			out, _ := exec.Command(argv[0], argv[1:]...).Output()
			screen, err := vtscreen.New(80, 24)
			if err != nil {
				t.Fatal(err)
			}
			defer screen.Close()
			screen.Write(out)
			text := screen.Text()
			last := -1
			for _, line := range append(c.keep, "[SSH ") {
				i := strings.Index(text, line)
				if i <= last {
					t.Fatalf("%q 缺失或顺序不对，屏幕内容：\n%s", line, text)
				}
				last = i
			}
			for _, line := range c.gone {
				if strings.Contains(text, line) {
					t.Errorf("%q 应随全屏画面一起消失，屏幕内容：\n%s", line, text)
				}
			}
		})
	}
}

// 掉线会话留下的颜色和画线字符集不能带到重连提示上。离开全屏会把属性一起恢复，复位要排在它后面。
func TestSSHWrapperNoteResetsAttributes(t *testing.T) {
	// 红色、G0 换成画线字符集、G1 也换成画线字符集并切过去。
	const dirty = `\033[31m\033(0\033)0\016`
	for _, c := range []struct{ name, out string }{
		{"普通屏幕", dirty},
		{"进全屏前就脏了", dirty + `\033[?1049h`},
		{"全屏里弄脏", `\033[?1049h` + dirty},
	} {
		t.Run(c.name, func(t *testing.T) {
			useFakeSSH(t, "printf '"+c.out+"'\nexit 255")
			argv, err := buildSSHCommand("dev", "")
			if err != nil {
				t.Fatal(err)
			}
			out, _ := exec.Command(argv[0], argv[1:]...).Output()
			screen, err := vtscreen.New(80, 24)
			if err != nil {
				t.Fatal(err)
			}
			defer screen.Close()
			screen.Write(out)
			if text := screen.Text(); !strings.Contains(text, "Ctrl-C") {
				t.Errorf("提示被画线字符集改写了:\n%s", text)
			}
			// 提示只应带它自己的暗色。
			if snap := string(screen.Snapshot()); !strings.Contains(snap, "\x1b[0m\x1b[2m[SSH ") {
				t.Errorf("提示带着掉线前的属性: %q", snap)
			}
		})
	}
}
