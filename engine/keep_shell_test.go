package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// keepShell 是一个跑着假 Claude 的终端，Claude 没了以后回到 shell。
type keepShell struct {
	t   *testing.T
	ps  *pty.Session
	dir string
}

// newKeepShell 启动它：agent 是假 Claude 的脚本，wrap 是要套在外面的启动命令。
func newKeepShell(t *testing.T, shell, agent string, wrap ...string) *keepShell {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	writeExecutableScript(t, bin, "#!/bin/bash\necho $$ > '"+filepath.Join(dir, "pid")+"'\n"+agent+"\n")
	argv, _ := buildInteractiveCommand(Agent{Name: "claude", Bin: bin, KeepShell: true}, "w", shell)
	// 用空的 HOME，不读用户自己的 shell 配置。
	ps, err := pty.Spawn(dir, []string{"HOME=" + dir, "HISTFILE="}, defaultCols, defaultRows, append(wrap, argv...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ps.StopGraceful(time.Second) })
	return &keepShell{t: t, ps: ps, dir: dir}
}

// frozenAgent 从不读输入。
const frozenAgent = "stty raw -echo\nprintf ready\nexec -a claude sleep 60"

func (k *keepShell) output() string { return string(k.ps.Scrollback()) }

func (k *keepShell) wait(want string) {
	k.t.Helper()
	waitFor(k.t, 10*time.Second, want, func() bool { return strings.Contains(k.output(), want) })
}

func (k *keepShell) kill() {
	k.t.Helper()
	raw, err := os.ReadFile(filepath.Join(k.dir, "pid"))
	if err != nil {
		k.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		k.t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		k.t.Fatal(err)
	}
}

var shellPrompt = regexp.MustCompile(`[$%#] $`)

// waitPrompt 等 Agent 退出后的 shell 画出提示符。
func (k *keepShell) waitPrompt() {
	k.t.Helper()
	waitFor(k.t, 10*time.Second, "shell 的提示符", func() bool {
		_, after, ok := strings.Cut(stripANSI(k.ps.Scrollback()), "code=137")
		return ok && shellPrompt.MatchString(after)
	})
}

// 卡死的 Agent 没读走的消息留在终端里。它被结束以后，后面的 shell 不能把这些当成命令执行。
func TestKeepShellDropsUnreadInput(t *testing.T) {
	useUILanguage(t, "zh")
	for _, shell := range []string{"/bin/bash", "/bin/sh"} {
		for name, c := range map[string]struct {
			filler int
			limit  time.Duration // 写多久放弃；0 表示 Agent 没了时还在写
		}{
			"短的":        {0, time.Second},
			"长的，写了一半放弃": {600, 300 * time.Millisecond},
			"长的，还在写":    {600, 0},
		} {
			t.Run(filepath.Base(shell)+"/"+name, func(t *testing.T) {
				t.Parallel()
				k := newKeepShell(t, shell, frozenAgent)
				k.wait("ready")
				time.Sleep(100 * time.Millisecond) // 等它 exec 完
				mark := filepath.Join(k.dir, "mark")
				touch := "\ntouch " + mark + "\n"
				msg := authorPrompt(reviewState{ReviewLoop: ReviewLoop{Reviewer: "codex", Round: 1, MaxRounds: 3, Rounds: []ReviewRound{{N: 1, Findings: []ReviewFinding{
					{Severity: SeverityMust, File: "a.go", Line: 1, Body: "x" + touch + strings.Repeat("long ", c.filler) + touch},
				}}}}})
				lift := func() {}
				if c.limit > 0 {
					lift = k.ps.LimitWrites(c.limit)
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = writePastes(k.ps, nil, msg, true)
					lift()
				}()
				if c.limit > 0 {
					<-done
				} else {
					time.Sleep(300 * time.Millisecond)
				}
				k.kill()
				k.waitPrompt()
				if _, err := k.ps.Write([]byte("echo typed-$((40+2))\r")); err != nil {
					t.Fatal(err)
				}
				k.wait("typed-42") // 提示符出来以后打的字照常有用
				if _, err := os.Stat(mark); err == nil {
					t.Errorf("意见里的一行被当成命令执行了:\n%s", stripANSI(k.ps.Scrollback()))
				}
			})
		}
	}
}

// 一直有输入进来时也要让 shell 出来，读的时候不能打印报错。
func TestKeepShellDoesNotWaitForInputToStop(t *testing.T) {
	useUILanguage(t, "zh")
	for name, c := range map[string]struct{ agent, key, code string }{
		"卡死后被结束":    {frozenAgent, "y", "137"},
		"连按 Ctrl-C": {"printf ready\nexec -a claude sleep 60", "\x03", "130"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newKeepShell(t, "/bin/sh", c.agent)
			k.wait("ready")
			time.Sleep(100 * time.Millisecond)
			stop, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for {
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
						_, _ = k.ps.Write([]byte(c.key))
					}
				}
			}()
			if c.code == "137" {
				k.kill()
			}
			k.wait("code=" + c.code)
			close(stop)
			<-stopped
			_, rest, _ := strings.Cut(k.output(), "ready")
			before, _, _ := strings.Cut(stripANSI([]byte(shellKilledNote.ReplaceAllString(rest, ""))), "[claude")
			// 终端设置还原以后，还在进来的按键会照常回显。
			if before = strings.NewReplacer("^C", "", "y", "").Replace(before); strings.TrimSpace(before) != "" {
				t.Errorf("多打印了东西: %q", before)
			}
		})
	}
}

// shellKilledNote 是 sh 自己在命令被结束时打印的一行。
var shellKilledNote = regexp.MustCompile(`(?m)^_: line \d+: +\d+ Killed.*\n`)

// withoutPendin 去掉 macOS 从 raw 换回来时自己加上的 PENDIN，下一次读输入它就没了。
func withoutPendin(settings string) string {
	return regexp.MustCompile(`lflag=[0-9a-f]+`).ReplaceAllStringFunc(settings, func(s string) string {
		v, _ := strconv.ParseUint(strings.TrimPrefix(s, "lflag="), 16, 64)
		return "lflag=" + strconv.FormatUint(v&^0x20000000, 16)
	})
}

// Agent 改过的终端设置要还原成它启动之前的样子，用户自己的退格键之类也在里面；中间不多打印东西。
func TestKeepShellRestoresTerminalSettings(t *testing.T) {
	useUILanguage(t, "zh")
	shell := filepath.Join(t.TempDir(), "shell") // 冒充 shell，只报告终端设置
	writeExecutableScript(t, shell, "#!/bin/sh\nprintf 'AFTER<%s>' \"$(stty -g)\"\nexec cat\n")
	for name, c := range map[string]struct{ agent, code string }{
		"被结束":  {frozenAgent, "137"},
		"自己退出": {"stty raw -echo\nprintf ready\nexit 0", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newKeepShell(t, shell, c.agent, "/bin/sh", "-c", `stty erase ^H iutf8; printf 'BEFORE<%s>' "$(stty -g)"; exec "$@"`, "_")
			k.wait("ready")
			if c.code == "137" {
				time.Sleep(100 * time.Millisecond)
				k.kill()
			}
			k.wait("AFTER<")
			waitFor(t, 5*time.Second, "报告完", func() bool { return strings.HasSuffix(k.output(), ">") })
			before, rest, _ := strings.Cut(strings.TrimPrefix(k.output(), "BEFORE<"), ">")
			between, after, _ := strings.Cut(strings.TrimPrefix(rest, "ready"), "AFTER<")
			if after = withoutPendin(strings.TrimSuffix(after, ">")); after != before {
				t.Errorf("终端设置没有还原:\n%s\n%s", before, after)
			}
			between = shellKilledNote.ReplaceAllString(between, "")
			if got := strings.TrimSpace(stripANSI([]byte(between))); got != "[claude 已退出 (code="+c.code+") · 已回到交互式 Shell，输入 exit 可结束终端]" {
				t.Errorf("多打印了东西: %q", between)
			}
		})
	}
}
