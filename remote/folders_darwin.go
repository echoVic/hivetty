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
