package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testSwapDelay = time.Second

// 由 TestHoldBundleSwapWaitsAfterTheAppExits 启动，冒充应用：起一个和更新插件同样写法的安装脚本，
// 推迟换包，然后退出。脚本必须是它的子进程：父进程一退出，系统会叫醒停住的子进程，
// 靠停住脚本来推迟是不行的。
func TestHoldBundleSwapHelper(t *testing.T) {
	swapped := os.Getenv("HIVETTY_TEST_SWAPPED")
	if swapped == "" {
		t.Skip("只由 TestHoldBundleSwapWaitsAfterTheAppExits 启动")
	}
	script := strings.Repeat("# 真的脚本要长得多\n", 60) + `pid=$1 file=$2
trap '' HUP
while kill -0 "$pid" 2>/dev/null; do sleep 0.05; done
echo "$3" >> "$file"`
	if err := exec.Command("/bin/sh", "-c", script, "mygo-update", strconv.Itoa(os.Getpid()), swapped, "参数 里有空格").Start(); err != nil {
		t.Fatal(err)
	}
	if err := holdBundleSwap(testSwapDelay); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(swapped); err == nil {
		t.Fatal("应用还在运行就换包了")
	}
}

func TestHoldBundleSwapWaitsAfterTheAppExits(t *testing.T) {
	swapped := filepath.Join(t.TempDir(), "换包 记录")
	app := exec.Command(os.Args[0], "-test.run=^TestHoldBundleSwapHelper$", "-test.count=1")
	app.Env = append(os.Environ(), "HIVETTY_TEST_SWAPPED="+swapped)
	app.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 和从访达打开的应用一样，自成一个进程组
	if err := app.Run(); err != nil {
		t.Fatalf("%v", err)
	}
	exited := time.Now()
	for {
		if _, err := os.Stat(swapped); err == nil {
			break
		}
		if time.Since(exited) > 10*time.Second {
			t.Fatal("一直没有换包，更新装不上")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waited := time.Since(exited); waited < testSwapDelay-100*time.Millisecond {
		t.Fatalf("应用退出后 %v 就换包了，应等 %v", waited, testSwapDelay)
	}
	time.Sleep(300 * time.Millisecond)
	if got, _ := os.ReadFile(swapped); string(got) != "参数 里有空格\n" {
		t.Fatalf("应只换一次包，参数原样：%q", got)
	}
}

func TestHoldBundleSwapWithoutAnUpdate(t *testing.T) {
	if err := holdBundleSwap(time.Second); err == nil {
		t.Fatal("没有等着换包的更新时应报错")
	}
}
