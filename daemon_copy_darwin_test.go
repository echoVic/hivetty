package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/echoVic/hivetty/engine"
)

const testCopyAddr = "127.0.0.1:18999"

// 由 TestDaemonRunsFromItsOwnCopy 当成应用里的程序启动，报告换到副本之后的样子。
func TestDaemonCopyHelper(t *testing.T) {
	out := os.Getenv("HIVETTY_TEST_COPY_OUT")
	if out == "" {
		t.Skip("只由 TestDaemonRunsFromItsOwnCopy 启动")
	}
	err := runFromOwnCopy(testCopyAddr)
	exe, _ := os.Executable()
	program, _ := engine.ProgramPath()
	r := copyReport{PID: os.Getpid(), Exe: exe, Program: program, Hook: engine.ResolveHookBinary(), Args: os.Args, LeakedEnv: os.Getenv(daemonOriginEnv), Copied: runsFromOwnCopy()}
	if err != nil {
		r.Err = err.Error()
	}
	raw, _ := json.Marshal(r)
	if err := os.WriteFile(out, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

type copyReport struct {
	PID                                int
	Exe, Program, Hook, LeakedEnv, Err string
	Args                               []string
	Copied                             bool
}

// fakeApp 做一个以测试程序为主程序的应用包。
func fakeApp(t *testing.T) (bundle, exe string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle = filepath.Join(dir, "Hivetty.app")
	exe = filepath.Join(bundle, "Contents", "MacOS", "Hivetty")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/cp", "-c", self, exe).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bundle, exe
}

// startCopyHelper 在 home 下启动应用里的程序 exe，返回它的进程号和它报告的样子。
func startCopyHelper(t *testing.T, exe, home string, args ...string) (int, copyReport) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "report.json")
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "HOME="+home, "HIVETTY_TEST_COPY_OUT="+out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var r copyReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, r
}

var copyHelperArgs = []string{"-test.run=^TestDaemonCopyHelper$", "-test.count=1"}

// 系统第一次运行一个新文件时要扫描它，将近一秒，所以应用没变就接着用上次的副本；
// 应用变了、或者副本坏了，要重新复制。
func TestDaemonCopyIsReusedUntilTheAppChanges(t *testing.T) {
	_, exe := fakeApp(t)
	home := t.TempDir()
	_, first := startCopyHelper(t, exe, home, copyHelperArgs...)
	before, err := os.Stat(first.Exe)
	if err != nil {
		t.Fatal(err)
	}
	_, again := startCopyHelper(t, exe, home, copyHelperArgs...)
	after, err := os.Stat(again.Exe)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("应用没变时应接着用同一份副本：%s → %s (%v)", first.Exe, again.Exe, err)
	}

	if err := os.Truncate(first.Exe, 100); err != nil {
		t.Fatal(err)
	}
	if _, fixed := startCopyHelper(t, exe, home, copyHelperArgs...); !fixed.Copied || fixed.Err != "" {
		t.Fatalf("副本坏了应重新复制：copied=%v err=%q", fixed.Copied, fixed.Err)
	}

	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(exe, later, later); err != nil {
		t.Fatal(err)
	}
	if _, updated := startCopyHelper(t, exe, home, copyHelperArgs...); !updated.Copied || updated.Exe == first.Exe {
		t.Fatalf("应用变了应换一份副本，还是 %s（copied=%v err=%q）", updated.Exe, updated.Copied, updated.Err)
	}
}

// daemon 一启动就换成从自己的副本运行：进程号和参数不变，对外仍说自己是应用里的那个程序。
func TestDaemonRunsFromItsOwnCopy(t *testing.T) {
	_, exe := fakeApp(t)
	home, args := t.TempDir(), copyHelperArgs
	pid, r := startCopyHelper(t, exe, home, args...)
	copies := filepath.Join(home, "Library", "Application Support", "hivetty")
	if !strings.HasPrefix(r.Exe, copies) || !r.Copied || r.Err != "" {
		t.Fatalf("应从 %s 下的副本运行，实际是 %s（copied=%v err=%q）", copies, r.Exe, r.Copied, r.Err)
	}
	if r.PID != pid {
		t.Fatalf("进程号变了：%d → %d", pid, r.PID)
	}
	if r.Program != exe || r.Hook != exe {
		t.Fatalf("对外应仍是应用里的程序 %s，实际 program=%s hook=%s", exe, r.Program, r.Hook)
	}
	if !slices.Equal(r.Args, append([]string{exe}, args...)) {
		t.Fatalf("参数变了：%q", r.Args)
	}
	if r.LeakedEnv != "" {
		t.Fatalf("%s 不该留给终端：%q", daemonOriginEnv, r.LeakedEnv)
	}
}

func TestAppBundleOf(t *testing.T) {
	for exe, want := range map[string]string{
		"/Applications/Hivetty.app/Contents/MacOS/Hivetty": "/Applications/Hivetty.app",
		"/tmp/go-build1/exe/hivetty":                       "",
		"/opt/Contents/MacOS/Hivetty":                      "",
		"/Applications/Hivetty.app/Contents/Resources/x":   "",
	} {
		if got := appBundleOf(exe); got != want {
			t.Errorf("appBundleOf(%s) = %q，应为 %q", exe, got, want)
		}
	}
}

// 副本要独立于应用：应用的包删掉以后它完好无损，也不带「从网上下载」的标记。
func TestCopyBundleSurvivesTheOriginal(t *testing.T) {
	bundle, exe := fakeApp(t)
	if out, err := exec.Command("/usr/bin/xattr", "-w", "com.apple.quarantine", "0081;00000000;Safari;", exe).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copies", "1")
	if err := copyBundle(bundle, dst); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(bundle); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dst, "Contents", "MacOS", "Hivetty")
	got, err := os.Stat(copied)
	if err != nil || got.Size() != want.Size() || got.Mode() != want.Mode() {
		t.Fatalf("副本不完整：%v %v", got, err)
	}
	if out, err := exec.Command("/usr/bin/xattr", "-r", dst).CombinedOutput(); err != nil || strings.Contains(string(out), "quarantine") {
		t.Fatalf("副本还带着隔离标记：%v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dst, "Contents", "Info.plist")); err != nil {
		t.Fatal(err)
	}
}

// 清理只动这个地址自己的旧副本，正在用的留着。
func TestRemoveOldDaemonCopies(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, other := daemonCopyDir(testCopyAddr), daemonCopyDir("127.0.0.1:18998")
	for _, d := range []string{filepath.Join(dir, "old", "Contents"), filepath.Join(dir, "mine", "Contents"), filepath.Join(other, "old", "Contents")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	removeOldDaemonCopies(testCopyAddr, filepath.Join(dir, "mine", "Contents", "MacOS", "Hivetty"))
	for p, want := range map[string]bool{filepath.Join(dir, "old"): false, filepath.Join(dir, "mine"): true, filepath.Join(other, "old"): true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s 在=%v，应为 %v", p, err == nil, want)
		}
	}
}
