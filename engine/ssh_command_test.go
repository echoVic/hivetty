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

// useFakeSSH 把 ssh 换成一段脚本。-G 查询统一回答没有配置保活。
func useFakeSSH(t *testing.T, body string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ssh")
	writeExecutableScript(t, bin, "#!/bin/sh\nif [ \"$1\" = -G ]; then echo 'serveraliveinterval 0'; exit 0; fi\n"+body+"\n")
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

func TestBuildSSHCommand(t *testing.T) {
	useFakeSSH(t, "exit 0")
	argv, err := buildSSHCommand("me@dev:2222", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{sshBin, "-t", "-o", "ServerAliveInterval=30", "-p", "2222", "--", "me@dev"}
	if got := argv[4:]; !slices.Equal(got, want) {
		t.Fatalf("ssh 参数 = %q, want %q", got, want)
	}
	argv, err = buildSSHCommand("dev", "~/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(argv, " "); !strings.Contains(got, "-o RemoteCommand=none") || !strings.HasPrefix(argv[len(argv)-1], "exec sh -c ") {
		t.Fatalf("带远端目录的命令异常: %q", argv)
	}
	if _, err := buildSSHCommand("dev", "a\nb"); err == nil {
		t.Fatal("含控制字符的目录应报错")
	}
}

func TestBuildSSHCommandKeepsUserKeepAlive(t *testing.T) {
	for name, probe := range map[string]string{"用户配了保活": "echo 'serveraliveinterval 60'", "查询失败": "exit 1"} {
		bin := filepath.Join(t.TempDir(), "ssh")
		writeExecutableScript(t, bin, "#!/bin/sh\n"+probe+"\n")
		prev := sshBin
		sshBin = bin
		t.Cleanup(func() { sshBin = prev })
		argv, err := buildSSHCommand("dev", "")
		if err != nil || strings.Contains(strings.Join(argv[4:], " "), "ServerAlive") {
			t.Errorf("%s时不应覆盖: %q, %v", name, argv, err)
		}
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
			cmd := exec.Command(bin, "-c", remoteShellCommand(dir))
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
	count := filepath.Join(t.TempDir(), "n")
	t.Setenv("COUNT_FILE", count)
	useFakeSSH(t, `echo x >> "$COUNT_FILE"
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
