package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withHome 让 fs.list 把一个临时目录当家目录，返回它（没解析符号链接的写法）。
func withHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	mkdirs(t, home)
	old := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = old })
	return home
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// describe 把列表写成 "alpha repo(git) …"，方便断言。
func describe(l FolderList) string {
	var parts []string
	for _, e := range l.Entries {
		s := e.Name
		if e.Git {
			s += "(git)"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestListFoldersShowsVisibleFoldersOnly(t *testing.T) {
	home := withHome(t)
	mkdirs(t, filepath.Join(home, "alpha"), filepath.Join(home, "repo", ".git"), filepath.Join(home, "wt"),
		filepath.Join(home, "Zeta"), filepath.Join(home, ".secret"))
	writeTestFile(t, filepath.Join(home, "wt", ".git"), "gitdir: /elsewhere\n")
	writeTestFile(t, filepath.Join(home, "notes.txt"), "x")

	got, err := listFolders("")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != home || got.Display != "~" || got.Parent != nil || got.Truncated {
		t.Fatalf("家目录本身: %+v", got)
	}
	if want := "alpha repo(git) wt(git) Zeta"; describe(got) != want {
		t.Fatalf("应列出 %q（只列文件夹、不区分大小写排序、跳过 . 开头的），实际 %q", want, describe(got))
	}
	b, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(b), `"parent":null`) || !strings.Contains(string(b), `"display":"~"`) {
		t.Fatalf("JSON 形状不对: %s %v", b, err)
	}

	sub, err := listFolders(filepath.Join(home, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	if sub.Display != "~/repo" || sub.Parent == nil || *sub.Parent != home || !sub.Git || len(sub.Entries) != 0 {
		t.Fatalf("进入 repo: %+v", sub)
	}
	if b, _ := json.Marshal(sub); !strings.Contains(string(b), `"entries":[]`) {
		t.Fatalf("空文件夹的 entries 应是空数组: %s", b)
	}
}

func TestListFoldersStaysInsideHome(t *testing.T) {
	home := withHome(t)
	outside := t.TempDir()
	mkdirs(t, filepath.Join(home, "links"), filepath.Join(home, "target"), filepath.Join(home, ".secret"))
	writeTestFile(t, filepath.Join(home, "file.txt"), "x")
	for link, target := range map[string]string{
		"in":     filepath.Join(home, "target"),
		"out":    outside,
		"hidden": filepath.Join(home, ".secret"),
		"file":   filepath.Join(home, "file.txt"),
	} {
		if err := os.Symlink(target, filepath.Join(home, "links", link)); err != nil {
			t.Fatal(err)
		}
	}

	got, err := listFolders(filepath.Join(home, "links"))
	if err != nil {
		t.Fatal(err)
	}
	if describe(got) != "in" {
		t.Fatalf("只应列出指向家目录内、不隐藏文件夹的符号链接，实际 %q", describe(got))
	}
	if _, err := listFolders(filepath.Join(home, "links", "in")); err != nil {
		t.Fatalf("指向家目录内的符号链接可以进入: %v", err)
	}
	for _, p := range []string{
		outside, "/etc", "relative/path", filepath.Join(home, ".."), filepath.Join(home, "links", "..", ".."),
		filepath.Join(home, ".secret"), filepath.Join(home, "links", "out"), filepath.Join(home, "links", "hidden"),
	} {
		if _, err := listFolders(p); !errors.Is(err, ErrBadParams) {
			t.Fatalf("%s 应是参数错误，实际 %v", p, err)
		}
	}
	for _, p := range []string{filepath.Join(home, "missing"), filepath.Join(home, "file.txt"), filepath.Join(home, "links", "file")} {
		if _, err := listFolders(p); !errors.Is(err, ErrFolderNotFound) {
			t.Fatalf("%s 应是文件夹不存在，实际 %v", p, err)
		}
	}
	if clean, err := checkDir(filepath.Join(home, "target") + "/"); err != nil || clean != filepath.Join(home, "target") {
		t.Fatalf("checkDir 应返回清理过的路径: %q %v", clean, err)
	}
	if _, err := checkDir(outside); !errors.Is(err, ErrBadParams) {
		t.Fatalf("checkDir 也不能越出家目录: %v", err)
	}
}

func TestListFoldersCapsAt500(t *testing.T) {
	home := withHome(t)
	for i := 0; i <= maxFolderEntries; i++ {
		mkdirs(t, filepath.Join(home, fmt.Sprintf("d%03d", i)))
	}
	got, err := listFolders("")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != maxFolderEntries || !got.Truncated || got.Entries[0].Name != "d000" || got.Entries[maxFolderEntries-1].Name != "d499" {
		t.Fatalf("超过 500 项应截断并标记: %d 项, truncated=%v", len(got.Entries), got.Truncated)
	}
}

func TestListFoldersReportsNoAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	home := withHome(t)
	locked := filepath.Join(home, "locked")
	mkdirs(t, locked)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := listFolders(locked); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("没有权限读的文件夹应返回 ErrNoAccess，实际 %v", err)
	}
}

func TestListFoldersGivesUpAfterTimeout(t *testing.T) {
	withHome(t)
	release := make(chan struct{})
	oldRead, oldTimeout := readDir, folderListTimeout
	readDir = func(string) ([]os.DirEntry, error) { <-release; return nil, nil }
	folderListTimeout = 50 * time.Millisecond
	t.Cleanup(func() { readDir, folderListTimeout = oldRead, oldTimeout })
	// 后注册的先执行：先放行卡住的读取，再换回原来的函数。
	t.Cleanup(func() { close(release) })

	start := time.Now()
	if _, err := listFolders(""); !errors.Is(err, ErrFolderTimeout) {
		t.Fatalf("读取卡住时应返回 ErrFolderTimeout，实际 %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("应在超时后立刻返回，实际等了 %v", d)
	}
}

func TestListFoldersDoesNotProbeProtectedFolders(t *testing.T) {
	home := withHome(t)
	mkdirs(t, filepath.Join(home, "Documents", ".git"), filepath.Join(home, "Documents", "GitHub", "app", ".git"))
	got, err := listFolders("")
	if err != nil {
		t.Fatal(err)
	}
	if describe(got) != "Documents" {
		t.Fatalf("家目录下的 Documents 不探测 .git，实际 %q", describe(got))
	}
	sub, err := listFolders(filepath.Join(home, "Documents", "GitHub"))
	if err != nil || describe(sub) != "app(git)" {
		t.Fatalf("更深的文件夹照常探测: %q %v", describe(sub), err)
	}
}

func TestListFoldersDoesNotProbeProtectedFolderSymlink(t *testing.T) {
	home := withHome(t)
	docs := filepath.Join(home, "Documents")
	mkdirs(t, filepath.Join(docs, ".git"))
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(docs, alias); err != nil {
		t.Fatal(err)
	}
	got, err := listFolders("")
	if err != nil || describe(got) != "alias Documents" {
		t.Fatalf("家目录列表应跳过别名目标的 .git 探测: %q %v", describe(got), err)
	}
	selected, err := listFolders(alias)
	if err != nil || selected.Git {
		t.Fatalf("别名目标应沿用受保护目录的 Git 标记: %+v %v", selected, err)
	}
}

func TestFolderRequestsTimeOutResolvingHome(t *testing.T) {
	home := withHome(t)
	release := make(chan struct{})
	defer close(release)
	oldTimeout := folderListTimeout
	folderListTimeout = 50 * time.Millisecond
	t.Cleanup(func() { folderListTimeout = oldTimeout })
	userHomeDir = func() (string, error) {
		<-release
		return home, nil
	}

	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"list", func() error { _, err := listFolders(""); return err }},
		{"create", func() error { _, err := checkDir(home); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := make(chan error, 1)
			go func() { result <- tc.run() }()
			select {
			case err := <-result:
				if !errors.Is(err, ErrFolderTimeout) {
					t.Fatalf("取家目录卡住时应返回 ErrFolderTimeout，实际 %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("取家目录卡住时，请求仍应在超时后返回")
			}
		})
	}
}
