//go:build darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLaunchdDaemonLabel(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:18080": "dev.hivetty.daemon.127.0.0.1-18080",
		"localhost:18291": "dev.hivetty.daemon.localhost-18291",
		"[::1]:18080":     "dev.hivetty.daemon.---1--18080",
	}
	for addr, want := range cases {
		if got := launchdDaemonLabel(addr); got != want {
			t.Errorf("launchdDaemonLabel(%q) = %q, want %q", addr, got, want)
		}
	}
}

// plutil 把生成的 plist 转成 JSON，确认 launchd 读到的就是我们想给的。
func TestLaunchdPlistRoundTrips(t *testing.T) {
	job := launchdJob{
		Label: "dev.hivetty.daemon.test",
		Args:  []string{"/Applications/Hivetty.app/Contents/MacOS/Hivetty", "-daemon", "-repo", "/tmp/a&b <c>"},
		Dir:   "/tmp/a&b <c>",
		Env: []string{
			"HOME=/tmp/isolated-home",
			"PATH=/opt/homebrew/bin:/usr/bin",
			"WEIRD=x&y<z>\"q'",
			"EMPTY=",
			"XPC_SERVICE_NAME=application.dev.hivetty.app.1.2",
			"XPC_FLAGS=0x0",
			"MALFORMED",
		},
		LogPath: "/tmp/hivetty-test/daemon.log",
	}
	path := filepath.Join(t.TempDir(), "job.plist")
	if err := os.WriteFile(path, launchdPlist(job), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", path).CombinedOutput()
	if err != nil {
		t.Fatalf("plutil 读不了生成的 plist: %v\n%s\n%s", err, out, launchdPlist(job))
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"Label":               job.Label,
		"ProgramArguments":    []any{job.Args[0], job.Args[1], job.Args[2], job.Args[3]},
		"WorkingDirectory":    job.Dir,
		"StandardOutPath":     job.LogPath,
		"StandardErrorPath":   job.LogPath,
		"RunAtLoad":           true,
		"KeepAlive":           false,
		"AbandonProcessGroup": true,
		"ProcessType":         "Interactive",
		"ExitTimeOut":         float64(20),
		"EnvironmentVariables": map[string]any{
			"HOME":  "/tmp/isolated-home",
			"PATH":  "/opt/homebrew/bin:/usr/bin",
			"WEIRD": "x&y<z>\"q'",
			"EMPTY": "",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plist 内容不对\n got: %#v\nwant: %#v", got, want)
	}
}

func TestParseLaunchdJobState(t *testing.T) {
	running := "gui/501/dev.hivetty.daemon.x = {\n\tactive count = 1\n\tpath = /tmp/x.plist\n\ttype = LaunchAgent\n\tstate = running\n\n\tprogram = /bin/sh\n\tpid = 84684\n\tlast exit code = (never exited)\n\n\tendpoints = {\n\t\tstate = active\n\t}\n}\n"
	stopped := "gui/501/dev.hivetty.daemon.x = {\n\tactive count = 0\n\tstate = not running\n\n\tendpoints = {\n\t\tstate = active\n\t}\n\tlast exit code = 0\n}\n"
	if got := parseLaunchdJobState(running, nil); got != launchdJobRunning {
		t.Errorf("running 输出解析成了 %v", got)
	}
	if got := parseLaunchdJobState(stopped, nil); got != launchdJobStopped {
		t.Errorf("not running 输出解析成了 %v", got)
	}
	if got := parseLaunchdJobState("Could not find service \"x\" in domain for user gui: 501\n", errors.New("exit status 113")); got != launchdJobAbsent {
		t.Errorf("找不到服务时解析成了 %v", got)
	}
}

// fakeLaunchctl 按预设的 print 结果回答，并记下每次调用。
type fakeLaunchctl struct {
	states       []launchdJobState // 依次作为每次 print 的结果，用完后重复最后一个
	bootstrapErr error
	calls        [][]string
	plist        string // bootstrap 时那个 plist 文件的内容
}

func (f *fakeLaunchctl) run(args ...string) (string, error) {
	f.calls = append(f.calls, args)
	switch args[0] {
	case "print":
		st := f.states[0]
		if len(f.states) > 1 {
			f.states = f.states[1:]
		}
		switch st {
		case launchdJobRunning:
			return "\tstate = running\n\tpid = 42\n", nil
		case launchdJobStopped:
			return "\tstate = not running\n", nil
		}
		return "Could not find service", errors.New("exit status 113")
	case "bootstrap":
		b, err := os.ReadFile(args[2])
		if err != nil {
			return "", fmt.Errorf("bootstrap 时 plist 不存在: %w", err)
		}
		f.plist = string(b)
		if f.bootstrapErr != nil {
			return "Bootstrap failed: 5: Input/output error", f.bootstrapErr
		}
	}
	return "", nil
}

func (f *fakeLaunchctl) verbs() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, c[0])
	}
	return out
}

func TestStartLaunchdJob(t *testing.T) {
	job := launchdJob{Label: "dev.hivetty.daemon.test", Args: []string{"/bin/true"}, Dir: "/tmp", LogPath: "/tmp/x.log"}
	cases := []struct {
		name         string
		states       []launchdJobState
		bootstrapErr error
		wantVerbs    []string
		wantErr      bool
	}{
		{"没加载过就加载", []launchdJobState{launchdJobAbsent}, nil, []string{"print", "bootstrap"}, false},
		{"已在运行就不动它", []launchdJobState{launchdJobRunning}, nil, []string{"print"}, false},
		{"加载着但已退出就先卸掉", []launchdJobState{launchdJobStopped}, nil, []string{"print", "bootout", "bootstrap"}, false},
		{"加载失败但别的窗口已经拉起来了", []launchdJobState{launchdJobAbsent, launchdJobRunning}, errors.New("exit status 5"), []string{"print", "bootstrap", "print"}, false},
		{"加载失败", []launchdJobState{launchdJobAbsent}, errors.New("exit status 5"), []string{"print", "bootstrap", "print"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := &fakeLaunchctl{states: tc.states, bootstrapErr: tc.bootstrapErr}
			err := startLaunchdJob(f.run, 501, dir, job)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(f.verbs(), tc.wantVerbs) {
				t.Fatalf("调用顺序 %v, want %v", f.verbs(), tc.wantVerbs)
			}
			for _, c := range f.calls {
				switch c[0] {
				case "print", "bootout":
					if want := "gui/501/" + job.Label; c[1] != want {
						t.Errorf("%s 的目标是 %q, want %q", c[0], c[1], want)
					}
				case "bootstrap":
					if c[1] != "gui/501" {
						t.Errorf("bootstrap 的域是 %q", c[1])
					}
					if !strings.Contains(f.plist, "<string>"+job.Label+"</string>") {
						t.Errorf("加载的不是这个任务的 plist:\n%s", f.plist)
					}
				}
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
				t.Errorf("plist 文件没删: %v", left)
			}
		})
	}
}

// 真的交给 launchd 跑一个 /bin/sh，确认它不是我们的子进程、拿到的是我们给的 HOME。
// 会动当前用户的 launchd，所以默认不跑：HIVETTY_TEST_LAUNCHD=1 go test -run TestLaunchdJobRunsOutsideCaller .
func TestLaunchdJobRunsOutsideCaller(t *testing.T) {
	if os.Getenv("HIVETTY_TEST_LAUNCHD") != "1" {
		t.Skip("设置 HIVETTY_TEST_LAUNCHD=1 才跑")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out.txt")
	job := launchdJob{
		Label:   fmt.Sprintf("dev.hivetty.test.%d", os.Getpid()),
		Args:    []string{"/bin/sh", "-c", `echo "$HOME|$PPID" > "$OUT"; sleep 30`},
		Dir:     dir,
		Env:     []string{"HOME=" + dir, "OUT=" + out},
		LogPath: filepath.Join(dir, "job.log"),
	}
	uid := os.Getuid()
	target := fmt.Sprintf("gui/%d/%s", uid, job.Label)
	t.Cleanup(func() { _, _ = runLaunchctl("bootout", target) })

	if err := startLaunchdJob(runLaunchctl, uid, dir, job); err != nil {
		t.Fatal(err)
	}
	var line string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
			line = strings.TrimSpace(string(b))
			break
		}
	}
	if want := dir + "|1"; line != want {
		t.Fatalf("任务报告 %q, want %q", line, want)
	}
	if st := launchdState(runLaunchctl, target); st != launchdJobRunning {
		t.Fatalf("任务状态 %v, want running", st)
	}
	pid := launchdJobPID(t, target)

	// 再来一次应当认出它在运行，不重复加载。
	if err := startLaunchdJob(runLaunchctl, uid, dir, job); err != nil {
		t.Fatal(err)
	}
	if got := launchdJobPID(t, target); got != pid {
		t.Fatalf("运行中的任务被重新拉起了：pid %d -> %d", pid, got)
	}

	// 进程退出后任务还挂在 launchd 里，下一次要能卸掉重新加载。
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); launchdState(runLaunchctl, target) != launchdJobStopped; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("任务进程退出后状态没变成 not running")
		}
	}
	_ = os.Remove(out)
	if err := startLaunchdJob(runLaunchctl, uid, dir, job); err != nil {
		t.Fatal(err)
	}
	if got := launchdJobPID(t, target); got == pid || got == 0 {
		t.Fatalf("重新加载后 pid = %d（原来 %d）", got, pid)
	}
}

func launchdJobPID(t *testing.T, target string) int {
	t.Helper()
	out, err := runLaunchctl("print", target)
	if err != nil {
		t.Fatalf("launchctl print: %v\n%s", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "\tpid = "); ok {
			pid, _ := strconv.Atoi(strings.TrimSpace(v))
			return pid
		}
	}
	return 0
}

// bootout 之后 launchd 还要一会儿才清掉任务；要等它清完才算停好。
func TestStopLaunchdJobWaitsUntilJobIsGone(t *testing.T) {
	f := &fakeLaunchctl{states: []launchdJobState{launchdJobRunning, launchdJobStopped, launchdJobStopped, launchdJobAbsent}}
	if err := stopLaunchdJob(f.run, 501, "dev.hivetty.daemon.test", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	want := []string{"print", "bootout", "print", "print", "print"}
	if !reflect.DeepEqual(f.verbs(), want) {
		t.Fatalf("调用顺序 %v, want %v", f.verbs(), want)
	}

	absent := &fakeLaunchctl{states: []launchdJobState{launchdJobAbsent}}
	if err := stopLaunchdJob(absent.run, 501, "dev.hivetty.daemon.test", time.Second); err == nil {
		t.Fatalf("不是 launchd 任务时应报错")
	}
	if !reflect.DeepEqual(absent.verbs(), []string{"print"}) {
		t.Fatalf("不是 launchd 任务时不应 bootout: %v", absent.verbs())
	}

	stuck := &fakeLaunchctl{states: []launchdJobState{launchdJobRunning}}
	if err := stopLaunchdJob(stuck.run, 501, "dev.hivetty.daemon.test", 300*time.Millisecond); err == nil {
		t.Fatalf("任务一直清不掉时应超时报错")
	}
}
