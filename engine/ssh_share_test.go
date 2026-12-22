package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const shareOpt = "-o ControlPath=${HOME}/.hivetty/ssh/%C"

// useShareSSH 换上假 ssh 和一个够短的家目录（socket 路径放得下），返回家目录和参数记录文件。
// -G 回答 config，-O check 只在 master 文件存在时成功，其余交给 body。
func useShareSSH(t *testing.T, config, body string) (home, args string) {
	t.Helper()
	useScriptSSH(t, `echo "$*" >> "$HOME/args"
case $1 in -G) printf '%s\n' "$CONFIG"; exit 0 ;; esac
case "$1 $2" in
  "-O check") cat "$HOME/master" 2>/dev/null; exit ;;
  "-O stop") rm "$HOME/master"; exit ;;
esac
`+body)
	home, err := os.MkdirTemp("/tmp", "hv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("CONFIG", config)
	return home, filepath.Join(home, "args")
}

func runSSHWrapper(t *testing.T) {
	t.Helper()
	argv, err := buildSSHCommand("dev", "")
	if err != nil {
		t.Fatal(err)
	}
	argv[2] = strings.Replace(argv[2], "-ge 50", "-ge 5", 1) // 测试里不等满 5 秒
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("终端里多了输出或出错: %v %q", err, out)
	}
}

func TestSSHWrapperSharesConnection(t *testing.T) {
	home, args := useShareSSH(t, "controlmaster false", "")
	runSSHWrapper(t)
	want := "-o ControlMaster=auto " + shareOpt + " -o ControlPersist=10m -t -- dev"
	if got := lastLine(mustRead(t, args)); got != want {
		t.Errorf("ssh 参数 = %q, want %q", got, want)
	}
	for _, dir := range []string{".hivetty", ".hivetty/ssh"} {
		if st, err := os.Stat(filepath.Join(home, dir)); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s 只能自己访问: %v %v", dir, st, err)
		}
	}
}

// 用户自己配了连接共享，或者家目录太长放不下 socket 时，不加任何参数，也不建目录。
func TestSSHWrapperLeavesConnectionAlone(t *testing.T) {
	for name, c := range map[string]struct{ config, sub string }{
		"用户配了 ControlPath": {"controlpath /x/cm", ""},
		"家目录太长":            {"", strings.Repeat("长", 10)},
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := useShareSSH(t, c.config, "")
			home = filepath.Join(home, c.sub)
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			runSSHWrapper(t)
			if got := lastLine(mustRead(t, home+"/args")); got != "-t -- dev" {
				t.Errorf("ssh 参数 = %q", got)
			}
			if _, err := os.Stat(home + "/.hivetty"); err == nil {
				t.Error("不该建目录")
			}
			if got := sshShareOptions(context.Background(), []string{"--", "dev"}); got != nil {
				t.Errorf("后台也不该借用: %q", got)
			}
		})
	}
}

func TestSSHScriptUsesSharedConnection(t *testing.T) {
	home, args := useShareSSH(t, "", `case "$*" in
  *"-W 127.0.0.1:1"*) exit 255 ;;
  *ControlPath=*) echo HIVETTY:shared ;;
  *) echo "Permission denied (password)." >&2; exit 255 ;;
esac`)
	ctx := context.Background()
	if _, err := runSSHScript(ctx, "me@dev:2222", "x"); err == nil || !strings.Contains(err.Error(), "先在它的终端里登录") {
		t.Fatalf("终端没登录时应提示去登录: %v", err)
	}
	writeRemote(t, home, "master", "Master running (pid=1)\n", 0o600)
	out, err := runSSHScript(ctx, "me@dev:2222", "x")
	if err != nil || len(out) != 1 || out[0] != "shared" {
		t.Fatalf("应借用终端的连接: %q %v", out, err)
	}
	if got := lastLine(mustRead(t, args)); !strings.HasSuffix(got, "-o ControlMaster=no "+shareOpt+" -p 2222 -- me@dev exec sh -s") {
		t.Errorf("ssh 参数 = %q", got)
	}
}

// 共享连接已经断了但 ssh 还没发现：停用它，自己连。别的标签刚换上新连接时不能停。
func TestSSHShareDropsDeadConnection(t *testing.T) {
	home, args := useShareSSH(t, "", `case "$*" in *"-W 127.0.0.1:1"*) [ -z "$REPLACE" ] || echo "$REPLACE" > "$HOME/master"; exec sleep 30 ;; esac`)
	for _, replace := range []string{"", "Master running (pid=2)"} {
		t.Setenv("REPLACE", replace)
		writeRemote(t, home, "master", "Master running (pid=1)\n", 0o600)
		_ = os.Remove(args)
		runSSHWrapper(t)
		got := mustRead(t, args)
		if stopped := strings.Contains(got, "-O stop"); stopped != (replace == "") {
			t.Errorf("新连接 %q：停用 = %v", replace, stopped)
		}
		if !strings.HasSuffix(lastLine(got), " -t -- dev") {
			t.Errorf("最后应连上: %s", got)
		}
	}
}
