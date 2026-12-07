# 手机新建任务时选 Mac 上的目录 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 手机「新建任务」页除了最近仓库，还能浏览这台 Mac 家目录下的文件夹，选一个作为新任务的目录。

**Architecture:** daemon 新增协议方法 `fs.list`（`remote/folders.go`：家目录内、不隐藏、解析符号链接后仍在家目录内，3 秒超时覆盖整次处理），`workspace.create` 新增 `dir`（与 `repo_id` 二选一，校验规则同 `fs.list`），握手 `features` 声明 `fs`。手机页面新增两个路由：`#/new/pick`（最近仓库 + 「浏览 Mac 上的文件夹…」）和 `#/new/browse`（面包屑 + 文件夹列表），新建任务页的表单内容存在 `state.newTask` 里，选完目录回来不丢。

**Tech Stack:** Go 1.27 标准库（`os`、`io/fs`、`path/filepath`、`syscall`），原生 JS（无构建），node 跑页面逻辑检查。

**Spec:** `docs/superpowers/specs/2026-12-05-phone-folder-picker-design.md`

## Global Constraints

- 不加新的 Go 依赖。
- `engine`、`engine/pty`、`server`、`remote`、`client` 包里每一个带汉字的字符串字面量（注释、`_test.go` 除外）都要在 `daemontext/english.go` 有英文，键保留格式动词（如 `"%w: 只能选家目录下的文件夹"`）；改完运行 `go generate ./daemontext`（重新生成 `remote/web/daemon_texts.js`）。`go test ./daemontext` 会指出缺的。
- 页面文字一律写成 `t('…')`，英文加进 `remote/web/i18n.js` 的 `EN`；`app.js` 里不经过 `t()` 的汉字（`//` 注释除外）会让 `TestWebConsoleStringsAllHaveEnglish` 失败。不要用 `/* */` 写中文注释。`i18n.js` 里页面不再用的条目也会让它失败。
- 页面只用 `h()` 建节点，不用 `innerHTML` 一类的 API（`TestWebAppNeverInjectsHTML`）。
- 格式化用工具链自带的 gofmt：`"$(go env GOROOT)/bin/gofmt"`，不要用 PATH 上的 `gofmt`（版本不同，CI 会报格式错）。
- 不提交、不推送：用户说提交时才提交。当前在 `main`，执行前先建分支 `feat/phone-folders`。
- 不碰 `build/darwin-arm64`，不杀任何 daemon 或 cmux 进程，测试 daemon 用独立的 HOME 和端口。
- 可能让 Mac 弹出隐私授权询问的操作（Task 4 Step 2），先征得用户同意。

## File Structure

| 文件 | 职责 |
|---|---|
| `remote/folders.go`（新） | 家目录与路径校验、`listFolders`、`checkDir`、超时、错误哨兵、`FolderList` 类型 |
| `remote/folders_darwin.go`（新） | `isHidden`：读 `UF_HIDDEN` 标记 |
| `remote/folders_other.go`（新） | 非 darwin 的 `isHidden`（恒为 false） |
| `remote/folders_test.go`、`remote/folders_darwin_test.go`（新） | 上面两者的测试 |
| `remote/protocol.go`（改） | 错误码 `permission_denied`、`timeout` |
| `remote/handlers.go`（改） | `FeatureFolders`、`Backend.ListFolders`、`fs.list`、`CreateRequest.Dir`、错误映射 |
| `remote/engine_backend.go`（改） | `ListFolders`、`Create` 处理 `Dir` |
| `remote/fakebackend_test.go`、`handlers_test.go`、`images_test.go`、`engine_backend_test.go`（改） | 测试 |
| `daemontext/english.go`、`remote/web/daemon_texts.js`（改，后者生成） | 新 daemon 文字的英文 |
| `remote/web/folders.js`（新） | 面包屑拆分、上次位置的存储键 |
| `remote/testdata/folders_check.js`（新） | node 检查 `folders.js` |
| `remote/web/app.js`、`index.html`、`app.css`、`i18n.js`（改） | 选择器两个页面、新建任务页改动 |
| `remote/web_test.go`（改） | 资源清单与新页面检查 |
| `docs/superpowers/specs/2026-11-30-remote-console-design.md`、`README.md`、`CHANGELOG.md`（改） | 文档 |

---

### Task 0: 建分支

- [ ] **Step 1: 从 main 建分支**

```bash
cd /Users/bytedance/Documents/GitHub/hivetty
git status --short   # 应只有本计划和规格的改动（docs/superpowers/...）
git switch -c feat/phone-folders
```

---

### Task 1: daemon 列出家目录下的文件夹

**Files:**
- Create: `remote/folders.go`、`remote/folders_darwin.go`、`remote/folders_other.go`
- Test: `remote/folders_test.go`、`remote/folders_darwin_test.go`
- Modify: `daemontext/english.go`、`remote/web/daemon_texts.js`（生成）

**Interfaces:**
- Consumes: `ErrBadParams`（`remote/handlers.go`）。
- Produces（Task 2 用）：
  - `type FolderEntry struct { Name, Path string; Git bool }`、`type FolderList struct { Path, Display string; Parent *string; Git bool; Entries []FolderEntry; Truncated bool }`（JSON 名见下方代码）
  - `func listFolders(path string) (FolderList, error)`：`path` 为空表示家目录
  - `func checkDir(path string) (string, error)`：返回清理过的路径
  - 哨兵错误 `ErrFolderNotFound`、`ErrNoAccess`、`ErrFolderTimeout`；越界、隐藏时返回包了 `ErrBadParams` 的错误
  - 测试辅助（`folders_test.go`）：`withHome(t) string`、`mkdirs(t, paths...)`、`writeTestFile(t, path, content)`、`describe(FolderList) string`

- [ ] **Step 1: 写失败的测试**

`remote/folders_test.go`：

```go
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
```

`remote/folders_darwin_test.go`：

```go
//go:build darwin

package remote

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
)

func TestListFoldersSkipsMacHiddenFolders(t *testing.T) {
	home := withHome(t)
	lib := filepath.Join(home, "Library")
	mkdirs(t, filepath.Join(lib, "inner"), filepath.Join(home, "Projects"))
	if err := syscall.Chflags(lib, ufHidden); err != nil {
		t.Fatal(err)
	}
	got, err := listFolders("")
	if err != nil {
		t.Fatal(err)
	}
	if describe(got) != "Projects" {
		t.Fatalf("带隐藏标记的文件夹不应列出，实际 %q", describe(got))
	}
	for _, p := range []string{lib, filepath.Join(lib, "inner")} {
		if _, err := listFolders(p); !errors.Is(err, ErrBadParams) {
			t.Fatalf("%s 在隐藏文件夹里，应是参数错误，实际 %v", p, err)
		}
	}
}
```

- [ ] **Step 2: 运行，确认编译失败**

Run: `go test -count=1 -run 'TestListFolders' ./remote/`
Expected: FAIL，`undefined: userHomeDir`、`undefined: listFolders` 等。

- [ ] **Step 3: 实现**

`remote/folders.go`：

```go
package remote

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// 手机新建任务时浏览 Mac 上的文件夹（协议方法 fs.list，设计见
// docs/superpowers/specs/2026-12-05-phone-folder-picker-design.md）。
// 只能看家目录下、不隐藏的文件夹；workspace.create 的 dir 按同样的规则校验。

const maxFolderEntries = 500

// 测试里替换：家目录、读目录的函数、超时。
var (
	userHomeDir       = os.UserHomeDir
	readDir           = os.ReadDir
	folderListTimeout = 3 * time.Second
)

var (
	ErrFolderNotFound = errors.New("这个文件夹不存在了")
	ErrNoAccess       = errors.New("Mac 没允许 Hivetty 访问这个文件夹。到 Mac 的「系统设置 → 隐私与安全性 → 文件与文件夹」里打开 Hivetty 的权限。")
	ErrFolderTimeout  = errors.New("Mac 上读取这个文件夹太慢，稍后再试")
)

var errOutsideHome = fmt.Errorf("%w: 只能选家目录下的文件夹", ErrBadParams)

// tccFolders 是家目录下受 macOS 隐私权限保护的文件夹：不探测里面的 .git，
// 免得只是打开家目录就让 Mac 弹出授权询问。它们本身几乎不会是仓库。
var tccFolders = map[string]bool{"Desktop": true, "Documents": true, "Downloads": true}

// FolderEntry 是一个子文件夹。Git 表示它里面有 .git（目录，或 worktree 的 .git 文件）。
type FolderEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Git  bool   `json:"git"`
}

// FolderList 是 fs.list 的结果。Path 是清理过、没解析符号链接的路径；Display 把家目录写成 ~；
// Parent 在家目录本身时为 nil（JSON 里是 null）；Git 指当前这个文件夹。
type FolderList struct {
	Path      string        `json:"path"`
	Display   string        `json:"display"`
	Parent    *string       `json:"parent"`
	Git       bool          `json:"git"`
	Entries   []FolderEntry `json:"entries"`
	Truncated bool          `json:"truncated"`
}

// homeDirs 返回家目录（清理过）和它解析符号链接后的真实路径。
func homeDirs() (home, realHome string, err error) {
	home, err = userHomeDir()
	if err != nil {
		return "", "", err
	}
	home = filepath.Clean(home)
	realHome, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", "", err
	}
	return home, realHome, nil
}

// within 判断 p 是不是 root 本身或在 root 里面。两者都是清理过的绝对路径。
func within(root, p string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// visibleBelow 检查 p 在 root 之下的每一段：不能以 . 开头，也不能带 macOS 的隐藏标记。
func visibleBelow(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if rel == "." {
		return true
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if strings.HasPrefix(seg, ".") {
			return false
		}
		cur = filepath.Join(cur, seg)
		if isHidden(cur) {
			return false
		}
	}
	return true
}

// fsError 把读文件夹的错误换成协议层认得的哨兵错误。
func fsError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
		return ErrFolderNotFound
	case errors.Is(err, fs.ErrPermission):
		return ErrNoAccess
	}
	return err
}

// checkDirIn 校验手机传来的文件夹路径，返回清理过的路径。空路径表示家目录。
func checkDirIn(home, realHome, p string) (string, error) {
	if p == "" {
		p = home
	}
	if !filepath.IsAbs(p) {
		return "", errOutsideHome
	}
	clean := filepath.Clean(p)
	if !within(home, clean) || !visibleBelow(home, clean) {
		return "", errOutsideHome
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fsError(err)
	}
	if !within(realHome, resolved) || !visibleBelow(realHome, resolved) {
		return "", errOutsideHome
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return "", fsError(err)
	}
	if !fi.IsDir() {
		return "", ErrFolderNotFound
	}
	return clean, nil
}

// symlinkToVisibleDir：符号链接指向家目录内、不隐藏的文件夹。
func symlinkToVisibleDir(realHome, link string) bool {
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil || !within(realHome, resolved) || !visibleBelow(realHome, resolved) {
		return false
	}
	fi, err := os.Stat(resolved)
	return err == nil && fi.IsDir()
}

// probeGit：文件夹里有 .git。家目录下受隐私保护的几个文件夹不探测。
func probeGit(home, dir string) bool {
	if filepath.Dir(dir) == home && tccFolders[filepath.Base(dir)] {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func listFoldersIn(home, realHome string, read func(string) ([]os.DirEntry, error), p string) (FolderList, error) {
	clean, err := checkDirIn(home, realHome, p)
	if err != nil {
		return FolderList{}, err
	}
	ents, err := read(clean)
	if err != nil {
		return FolderList{}, fsError(err)
	}
	out := FolderList{Path: clean, Display: "~", Git: probeGit(home, clean), Entries: []FolderEntry{}}
	if clean != home {
		rel, _ := filepath.Rel(home, clean)
		out.Display = "~/" + filepath.ToSlash(rel)
		parent := filepath.Dir(clean)
		out.Parent = &parent
	}
	for _, e := range ents {
		name := e.Name()
		full := filepath.Join(clean, name)
		if strings.HasPrefix(name, ".") || isHidden(full) {
			continue
		}
		if !e.IsDir() && (e.Type()&fs.ModeSymlink == 0 || !symlinkToVisibleDir(realHome, full)) {
			continue
		}
		out.Entries = append(out.Entries, FolderEntry{Name: name, Path: full})
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := strings.ToLower(out.Entries[i].Name), strings.ToLower(out.Entries[j].Name)
		if a != b {
			return a < b
		}
		return out.Entries[i].Name < out.Entries[j].Name
	})
	if len(out.Entries) > maxFolderEntries {
		out.Entries = out.Entries[:maxFolderEntries]
		out.Truncated = true
	}
	for i := range out.Entries {
		out.Entries[i].Git = probeGit(home, out.Entries[i].Path)
	}
	return out, nil
}

// withFolderTimeout 在单独的 goroutine 里做 f，最多等 folderListTimeout：Mac 弹出隐私授权询问时，
// 读取会一直挂着，手机不能跟着无限等。超时后那个 goroutine 留着自己结束，f 不能碰包级变量。
func withFolderTimeout[T any](f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f()
		ch <- result{v, err}
	}()
	timer := time.NewTimer(folderListTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-timer.C:
		var zero T
		return zero, ErrFolderTimeout
	}
}

// listFolders 列出家目录下一个文件夹里的子文件夹（fs.list）。path 为空表示家目录。
func listFolders(path string) (FolderList, error) {
	home, realHome, err := homeDirs()
	if err != nil {
		return FolderList{}, err
	}
	read := readDir // 先取出来，理由见 withFolderTimeout。
	return withFolderTimeout(func() (FolderList, error) { return listFoldersIn(home, realHome, read, path) })
}

// checkDir 校验 workspace.create 的 dir，规则与 fs.list 相同，返回清理过的路径。
func checkDir(path string) (string, error) {
	home, realHome, err := homeDirs()
	if err != nil {
		return "", err
	}
	return withFolderTimeout(func() (string, error) { return checkDirIn(home, realHome, path) })
}
```

`remote/folders_darwin.go`：

```go
//go:build darwin

package remote

import (
	"os"
	"syscall"
)

// ufHidden 是 macOS 的 UF_HIDDEN 标记：Finder 不显示，比如 ~/Library。
const ufHidden = 0x8000

func isHidden(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Flags&ufHidden != 0
}
```

`remote/folders_other.go`：

```go
//go:build !darwin

package remote

func isHidden(string) bool { return false }
```

- [ ] **Step 4: 运行，确认通过**

Run: `go test -count=1 -run 'TestListFolders' ./remote/ && go test -race -count=1 -run 'TestListFoldersGivesUpAfterTimeout' ./remote/`
Expected: PASS（`-race` 无报告）。

- [ ] **Step 5: daemon 文字的英文**

在 `daemontext/english.go` 里 `"%w: 未知仓库": …` 那一行后面加：

```go
	"%w: 只能选家目录下的文件夹": "%w: you can only choose folders in your home folder",
	"这个文件夹不存在了":       "This folder no longer exists",
	"Mac 没允许 Hivetty 访问这个文件夹。到 Mac 的「系统设置 → 隐私与安全性 → 文件与文件夹」里打开 Hivetty 的权限。": "The Mac hasn't allowed Hivetty to access this folder. On the Mac, turn on Hivetty in System Settings → Privacy & Security → Files and Folders.",
	"Mac 上读取这个文件夹太慢，稍后再试": "Reading this folder on the Mac is taking too long. Try again later",
```

然后：

```bash
"$(go env GOROOT)/bin/gofmt" -w daemontext/english.go remote/folders.go remote/folders_darwin.go remote/folders_other.go remote/folders_test.go remote/folders_darwin_test.go
go generate ./daemontext
go test -count=1 ./daemontext ./remote/
```

Expected: PASS（`TestEveryDaemonTextHasEnglish`、`TestPhoneScriptIsUpToDate` 都过）。

- [ ] **Step 6: 不提交**（Global Constraints：用户说提交时才提交）。

---

### Task 2: 协议：`fs.list`、`workspace.create` 的 `dir`、`fs` 能力

**Files:**
- Modify: `remote/protocol.go`（错误码）、`remote/handlers.go`、`remote/engine_backend.go`
- Test: `remote/fakebackend_test.go`、`remote/handlers_test.go`、`remote/images_test.go:281-288`、`remote/engine_backend_test.go`
- Modify: `daemontext/english.go`、`remote/web/daemon_texts.js`（生成）

**Interfaces:**
- Consumes（Task 1）：`listFolders`、`checkDir`、`FolderList`、`FolderEntry`、`ErrFolderNotFound`、`ErrNoAccess`、`ErrFolderTimeout`；测试辅助 `withHome`、`mkdirs`。
- Produces（Task 3 用）：
  - 方法 `fs.list`，参数 `{"path": "..."}`（可省略），结果是 `FolderList` 的 JSON。
  - `workspace.create` 参数新增 `dir`，与 `repo_id` 恰好给一个。
  - 握手 `features` 总含 `"fs"`（常量 `FeatureFolders`）。
  - 错误码 `CodePermissionDenied = "permission_denied"`、`CodeTimeout = "timeout"`；`ErrFolderNotFound` 映射为 `not_found`，消息是「这个文件夹不存在了」。

- [ ] **Step 1: 写失败的测试**

`remote/fakebackend_test.go`：把 `Create` 换成下面这样，并加 `ListFolders`：

```go
func (f *fakeBackend) Create(req CreateRequest, images []string) (WorkspaceSummary, error) {
	call := fmt.Sprintf("Create %s %s %v %s", req.RepoID, req.Agent, req.Worktree, req.Prompt)
	if req.Dir != "" {
		call += " dir=" + req.Dir
	}
	err := f.record("%s", withImages(call, images))
	return WorkspaceSummary{WID: "ws-new", Name: req.Prompt}, err
}

func (f *fakeBackend) ListFolders(path string) (FolderList, error) {
	err := f.record("ListFolders %s", path)
	return FolderList{Path: path, Display: "~", Entries: []FolderEntry{}}, err
}
```

`remote/handlers_test.go`：

在 `TestHandlersRouteToBackend` 的 `cases` 里加：

```go
		{"workspace.create", `{"dir":"/Users/me/notes","agent":"claude","prompt":"整理笔记"}`, "Create  claude false 整理笔记 dir=/Users/me/notes"},
		{"fs.list", ``, "ListFolders "},
		{"fs.list", `{"path":"/Users/me/Documents"}`, "ListFolders /Users/me/Documents"},
```

在 `TestHandlersRejectBadInputWithoutCallingBackend` 的 `cases` 里加：

```go
		{"workspace.create", `{"agent":"claude","prompt":"x"}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","dir":"/Users/me/notes","agent":"claude","prompt":"x"}`, CodeBadParams},
		{"fs.list", `not json`, CodeBadParams},
```

在 `TestHandlersMapBackendErrors` 的 `cases` 里加：

```go
		{ErrFolderNotFound, CodeNotFound},
		{ErrNoAccess, CodePermissionDenied},
		{ErrFolderTimeout, CodeTimeout},
```

文件末尾加：

```go
// 文件夹的错误原样带上自己的说明，不能被换成「工作区不存在」。
func TestHandlersFolderErrorsKeepTheirMessage(t *testing.T) {
	for _, err := range []error{ErrFolderNotFound, ErrNoAccess, ErrFolderTimeout, errOutsideHome} {
		fb := newFakeBackend()
		fb.err = err
		_, perr := call(t, &Handlers{Backend: fb}, "fs.list", `{"path":"/x"}`)
		if perr == nil || perr.Message != err.Error() {
			t.Fatalf("%v 的消息应原样返回，实际 %v", err, perr)
		}
	}
}

func TestHandlersAlwaysAdvertiseFolders(t *testing.T) {
	for _, h := range []*Handlers{{Backend: newFakeBackend()}, {Backend: newFakeBackend(), Images: NewImageStore(t.TempDir())}} {
		if !slices.Contains(h.Features(), FeatureFolders) {
			t.Fatalf("握手应声明 %q: %v", FeatureFolders, h.Features())
		}
	}
}
```

（`handlers_test.go` 的 import 加 `"slices"`。）

`remote/images_test.go` 的 `TestHandlersAdvertiseImagesOnlyWhenEnabled` 第二个断言换成：

```go
	if got := (&Handlers{Backend: newFakeBackend()}).Features(); slices.Contains(got, FeatureImages) {
		t.Fatalf("没开图片功能时不应声明 %q: %v", FeatureImages, got)
	}
```

`remote/engine_backend_test.go` 末尾加（import 加 `"os/exec"`；`errors`、`path/filepath` 已经有了）：

```go
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func TestEngineBackendCreatesInAChosenFolder(t *testing.T) {
	b, wm, _ := newEngineBackendForTest(t)
	home := withHome(t)
	plain := filepath.Join(home, "notes")
	repo := filepath.Join(home, "code", "app")
	mkdirs(t, plain, repo, filepath.Join(home, ".secret"))
	gitRun(t, repo, "init", "-b", "main")
	gitRun(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "--allow-empty", "-m", "init")

	sum, err := b.Create(CreateRequest{Dir: plain, Agent: "readycat", Worktree: true, Prompt: "in-plain"}, nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if ws, err := wm.Get(sum.WID); err != nil || ws.Kind != engine.WorkspaceKindLocal || !sameDir(ws.Dir, plain) {
		t.Fatalf("普通文件夹应建成本地工作区（忽略 worktree）: %+v %v", ws, err)
	}
	sum, err = b.Create(CreateRequest{Dir: repo, Agent: "readycat", Worktree: true, Prompt: "in-repo"}, nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if ws, err := wm.Get(sum.WID); err != nil || ws.Kind != engine.WorkspaceKindWorktree || !sameDir(ws.RepoRoot, repo) {
		t.Fatalf("git 仓库可以开 worktree: %+v %v", ws, err)
	}

	for _, dir := range []string{t.TempDir(), filepath.Join(home, ".secret"), "notes"} {
		if _, err := b.Create(CreateRequest{Dir: dir, Agent: "readycat", Prompt: "x"}, nil); !errors.Is(err, ErrBadParams) {
			t.Fatalf("%s 应被拒绝，实际 %v", dir, err)
		}
	}
	if _, err := b.Create(CreateRequest{Dir: filepath.Join(home, "gone"), Agent: "readycat", Prompt: "x"}, nil); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("不存在的文件夹应返回 ErrFolderNotFound，实际 %v", err)
	}
	if _, err := b.Create(CreateRequest{Dir: plain, Agent: "rm", Prompt: "x"}, nil); !errors.Is(err, ErrBadParams) {
		t.Fatalf("未知 agent 应被拒绝，实际 %v", err)
	}

	names := map[string]bool{}
	for _, r := range b.Options().Repos {
		names[r.Name] = true
	}
	if !names["notes"] || !names["app"] {
		t.Fatalf("用过的文件夹下次应出现在最近仓库里: %+v", b.Options().Repos)
	}
}

func TestEngineBackendListsFolders(t *testing.T) {
	b, _, _ := newEngineBackendForTest(t)
	home := withHome(t)
	mkdirs(t, filepath.Join(home, "work"))
	got, err := b.ListFolders("")
	if err != nil || got.Path != home || len(got.Entries) != 1 || got.Entries[0].Name != "work" {
		t.Fatalf("ListFolders: %+v %v", got, err)
	}
}
```

- [ ] **Step 2: 运行，确认编译失败**

Run: `go test -count=1 -run 'TestHandlers|TestEngineBackendCreatesInAChosenFolder|TestEngineBackendListsFolders' ./remote/`
Expected: FAIL，`req.Dir undefined`、`undefined: FeatureFolders`、`undefined: CodePermissionDenied` 等。

- [ ] **Step 3: 实现**

`remote/protocol.go` 的错误码常量里，`CodeTooLarge` 之后加：

```go
	CodePermissionDenied   = "permission_denied"
	CodeTimeout            = "timeout"
```

`remote/handlers.go`：

1. `CreateRequest` 的注释和字段：

```go
// CreateRequest 是新建任务的参数。目录二选一：RepoID 是 Options 返回的仓库条目标识，路径由后端解析；
// Dir 是 fs.list 返回的文件夹路径，后端按 fs.list 的规则重新校验。
// Images 是 image.upload 返回的图片 id，由 Handlers 换成文件路径后单独传给 Backend.Create。
type CreateRequest struct {
	RepoID   string   `json:"repo_id"`
	Dir      string   `json:"dir,omitempty"`
	Agent    string   `json:"agent"`
	Worktree bool     `json:"worktree"`
	Prompt   string   `json:"prompt"`
	Images   []string `json:"images,omitempty"`
}
```

2. `FeatureImages` 下面加：

```go
// FeatureFolders 在握手时告诉手机：新建任务时可以浏览这台 Mac 家目录下的文件夹（fs.list）。
const FeatureFolders = "fs"
```

3. `Backend` 接口里 `Options() Options` 之后加一行：

```go
	ListFolders(path string) (FolderList, error)
```

4. `Features` 换成：

```go
// Features 是握手时告诉手机的功能列表。
func (h *Handlers) Features() []string {
	features := []string{FeatureFolders}
	if h.Images != nil {
		features = append(features, FeatureImages)
	}
	return features
}
```

5. `mapBackendError` 的 `switch` 里，`case errors.Is(err, ErrTooLarge):` 之前加：

```go
	case errors.Is(err, ErrFolderNotFound):
		return &Error{Code: CodeNotFound, Message: err.Error()}
	case errors.Is(err, ErrNoAccess):
		return &Error{Code: CodePermissionDenied, Message: err.Error()}
	case errors.Is(err, ErrFolderTimeout):
		return &Error{Code: CodeTimeout, Message: err.Error()}
```

6. `Dispatch` 的 `workspace.create` 校验 `switch` 的第一个 `case` 换成两个：

```go
		case p.RepoID == "" && p.Dir == "":
			return nil, bad("请选择仓库")
		case p.RepoID != "" && p.Dir != "":
			return nil, bad("仓库和目录只能选一个")
```

7. `Dispatch` 里 `case "options.get":` 之后加：

```go
	case "fs.list":
		var p struct {
			Path string `json:"path"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		res, err := h.Backend.ListFolders(p.Path)
		return res, mapBackendError(err)
```

`remote/engine_backend.go`：

1. `Create` 开头查仓库的那一段（从 `var repo *repoEntry` 到 `if repo == nil {…}`）换成：

```go
	var dir string
	var isGit bool
	if req.Dir != "" {
		clean, err := checkDir(req.Dir)
		if err != nil {
			return WorkspaceSummary{}, err
		}
		dir = clean
		_, isGit = engine.DetectMainGitRoot(clean)
	} else {
		var repo *repoEntry
		for _, r := range b.repoEntries() {
			if r.ID == req.RepoID {
				r := r
				repo = &r
				break
			}
		}
		if repo == nil {
			return WorkspaceSummary{}, fmt.Errorf("%w: 未知仓库", ErrBadParams)
		}
		dir, isGit = repo.path, repo.Git
	}
```

2. 同一函数后面：`if req.Worktree && repo.Git {` 改成 `if req.Worktree && isGit {`；`wm.Create` 参数里的 `Dir: repo.path` 改成 `Dir: dir`。

3. `Options` 方法后面加：

```go
// ListFolders 列出家目录下的一个文件夹（fs.list）。
func (b *EngineBackend) ListFolders(path string) (FolderList, error) {
	return listFolders(path)
}
```

`daemontext/english.go`：在 `"请选择仓库": …` 那一行后面加：

```go
	"仓库和目录只能选一个": "Choose either a repository or a folder, not both",
```

- [ ] **Step 4: 生成、格式化、运行**

```bash
"$(go env GOROOT)/bin/gofmt" -w remote/ daemontext/english.go
go generate ./daemontext
go test -count=1 ./daemontext ./remote/
go test -race -count=1 ./remote/
```

Expected: 全部 PASS。

- [ ] **Step 5: 不提交。**

---

### Task 3: 手机页面：选目录

**Files:**
- Create: `remote/web/folders.js`、`remote/testdata/folders_check.js`
- Modify: `remote/web/index.html`、`remote/web/app.js`、`remote/web/app.css`、`remote/web/i18n.js`
- Test: `remote/web_test.go`

**Interfaces:**
- Consumes（Task 2）：`fs.list` 结果 `{path, display, parent, git, entries:[{name, path, git}], truncated}`；`workspace.create` 的 `dir`；`features` 里的 `fs`；错误 `{code, message}`，`message` 是 daemon 的中文，显示前过 `td()`。
- Produces：`window.HVFolders = { crumbs(list) → [{label, path}], lastKey(macId) → string }`；路由 `#/new/pick`、`#/new/browse`。

- [ ] **Step 1: 写失败的测试**

`remote/testdata/folders_check.js`：

```js
'use strict';
// 由 TestWebAppBrowsesMacFolders 启动：检查网页端拆面包屑的逻辑（remote/web/folders.js）。
// 用法：node folders_check.js <folders.js 的路径>；全部通过时输出一行 OK。
const assert = require('assert');
require(process.argv[2]);

// 家目录本身只有一段「~」，path 是家目录的真实写法。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me', display: '~' }), [{ label: '~', path: '/Users/me' }]);

// 每一段都能点回去。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me/Documents/GitHub', display: '~/Documents/GitHub' }), [
  { label: '~', path: '/Users/me' },
  { label: 'Documents', path: '/Users/me/Documents' },
  { label: 'GitHub', path: '/Users/me/Documents/GitHub' },
]);

// 名字里有空格、中文和 ~ 也照样拆。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me/My Projects/新 ~x', display: '~/My Projects/新 ~x' }).map((c) => c.label),
  ['~', 'My Projects', '新 ~x']);

// 还没读到任何文件夹（第一次就失败），或者两种写法对不上：只有「~」，path 为空表示家目录。
assert.deepStrictEqual(HVFolders.crumbs(null), [{ label: '~', path: '' }]);
assert.deepStrictEqual(HVFolders.crumbs({ path: '/x/y', display: '~/z' }), [{ label: '~', path: '' }]);

// 上次浏览的位置按 Mac 分开存。
assert.strictEqual(HVFolders.lastKey('room-abc'), 'hv.folder.room-abc');
assert.strictEqual(HVFolders.lastKey(''), 'hv.folder.direct');

console.log('OK');
```

`remote/web_test.go`：

1. `TestWebAssetsAreServedWithCorrectTypes` 的表里加 `"/folders.js": "javascript",`。
2. `TestWebAppNeverInjectsHTML` 的文件列表加 `"folders.js"`。
3. 文件末尾加：

```go
// 选目录：Mac 声明 fs 时，新建任务页可以浏览 Mac 上的文件夹；面包屑的拆法用 node 跑 testdata/folders_check.js 检查。
func TestWebAppBrowsesMacFolders(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"'fs.list'", "indexOf('" + FeatureFolders + "')", "HVFolders.crumbs(", "HVFolders.lastKey(",
		"req.dir = ", "req.repo_id = ", "'#/new/pick'", "'#/new/browse'", "newTask: newDraft()"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 应包含 %s", want)
		}
	}
	html := readAsset(t, "index.html")
	if i := strings.Index(html, `src="folders.js"`); i < 0 || i > strings.Index(html, `src="app.js"`) {
		t.Fatal("index.html 应在 app.js 之前加载 folders.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过网页端逻辑检查")
	}
	abs, err := filepath.Abs(filepath.Join("web", "folders.js"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, filepath.Join("testdata", "folders_check.js"), abs).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("folders.js 检查没通过: %v\n%s", err, out)
	}
}
```

- [ ] **Step 2: 运行，确认失败**

Run: `go test -count=1 -run 'TestWeb' ./remote/`
Expected: FAIL（`/folders.js 应可访问`、`app.js 应包含 'fs.list'` 等）。

- [ ] **Step 3: `folders.js` 与 `index.html`**

`remote/web/folders.js`：

```js
'use strict';
// 新建任务时浏览 Mac 上的文件夹（协议方法 fs.list）：拆面包屑，以及「上次浏览到的位置」存在哪个键下。
(function (root) {
  // crumbs 把 fs.list 的结果拆成面包屑：第一段是家目录「~」，之后每个文件夹一段，path 是点它时要读的路径。
  // 还没有结果（第一次读取就失败）时只有「~」，path 为空表示家目录。
  function crumbs(list) {
    const home = [{ label: '~', path: '' }];
    if (!list || !list.path || !list.display) return home;
    if (list.display === '~') return [{ label: '~', path: list.path }];
    const tail = list.display.slice(1);
    if (list.display.slice(0, 2) !== '~/' || !list.path.endsWith(tail)) return home;
    let p = list.path.slice(0, list.path.length - tail.length);
    const out = [{ label: '~', path: p }];
    for (const seg of tail.slice(1).split('/')) {
      p += '/' + seg;
      out.push({ label: seg, path: p });
    }
    return out;
  }

  // lastKey 是保存某台 Mac 上次浏览位置的 localStorage 键。
  function lastKey(macId) {
    return 'hv.folder.' + (macId || 'direct');
  }

  root.HVFolders = { crumbs: crumbs, lastKey: lastKey };
})(typeof globalThis !== 'undefined' ? globalThis : this);
```

`remote/web/index.html`：在 `<script src="images.js"></script>` 之后加一行：

```html
<script src="folders.js"></script>
```

Run: `go test -count=1 -run 'TestWebAppBrowsesMacFolders|TestWebAssets|TestWebAppNeverInjectsHTML' ./remote/`
Expected: 资源和注入两个测试 PASS；`TestWebAppBrowsesMacFolders` 仍因 `app.js 应包含 'fs.list'` 失败。

- [ ] **Step 4: `app.js`**

1. `state` 那一行末尾的 `attach: {} };` 改成：

```js
attach: {}, newTask: newDraft(), picker: newPicker() };
```

并把上面一行注释补一句（放在 `// attach 是…` 之后）：

```js
  // newTask 是新建任务页的草稿（去选目录再回来时还在），picker 是浏览 Mac 上文件夹的状态。
```

2. `reconnectFresh` 里的 `Object.assign(state, { … attach: {} });` 改成：

```js
    Object.assign(state, { notice: '', list: [], detail: null, diff: null, options: null, drafts: {}, screenOpen: {}, features: [], attach: {}, newTask: newDraft(), picker: newPicker() });
```

3. 在 `// ---------- 附图 ----------` 那一节之前加一节：

```js
  // ---------- 选目录 ----------

  // newDraft 是空的新建任务草稿。sel 是选中的目录：最近仓库是 { repo: id }，浏览选的是 { dir: 路径 }，
  // 都另带 name、display（~/… 的写法，最近仓库没有）和 git。worktree 为 null 时按目录是不是 git 仓库决定。
  function newDraft() { return { sel: null, agent: '', worktree: null, prompt: '' }; }
  function newPicker() { return { list: null, loading: false, error: '' }; }
  const repoSel = (r) => ({ repo: r.id, name: r.name, display: '', git: !!r.git });
  const dirSel = (path, name, display, git) => ({ dir: path, name: name, display: display, git: !!git });
  const canBrowse = () => state.features.indexOf('fs') >= 0;
  const folderKey = () => window.HVFolders.lastKey((macs.current() || {}).id);
  let folderSeq = 0;

  function lastFolder() {
    try { return window.localStorage.getItem(folderKey()) || ''; } catch (e) { return ''; }
  }

  // loadFolders 读 Mac 上的一个文件夹。first 为真时是刚打开浏览页：上次的位置读不到就从家目录开始。
  function loadFolders(path, first) {
    const seq = ++folderSeq;
    state.picker.loading = true;
    state.picker.error = '';
    render();
    rpc('fs.list', { path: path || '' }).then((list) => {
      if (seq !== folderSeq) return;
      state.picker = { list: list, loading: false, error: '' };
      try { window.localStorage.setItem(folderKey(), list.path); } catch (e) { /* ignore */ }
      render();
      const main = $app.querySelector('main');
      if (main) main.scrollTop = 0;
    }).catch((e) => {
      if (seq !== folderSeq) return;
      if (first && path) {
        try { window.localStorage.removeItem(folderKey()); } catch (_) { /* ignore */ }
        loadFolders('', false);
        return;
      }
      state.picker.loading = false;
      state.picker.error = (e && e.message) || t('加载失败');
      render();
    });
  }

  // choose 选定新任务的目录，回到新建任务页。换了目录，worktree 开关回到默认。
  function choose(sel) {
    state.newTask.sel = sel;
    state.newTask.worktree = null;
    location.hash = '#/new';
  }
```

4. `loadRoute` 里 `else if (r.name === 'new') …` 那一行换成：

```js
    else if (r.name === 'new' || r.name === 'pick') rpc('options.get').then((o) => { state.options = o; render(); }).catch((e) => toast(e.message || t('加载失败')));
    else if (r.name === 'browse') loadFolders(lastFolder(), true);
```

5. `parseRoute` 里 `if (hash === '#/new') return { name: 'new' };` 之后加：

```js
    if (hash === '#/new/pick') return { name: 'pick' };
    if (hash === '#/new/browse') return { name: 'browse' };
```

6. 整个 `function viewNew() {…}` 换成下面三个函数：

```js
  function viewNew() {
    const o = state.options, d = state.newTask;
    if (!o) return page(t('新建任务'), '#/', h('main', null, h('p', { class: 'empty' }, t('加载中…'))));
    if (!o.agents.length || (!o.repos.length && !canBrowse())) {
      return page(t('新建任务'), '#/', h('main', null, h('p', { class: 'empty' }, t('没有可用的仓库或 agent，请先在 Mac 上创建一个工作区。'))));
    }
    // 没选过，或者选的这台 Mac 用不了（切换了 Mac、旧版本不能浏览、仓库不在列表里了）：默认第一个最近仓库。
    const usable = d.sel && (d.sel.dir ? canBrowse() : o.repos.some((r) => r.id === d.sel.repo));
    if (!usable) d.sel = o.repos.length ? repoSel(o.repos[0]) : null;
    const worktree = h('input', { type: 'checkbox', id: 'f-wt', name: 'worktree', onchange: () => { d.worktree = worktree.checked; } });
    const syncWorktree = () => {
      const git = !!(d.sel && d.sel.git);
      worktree.disabled = !git;
      worktree.checked = git && d.worktree !== false;
    };
    let where;
    if (canBrowse()) {
      // 「目录」一栏点开是选择器：最近仓库，或者浏览 Mac 上的文件夹。
      where = h('a', { id: 'f-dir', class: 'field', href: '#/new/pick' }, d.sel
        ? [h('strong', null, d.sel.name), d.sel.git ? h('span', { class: 'tag' }, 'git') : null, d.sel.display ? h('span', { class: 'meta' }, d.sel.display) : null]
        : h('span', { class: 'meta' }, t('请选择目录')));
    } else {
      // 旧版本的 Mac 不能浏览文件夹：只有最近仓库的下拉框。
      where = h('select', { id: 'f-dir', name: 'repo', onchange: () => {
        d.sel = repoSel(o.repos.find((r) => r.id === where.value));
        d.worktree = null;
        syncWorktree();
      } }, o.repos.map((r) => h('option', { value: r.id, selected: !!(d.sel && d.sel.repo === r.id) }, r.name + (r.git ? '' : t('（非 git 目录）')))));
    }
    syncWorktree();
    const agent = h('select', { id: 'f-agent', name: 'agent', onchange: () => { d.agent = agent.value; } }, o.agents.map((a) => h('option', { value: a.name }, a.label)));
    if (o.agents.some((a) => a.name === d.agent)) agent.value = d.agent;
    const prompt = h('textarea', { id: 'f-prompt', name: 'prompt', rows: '6', placeholder: t('描述要做的事…'), oninput: () => { d.prompt = prompt.value; } });
    prompt.value = d.prompt;
    const att = canAttach() ? attachControls(NEW_TASK, t('添加图片')) : null;
    const submit = h('button', { class: 'primary wide', onclick: () => {
      const text = prompt.value.trim();
      if (!d.sel) { toast(t('请选择目录')); return; }
      if (!text) { toast(t('请填写任务描述')); return; }
      submit.disabled = true;
      // 建 worktree 可能要几秒到几十秒，超时放宽到 60 秒。
      imagesReady(NEW_TASK).then((ids) => {
        const req = { agent: agent.value, worktree: worktree.checked, prompt: text };
        if (d.sel.dir) req.dir = d.sel.dir; else req.repo_id = d.sel.repo;
        if (ids.length) req.images = ids;
        return rpc('workspace.create', req, 60000);
      })
        .then((w) => { state.attach[NEW_TASK] = []; state.newTask = newDraft(); toast(t('已创建')); location.hash = widHash(w.wid); })
        .catch((e) => { submit.disabled = false; toast(e.message || t('创建失败')); });
    } }, t('开始'));
    return page(t('新建任务'), '#/', h('main', null,
      h('label', { for: 'f-dir' }, canBrowse() ? t('目录') : t('仓库')), where,
      h('label', { for: 'f-agent' }, 'Agent'), agent,
      h('div', { class: 'check' }, worktree, h('label', { for: 'f-wt' }, t('在独立的 worktree 分支里做（推荐）'))),
      h('label', { for: 'f-prompt' }, t('任务描述')), prompt,
      att ? [att.strip, att.input, h('p', null, att.button)] : null,
      h('p', null, submit)));
  }

  // viewPick 是选目录的第一页：最近仓库，和进入浏览的入口。
  function viewPick() {
    const o = state.options, body = [];
    if (!o) body.push(h('p', { class: 'empty' }, t('加载中…')));
    else if (o.repos.length) {
      body.push(h('h2', { class: 'group' }, t('最近')));
      for (const r of o.repos) {
        body.push(h('button', { class: 'card row', onclick: () => choose(repoSel(r)) },
          h('strong', { class: 'name' }, r.name), r.git ? h('span', { class: 'tag' }, 'git') : null));
      }
    }
    if (canBrowse()) {
      body.push(h('a', { class: 'card row', href: '#/new/browse' }, h('strong', { class: 'name' }, t('浏览 Mac 上的文件夹…')), '›'));
    }
    return page(t('选择目录'), '#/new', h('main', null, body));
  }

  // viewBrowse 浏览 Mac 家目录下的文件夹：点一行进入，git 仓库可以直接「选择」，底部按钮选当前所在的文件夹。
  function viewBrowse() {
    const p = state.picker, list = p.list;
    const crumbs = window.HVFolders.crumbs(list);
    const body = [h('nav', { class: 'crumbs' }, crumbs.map((c, i) => [
      i ? h('span', { class: 'sep' }, '/') : null,
      h('button', { class: 'crumb', onclick: () => loadFolders(c.path) }, c.label)]))];
    if (p.error) body.push(h('p', { class: 'warn' }, td(p.error)));
    else if (!list) body.push(h('p', { class: 'empty' }, t('加载中…')));
    else {
      if (!list.entries.length) body.push(h('p', { class: 'empty' }, t('这里没有文件夹')));
      for (const e of list.entries) {
        const display = list.display + '/' + e.name;
        body.push(h('div', { class: 'card row folder', role: 'button', tabindex: '0', onclick: () => loadFolders(e.path) },
          h('span', { class: 'name' }, e.name),
          e.git ? h('span', { class: 'tag' }, 'git') : null,
          e.git ? h('button', { onclick: (ev) => { ev.stopPropagation(); choose(dirSel(e.path, e.name, display, true)); } }, t('选择')) : null));
      }
      if (list.truncated) body.push(h('p', { class: 'meta' }, t('只显示了前 500 个文件夹')));
    }
    const here = crumbs[crumbs.length - 1].label;
    const footer = list && !p.error
      ? h('footer', { class: 'composer' }, h('button', { class: 'primary wide', disabled: p.loading,
        onclick: () => choose(dirSel(list.path, here, list.display, list.git)) }, t('选择「{name}」').replace('{name}', here)))
      : null;
    return page(t('Mac 上的文件夹'), '#/new/pick', h('main', { class: p.loading ? 'loading' : '' }, body), footer);
  }
```

7. `render` 里 `else if (state.route.name === 'new') view = viewNew();` 之后加：

```js
    else if (state.route.name === 'pick') view = viewPick();
    else if (state.route.name === 'browse') view = viewBrowse();
```

- [ ] **Step 5: 样式与英文**

`remote/web/app.css` 末尾（`[hidden]` 那一行之前）加：

```css
/* 新建任务：选目录 */
.field { display: flex; flex-wrap: wrap; align-items: baseline; gap: 2px 8px; padding: 9px 10px; border-radius: 8px; border: 1px solid var(--border); background: var(--bg); color: var(--text); text-decoration: none; }
.field .meta { flex-basis: 100%; overflow-wrap: anywhere; }
.tag { flex: none; padding: 0 6px; border-radius: 4px; font-size: 11px; font-weight: 600; color: var(--ok); border: 1px solid var(--ok); }
button.card { width: 100%; text-align: left; font: inherit; color: inherit; }
.folder { cursor: pointer; }
.folder button { flex: none; padding: 5px 10px; font-size: 13px; }
.crumbs { display: flex; flex-wrap: wrap; align-items: center; gap: 2px; margin-bottom: 10px; }
.crumb { padding: 4px 6px; border: 0; background: none; color: var(--accent); }
.crumbs .sep { color: var(--muted); }
main.loading { opacity: .5; pointer-events: none; }
```

`remote/web/i18n.js` 的 `EN` 里，`"在独立的 worktree 分支里做（推荐）": …` 那一行之后加：

```js
    "目录": "Folder",
    "请选择目录": "Choose a folder",
    "选择目录": "Choose a folder",
    "最近": "Recent",
    "浏览 Mac 上的文件夹…": "Browse folders on the Mac…",
    "Mac 上的文件夹": "Folders on the Mac",
    "这里没有文件夹": "No folders here",
    "只显示了前 500 个文件夹": "Showing the first 500 folders",
    "选择": "Choose",
    "选择「{name}」": "Choose “{name}”",
```

- [ ] **Step 6: 运行**

```bash
node --check remote/web/app.js && node --check remote/web/folders.js
go test -count=1 ./remote/
```

Expected: PASS（含 `TestWebAppBrowsesMacFolders`、`TestWebConsoleStringsAllHaveEnglish`、`TestWebAppUsesProtocolNames`、`TestWebAppAttachesImages`）。

- [ ] **Step 7: 不提交。**

---

### Task 4: 实机走查、文档与整体验证

**Files:**
- Modify: `docs/superpowers/specs/2026-11-30-remote-console-design.md:200`、`README.md:29`、`CHANGELOG.md`

- [ ] **Step 1: 在浏览器里走一遍（测试 daemon，独立 HOME 和端口）**

由主会话做（要开 Chrome 页面）。测试 daemon 的 HOME 一定是临时目录：用真实 HOME 会改写正在运行的 Hivetty 共用的 hooks 目录。

```bash
mkdir -p /tmp/hv-folders
go build -o /tmp/hv-folders/hivettyd ./cmd/hivettyd
HV_HOME=$(mktemp -d /tmp/hv-folders-home.XXXX); echo "$HV_HOME" > /tmp/hv-folders/home
mkdir -p "$HV_HOME/Projects/app" "$HV_HOME/Projects/notes" "$HV_HOME/.ssh"
git -C "$HV_HOME/Projects/app" init -b main
git -C "$HV_HOME/Projects/app" -c user.email=t@example.com -c user.name=t commit --allow-empty -m init
env -i HOME="$HV_HOME" USER="$USER" PATH="$PATH" /tmp/hv-folders/hivettyd -port 18281 -repo "$HV_HOME/Projects/app" -no-restore > /tmp/hv-folders/daemon.log 2>&1 &
echo $! > /tmp/hv-folders/pid
sleep 2
curl -s -X PUT 127.0.0.1:18281/api/v1/remote -d '{"enabled":true,"bind_addr":"127.0.0.1","port":18291}'
curl -s -X POST 127.0.0.1:18281/api/v1/remote/pairing
```

用 chrome-devtools 在后台新开页面（`background: true`）打开最后一条命令返回的 `url`，视口模拟 390×844。逐项确认，不符就修到符合为止：

1. 新建任务页「目录」一栏默认是 `app`（git 标签），worktree 开关可用；点开 → 「最近」里有 `app`，下面是「浏览 Mac 上的文件夹…」。
2. 先在任务描述里写几个字，再进入浏览：从 `~` 开始，列表里有 `Projects`，没有 `.ssh`、`Library`；进入 `Projects`，`app` 带 git 标签和「选择」按钮，`notes` 没有；面包屑 `~ / Projects` 点 `~` 能回去。
3. 点 `app` 的「选择」→ 回到新建任务页，显示 `app` 和 `~/Projects/app`，worktree 开关打开，刚才写的任务描述还在。
4. 再进浏览页：直接从 `~/Projects` 开始（上次的位置）。进入 `notes`，点底部「选择「notes」」→ 回到新建任务页，worktree 开关关闭且禁用。agent 随便选一个，提交 → 跳到新工作区详情页；`curl -s 127.0.0.1:18281/api/v1/workspaces` 里这个工作区的目录是 `$HV_HOME/Projects/notes`。
5. 浏览器控制台没有报错（尤其是 CSP）。
6. 系统深色外观下，面包屑、git 标签、底部按钮清晰可读。

没有 `fs` 能力时的下拉框分支，只在「新页面 + 旧 daemon」经中继时出现，直连时页面和 daemon 总是同一版本，走查构造不出来：审查代码确认它和改动前的下拉框一致（选项、默认第一个、非 git 时禁用 worktree）。

收尾：确认 PID 的命令行是 `/tmp/hv-folders/hivettyd` 后再停，然后删掉临时 HOME：

```bash
ps -o command= -p "$(cat /tmp/hv-folders/pid)"    # 应是 /tmp/hv-folders/hivettyd -port 18281 …
kill "$(cat /tmp/hv-folders/pid)"
rm -rf "$(cat /tmp/hv-folders/home)" /tmp/hv-folders
```

- [ ] **Step 2: 确认受保护文件夹读不到时的错误（先征得用户同意）**

可能让 Mac 弹出「Hivetty 想访问桌面上的文件」，所以先问用户。同意后在 Hivetty 的终端里（这样负责的进程是 Hivetty）跑：

```bash
mkdir -p /tmp/tcc-probe && cat > /tmp/tcc-probe/main.go <<'EOF'
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func main() {
	home, _ := os.UserHomeDir()
	_, err := os.ReadDir(filepath.Join(home, "Desktop"))
	fmt.Printf("err=%v permission=%v\n", err, errors.Is(err, fs.ErrPermission))
}
EOF
cd /tmp/tcc-probe && go mod init tccprobe >/dev/null 2>&1; go run .
```

Expected：没授权时 `permission=true`（`EPERM`），即 `fsError` 会映射为 `ErrNoAccess`；已授权时 `err=<nil>`。把结果记进规格 §4.1 那一段（替换「预计 `readdir` 同样返回 `EPERM`……实测确认」）。

- [ ] **Step 3: 文档**

`docs/superpowers/specs/2026-11-30-remote-console-design.md` 第 200 行换成：

```markdown
- `workspace.create` → `WorkspaceManager.Create`。`repo_id` 是 `options.get` 返回的仓库条目标识，由 daemon 解析为路径。也可以改传 `dir`：家目录下、不隐藏的文件夹（来自 `fs.list`），规则见 [手机新建任务时选 Mac 上的目录](2026-12-05-phone-folder-picker-design.md)。
```

`README.md` 第 29 行「新建任务」改成「新建任务（可以浏览 Mac 家目录下的文件夹选目录）」。

`CHANGELOG.md` 在 `## [0.4.5] - 2026-12-04` 之前加：

```markdown
## [Unreleased]

### Added

- **手机新建任务时可以选 Mac 上的任意文件夹**：新建任务页的「目录」一栏点开，除了最近用过的仓库，还能浏览这台 Mac 家目录下的文件夹，git 仓库带标签、可以直接选，也可以进入任意文件夹后选当前这一层。只列文件夹，不显示文件；`.` 开头的和 macOS 标记为隐藏的（如「资源库」）不显示也不能选，指向家目录外的符号链接同样不行。下次打开从上次浏览到的位置开始。桌面、文稿、下载这几个文件夹受 macOS 隐私权限保护，Hivetty 没被允许访问时会提示去「系统设置 → 隐私与安全性 → 文件与文件夹」里打开。自己手动部署中继的需要重新部署一次，手机上的页面才会更新。

### Fixed

- **后台装好更新后会提示重启**：开了「自动下载并安装更新」时，此前新版本在后台装好后没有任何提示，要自己点「检查更新…」才看到「立即重新启动」。现在装好后会直接弹出这个窗口。
```

- [ ] **Step 4: 整体验证**

```bash
"$(go env GOROOT)/bin/gofmt" -l .        # 应无输出
go vet ./...
go tool mygo vet .
go test -count=1 ./...
go test -race -count=1 ./remote
git status --short                       # 只应有本计划列出的文件
```

Expected: 全部通过。失败时贴出关键输出，修好再跑。

- [ ] **Step 5: 不提交**，把改动清单和验证结果交给用户，由用户决定提交与合入。
