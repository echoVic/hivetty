//go:build darwin

package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GUI 直接拉起的 daemon 即便 setsid 了，也还和 GUI 同属一个进程组合（coalition）。
// GUI 退出时还有进程留下，loginwindow 会去问「后台任务管理」这个 App 能不能在后台继续运行，
// 回答「不能」或者出错，就把组合里剩下的进程全部杀掉，所有终端会话随之中断。
// 交给 launchd 启动的 daemon 和它拉起的进程在自己的组合里，不会跟着组合一起被杀。
//
// 但这个任务仍记在 GUI 名下（LaunchServices 的 loadedJobs），退出时照样会问一次：回答「允许」时
// Dock 图标会留到 daemon 退出；「不能」或者出错时，任务会被卸掉，daemon 一样没了。这个归属甩不掉：
// 让 launchctl 声明不归 GUI 负责、或者隔着另一个任务去加载，都还是记在 GUI 名下。
// 平时不会出错，只有退出的同时应用的包正好被换掉才会，见 holdBundleSwap。
//
// 任务只加载进当前登录会话（gui/<uid> 域），不写进 ~/Library/LaunchAgents，
// 所以不会开机自启；plist 加载完就删掉。

const launchdDaemonLabelPrefix = "dev.hivetty.daemon."

type launchdJob struct {
	Label   string
	Args    []string
	Dir     string
	Env     []string // KEY=VALUE，原样交给 daemon
	LogPath string
}

type launchdJobState int

const (
	launchdJobAbsent launchdJobState = iota
	launchdJobStopped
	launchdJobRunning
)

func (s launchdJobState) String() string {
	switch s {
	case launchdJobStopped:
		return "stopped"
	case launchdJobRunning:
		return "running"
	}
	return "absent"
}

// launchctlFunc 执行一次 launchctl，返回它的输出；测试里换成假的。
type launchctlFunc func(args ...string) (string, error)

func runLaunchctl(args ...string) (string, error) {
	out, err := exec.Command("/bin/launchctl", args...).CombinedOutput()
	return string(out), err
}

// spawnDaemonService 让 launchd 以当前环境变量拉起 `exe -daemon`。
// 环境变量必须原样带过去：launchd 不继承调用方的环境，少了 HOME 之类的，daemon 会读写错的目录。
func spawnDaemonService(exe, addr, repoDir, logPath string) error {
	job := launchdJob{
		Label:   launchdDaemonLabel(addr),
		Args:    []string{exe, "-daemon", "-addr", addr, "-repo", repoDir},
		Dir:     repoDir,
		Env:     os.Environ(),
		LogPath: logPath,
	}
	return startLaunchdJob(runLaunchctl, os.Getuid(), filepath.Dir(logPath), job)
}

// launchdDaemonLabel 每个监听地址一个任务，同一地址只会有一个 daemon。
// stopDaemonService 让 launchd 停掉 addr 上的 daemon 任务（先 SIGTERM，daemon 会保存状态再退），
// 并等到 launchd 把这个任务彻底清掉才返回：bootout 是异步的，任务还在清理时用同一个标签
// 重新加载会失败，调用方就会退回到「直接拉起」，daemon 又成了界面的子进程。
// daemon 不是 launchd 任务时返回错误。
func stopDaemonService(addr string) error {
	return stopLaunchdJob(runLaunchctl, os.Getuid(), launchdDaemonLabel(addr), 30*time.Second)
}

// daemonServiceRunning 报告 launchd 是不是正在运行 addr 上的 daemon。
func daemonServiceRunning(addr string) bool {
	return launchdState(runLaunchctl, fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdDaemonLabel(addr))) == launchdJobRunning
}

func stopLaunchdJob(launchctl launchctlFunc, uid int, label string, timeout time.Duration) error {
	target := fmt.Sprintf("gui/%d/%s", uid, label)
	if launchdState(launchctl, target) == launchdJobAbsent {
		return fmt.Errorf(tr("daemon 不是由 launchd 管理的任务（%s），请手动结束它后重新打开 Hivetty"), target)
	}
	if out, err := launchctl("bootout", target); err != nil {
		// 任务可能恰好自己退了；只要它已经不在就算成功。
		if launchdState(launchctl, target) != launchdJobAbsent {
			return fmt.Errorf("launchctl bootout %s: %v: %s", target, err, strings.TrimSpace(out))
		}
	}
	deadline := time.Now().Add(timeout)
	for launchdState(launchctl, target) != launchdJobAbsent {
		if time.Now().After(deadline) {
			return fmt.Errorf(tr("launchd 在 %s 内没有清掉任务 %s"), timeout, target)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

func launchdDaemonLabel(addr string) string {
	return launchdDaemonLabelPrefix + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		}
		return '-'
	}, addr)
}

// startLaunchdJob 把任务加载进当前用户的 GUI 会话并立即运行。
// 任务已经在跑就不动它，由调用方去等它的健康检查；加载着但进程已退出的，先卸掉再加载。
func startLaunchdJob(launchctl launchctlFunc, uid int, plistDir string, job launchdJob) error {
	domain := fmt.Sprintf("gui/%d", uid)
	target := domain + "/" + job.Label
	switch launchdState(launchctl, target) {
	case launchdJobRunning:
		return nil
	case launchdJobStopped:
		if out, err := launchctl("bootout", target); err != nil {
			return fmt.Errorf("launchctl bootout %s: %v: %s", target, err, strings.TrimSpace(out))
		}
	}

	f, err := os.CreateTemp(plistDir, job.Label+"-*.plist")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(launchdPlist(job)); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if out, err := launchctl("bootstrap", domain, f.Name()); err != nil {
		// 两个窗口同时启动时，另一个可能刚好抢先加载了同一个任务。
		if launchdState(launchctl, target) == launchdJobRunning {
			return nil
		}
		return fmt.Errorf("launchctl bootstrap %s: %v: %s", target, err, strings.TrimSpace(out))
	}
	return nil
}

func launchdState(launchctl launchctlFunc, target string) launchdJobState {
	out, err := launchctl("print", target)
	return parseLaunchdJobState(out, err)
}

// parseLaunchdJobState 读 `launchctl print` 的输出。只看顶层（一个制表符缩进）的 state，
// 里面嵌套的 endpoints 等也有 state 行。
func parseLaunchdJobState(out string, err error) launchdJobState {
	if err != nil {
		return launchdJobAbsent
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "\tstate = "); ok {
			if strings.TrimSpace(v) == "running" {
				return launchdJobRunning
			}
			return launchdJobStopped
		}
	}
	return launchdJobStopped
}

// launchdManagedEnv 是 launchd 给每个任务自己设置的变量，不能用 GUI 进程的值去覆盖。
var launchdManagedEnv = map[string]bool{"XPC_SERVICE_NAME": true, "XPC_FLAGS": true}

func launchdPlist(job launchdJob) []byte {
	var b bytes.Buffer
	str := func(s string) {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(s))
		b.WriteString("</string>")
	}
	key := func(k string) {
		b.WriteString("\n\t<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>")
	}

	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>`)
	key("Label")
	str(job.Label)
	key("ProgramArguments")
	b.WriteString("<array>")
	for _, a := range job.Args {
		str(a)
	}
	b.WriteString("</array>")
	key("WorkingDirectory")
	str(job.Dir)

	env := map[string]string{}
	for _, kv := range job.Env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || launchdManagedEnv[k] {
			continue
		}
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	key("EnvironmentVariables")
	b.WriteString("<dict>")
	for _, k := range keys {
		key(k)
		str(env[k])
	}
	b.WriteString("\n\t</dict>")

	key("StandardOutPath")
	str(job.LogPath)
	key("StandardErrorPath")
	str(job.LogPath)
	key("RunAtLoad")
	b.WriteString("<true/>")
	// daemon 退出（包括崩溃）后不自动重启，等下一次打开 GUI 再拉起，和直接启动时一样。
	key("KeepAlive")
	b.WriteString("<false/>")
	// daemon 退出时不要连带结束它拉起的进程，那些由它自己收拾。
	key("AbandonProcessGroup")
	b.WriteString("<true/>")
	// 终端会话是用户正在交互的东西，不能被当成后台任务降速。
	key("ProcessType")
	str("Interactive")
	// 注销时 launchd 先发 SIGTERM，超时再 SIGKILL；默认只给 5 秒，
	// daemon 要先关 HTTP 服务（最多 3 秒）、保存工作区，再逐个结束终端。
	key("ExitTimeOut")
	b.WriteString("<integer>20</integer>")
	b.WriteString("\n</dict>\n</plist>\n")
	return b.Bytes()
}
