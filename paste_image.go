package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/transfer"
)

const pasteImageMaxAge = 24 * time.Hour

// pasteImageDirOverride 仅用于单元测试重定向临时贴图目录。
var pasteImageDirOverride string

func pasteImageDir() string {
	if strings.TrimSpace(pasteImageDirOverride) != "" {
		return pasteImageDirOverride
	}
	return filepath.Join(os.TempDir(), "hivetty-paste")
}

// pruneStalePasteImages 清理超过 maxAge 的临时截图文件，避免长期积压 /tmp。
func pruneStalePasteImages(dir string, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasPrefix(name, "paste-") || !strings.HasSuffix(name, ".png") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func saveClipboardPNG(dir string, pngBytes []byte) (string, error) {
	if len(pngBytes) == 0 {
		return "", fmt.Errorf("paste: empty png data")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	pruneStalePasteImages(dir, pasteImageMaxAge)

	var rb [4]byte
	_, _ = rand.Read(rb[:])
	name := fmt.Sprintf("paste-%s-%s.png", time.Now().Format("20060102-150405"), hex.EncodeToString(rb[:2]))
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, pngBytes, 0o600); err != nil {
		return "", err
	}
	return full, nil
}

func isSafeBarePathByte(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '_' || c == '.' || c == '/' || c == ':' || c == '@' || c == '+' || c == '-'
}

func shellQuotePath(p string) string {
	if p == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(p); i++ {
		if !isSafeBarePathByte(p[i]) {
			safe = false
			break
		}
	}
	if safe {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", "'\\''") + "'"
}

// handleTerminalPaste 在终端 ⌘V 时拦截 Finder 文件与纯图片剪贴板：
//   - Finder 文件列表：转为 shell 安全引用的绝对路径并拼接空格传入终端
//   - 若剪贴板同时含非空纯文本（如富文本预览附带的 PNG）：放行默认文本粘贴
//   - 纯图片（如系统截图）：落盘为临时 PNG 并粘贴路径，供 Claude Code / Codex / Shell 直接读取
func handleTerminalPaste(d transfer.Data, pasteFn func(string)) bool {
	if files, err := d.Files(); err == nil && len(files) > 0 {
		quoted := make([]string, 0, len(files))
		for _, f := range files {
			if strings.TrimSpace(f) != "" {
				quoted = append(quoted, shellQuotePath(f))
			}
		}
		if len(quoted) > 0 {
			pasteFn(strings.Join(quoted, " ") + " ")
			return true
		}
	}
	if text, err := d.Read(transfer.Text); err == nil && len(bytes.TrimSpace(text)) > 0 {
		return false
	}
	if png, err := d.Read(transfer.PNG); err == nil && len(png) > 0 {
		path, err := saveClipboardPNG(pasteImageDir(), png)
		if err != nil {
			return false
		}
		pasteFn(shellQuotePath(path) + " ")
		return true
	}
	return false
}
