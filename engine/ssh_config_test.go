package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSSHConfigHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	mkdirAll(t, filepath.Join(dir, "conf.d"))
	writeFile(t, filepath.Join(dir, "config"), `# 注释
Host dev  build-box # 行尾注释
  HostName 10.0.0.2
host=eq
HOST "quoted name" *.corp !skip web?
Include conf.d/*.conf ~/extra
Include config
Include missing
Host dev last
`)
	writeFile(t, filepath.Join(dir, "conf.d", "a.conf"), "Host inc-a\nInclude config\n")
	writeFile(t, filepath.Join(home, "extra"), "Host inc-home\n")

	want := []string{"dev", "build-box", "eq", "quoted name", "inc-a", "inc-home", "last"}
	if got := SSHConfigHosts(); !slices.Equal(got, want) {
		t.Fatalf("SSHConfigHosts() = %q, want %q", got, want)
	}
}

func TestSSHConfigHostsWithoutConfig(t *testing.T) {
	if got := sshConfigHosts(filepath.Join(t.TempDir(), ".ssh")); len(got) != 0 {
		t.Fatalf("没有配置文件时应为空，实际 %q", got)
	}
}

func mkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
