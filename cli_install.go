package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultCLICandidateDirs() []string {
	var dirs []string
	for _, d := range []string{"/usr/local/bin", "/opt/homebrew/bin"} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			dirs = append(dirs, d)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	return dirs
}

func isOldHivettySymlink(targetPath string) bool {
	linkDest, err := os.Readlink(targetPath)
	if err != nil {
		return false
	}
	low := strings.ToLower(linkDest)
	return strings.Contains(low, "hivetty")
}

// installCLISymlink 在 candidateDirs 中寻找首个可写目录并安装 hivetty CLI 符号链接，
// 指向 exePath。已指向同一可执行文件时返回 alreadyCurrent=true。
func installCLISymlink(exePath string, candidateDirs []string) (targetPath string, alreadyCurrent bool, err error) {
	exePath = strings.TrimSpace(exePath)
	if exePath == "" {
		return "", false, errors.New(tr("无法定位当前可执行文件路径"))
	}
	if resolved, rerr := filepath.EvalSymlinks(exePath); rerr == nil {
		exePath = resolved
	} else if abs, aerr := filepath.Abs(exePath); aerr == nil {
		exePath = abs
	}
	if len(candidateDirs) == 0 {
		candidateDirs = defaultCLICandidateDirs()
	}
	if len(candidateDirs) == 0 {
		return "", false, errors.New(tr("未找到可用的 PATH 安装目录"))
	}

	var lastErr error
	for _, dir := range candidateDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			lastErr = err
			continue
		}
		cand := filepath.Join(dir, "hivetty")
		info, lerr := os.Lstat(cand)
		if lerr == nil {
			if info.Mode()&os.ModeSymlink == 0 {
				return "", false, fmt.Errorf(tr("%s 已存在且不是符号链接，拒绝覆盖"), cand)
			}
			if curResolved, rerr := filepath.EvalSymlinks(cand); rerr == nil && curResolved == exePath {
				return cand, true, nil
			}
			if !isOldHivettySymlink(cand) {
				return "", false, fmt.Errorf(tr("%s 已存在且指向其他程序，拒绝覆盖"), cand)
			}
			tmp := filepath.Join(dir, fmt.Sprintf(".hivetty-link-%d", os.Getpid()))
			if serr := os.Symlink(exePath, tmp); serr != nil {
				lastErr = serr
				continue
			}
			if rerr := os.Rename(tmp, cand); rerr != nil {
				_ = os.Remove(tmp)
				lastErr = rerr
				continue
			}
			return cand, false, nil
		}
		if !os.IsNotExist(lerr) {
			lastErr = lerr
			continue
		}
		if serr := os.Symlink(exePath, cand); serr != nil {
			lastErr = serr
			continue
		}
		return cand, false, nil
	}
	if lastErr == nil {
		lastErr = errors.New(tr("没有可写的安装目录"))
	}
	return "", false, lastErr
}

func pathContainsDir(pathEnv, dir string) bool {
	cleanDir := filepath.Clean(dir)
	for _, entry := range filepath.SplitList(pathEnv) {
		if filepath.Clean(strings.TrimSpace(entry)) == cleanDir {
			return true
		}
	}
	return false
}

func runInstallCLICommand() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	target, already, err := installCLISymlink(exe, nil)
	if err != nil {
		return "", err
	}
	msg := trf("已安装 CLI 命令：%s -> %s", target, exe)
	if already {
		msg = trf("CLI 命令已就绪：%s", target)
	}
	if dir := filepath.Dir(target); !pathContainsDir(os.Getenv("PATH"), dir) {
		msg += trf("（请确认 PATH 包含 %s）", dir)
	}
	return msg, nil
}
