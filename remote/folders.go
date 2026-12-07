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
func homeDirs(getHome func() (string, error)) (home, realHome string, err error) {
	home, err = getHome()
	if err != nil {
		return "", "", fsError(err)
	}
	home = filepath.Clean(home)
	realHome, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", "", fsError(err)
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
func checkDirIn(home, realHome, p string) (clean, resolved string, err error) {
	if p == "" {
		p = home
	}
	if !filepath.IsAbs(p) {
		return "", "", errOutsideHome
	}
	clean = filepath.Clean(p)
	if !within(home, clean) || !visibleBelow(home, clean) {
		return "", "", errOutsideHome
	}
	resolved, err = filepath.EvalSymlinks(clean)
	if err != nil {
		return "", "", fsError(err)
	}
	if !within(realHome, resolved) || !visibleBelow(realHome, resolved) {
		return "", "", errOutsideHome
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return "", "", fsError(err)
	}
	if !fi.IsDir() {
		return "", "", ErrFolderNotFound
	}
	return clean, resolved, nil
}

// symlinkToVisibleDir：符号链接指向家目录内、不隐藏的文件夹。
func symlinkToVisibleDir(realHome, link string) string {
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil || !within(realHome, resolved) || !visibleBelow(realHome, resolved) {
		return ""
	}
	fi, err := os.Stat(resolved)
	if err != nil || !fi.IsDir() {
		return ""
	}
	return resolved
}

// probeGit：文件夹里有 .git。家目录下受隐私保护的几个文件夹不探测。
func probeGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

func protectedFolder(home, dir string) bool {
	return filepath.Dir(dir) == home && tccFolders[filepath.Base(dir)]
}

func listFoldersIn(home, realHome string, read func(string) ([]os.DirEntry, error), p string) (FolderList, error) {
	clean, resolved, err := checkDirIn(home, realHome, p)
	if err != nil {
		return FolderList{}, err
	}
	ents, err := read(clean)
	if err != nil {
		return FolderList{}, fsError(err)
	}
	out := FolderList{Path: clean, Display: "~", Entries: []FolderEntry{}}
	if !protectedFolder(home, clean) && !protectedFolder(realHome, resolved) {
		out.Git = probeGit(resolved)
	}
	if clean != home {
		rel, _ := filepath.Rel(home, clean)
		out.Display = "~/" + filepath.ToSlash(rel)
		parent := filepath.Dir(clean)
		out.Parent = &parent
	}
	links := make(map[string]string)
	for _, e := range ents {
		name := e.Name()
		full := filepath.Join(clean, name)
		if strings.HasPrefix(name, ".") || isHidden(full) {
			continue
		}
		if !e.IsDir() {
			if e.Type()&fs.ModeSymlink == 0 {
				continue
			}
			target := symlinkToVisibleDir(realHome, full)
			if target == "" {
				continue
			}
			links[name] = target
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
		entry := &out.Entries[i]
		target := links[entry.Name]
		if target == "" {
			target = filepath.Join(resolved, entry.Name)
		}
		if !protectedFolder(home, entry.Path) && !protectedFolder(realHome, target) {
			entry.Git = probeGit(target)
		}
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
	getHome, read := userHomeDir, readDir // 先取出来，理由见 withFolderTimeout。
	return withFolderTimeout(func() (FolderList, error) {
		home, realHome, err := homeDirs(getHome)
		if err != nil {
			return FolderList{}, err
		}
		return listFoldersIn(home, realHome, read, path)
	})
}

// checkDir 校验 workspace.create 的 dir，规则与 fs.list 相同，返回清理过的路径。
func checkDir(path string) (string, error) {
	getHome := userHomeDir
	return withFolderTimeout(func() (string, error) {
		home, realHome, err := homeDirs(getHome)
		if err != nil {
			return "", err
		}
		clean, _, err := checkDirIn(home, realHome, path)
		return clean, err
	})
}
