package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// bundleSwapDelay 是应用退出后多久才换包。系统问一次「能不能留在后台」平时几十毫秒就答完。
const bundleSwapDelay = 2 * time.Second

// outliveScript 在进程 $1 退出后再活 $2 秒。
const outliveScript = `trap '' HUP
while kill -0 "$1" 2>/dev/null; do sleep 0.05; done
sleep "$2"`

// holdBundleSwap 让更新的安装脚本在本应用退出后再等 delay 才换包。
//
// 应用退出时 daemon 还在，loginwindow 会拿应用的包去问「后台任务管理」它能不能留在后台。
// 更新插件的安装脚本每 50 毫秒看一次，应用一退出就换包：两件事撞上时，系统找不到包，
// 回答的是出错（-98），loginwindow 便把记在应用名下的 daemon 任务卸掉，所有终端会话一起没了
// （实测大约四次里有一次）。这个归属甩不掉，隔着别的任务去加载也一样，所以只能让换包等它问完。
//
// 安装脚本在 mygo 里，改不了，但它等谁退出是参数里给的进程号。这里原样再起一个，只把那个进程号
// 换成一个比应用晚退出 delay 的小进程，然后结束原来的。（停住原来的脚本不行：应用一退出，
// 系统就会把它留下的停住的子进程叫醒。）
func holdBundleSwap(delay time.Duration) error {
	self := strconv.Itoa(os.Getpid())
	out, _ := exec.Command("/usr/bin/pgrep", "-P", self, "-f", "mygo-update").Output()
	held := false
	for _, f := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			return err
		}
		args, err := processArgs(pid)
		if err != nil {
			return err
		}
		i := slices.Index(args, self)
		if i < 0 {
			continue // 以前推迟过的，等的已经不是应用了；它的更新被新的取代，到时候什么也换不了
		}
		outlive := exec.Command("/bin/sh", "-c", outliveScript, "hivetty-outlive", self, fmt.Sprintf("%.3f", delay.Seconds()))
		if err := startChild(outlive); err != nil {
			return err
		}
		args[i] = strconv.Itoa(outlive.Process.Pid)
		if err := startChild(exec.Command(args[0], args[1:]...)); err != nil {
			return err
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			return err
		}
		held = true
	}
	if !held {
		return errors.New("找不到等着换包的安装脚本")
	}
	return nil
}

// startChild 启动 cmd，它结束时收掉，不留僵尸进程。
func startChild(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// processArgs 返回进程 pid 启动时的参数，一个不差（ps 的输出分不清参数里的空格和换行）。
func processArgs(pid int) ([]string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, fmt.Errorf("读不到进程 %d 的参数: %w", pid, err)
	}
	// 开头是参数个数，接着是程序路径、补齐用的若干个 0，然后是一个个以 0 结尾的参数。
	bad := fmt.Errorf("进程 %d 的参数格式不对", pid)
	if len(raw) < 4 {
		return nil, bad
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	_, rest, ok := bytes.Cut(raw[4:], []byte{0})
	if !ok {
		return nil, bad
	}
	parts := bytes.SplitN(bytes.TrimLeft(rest, "\x00"), []byte{0}, argc+1)
	if argc < 1 || len(parts) <= argc {
		return nil, bad
	}
	args := make([]string, argc)
	for i := range args {
		args[i] = string(parts[i])
	}
	return args, nil
}
