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
