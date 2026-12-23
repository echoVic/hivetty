package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// ── Agent 干活时不让电脑闲置睡眠 ──
//
// 有本机的 Agent 在干活时，拉起系统自带的 caffeinate -i；停下来就结束它。只防闲置睡眠：
// 屏幕照常关，合上盖子、手动睡眠都不拦。dev server 之类的长驻命令不算；断线后远端照常运行的
// SSH 工作区也不算，那边不靠这台电脑。

const (
	keepAwakeEvery  = 5 * time.Second
	keepAwakeSilent = 10 * time.Minute // 这么久没有输出，就算状态还是「干活中」也不再算
	keepAwakeLinger = time.Minute      // Agent 停下后再等一会儿，免得两步之间反复开关
)

// daemonSettingsName 是 daemon 自己的设置文件，和状态文件放在同一个目录。
const daemonSettingsName = "daemon-settings.json"

type daemonSettings struct {
	// KeepAwake 为 nil 表示没设过，按开启处理。
	KeepAwake *bool `json:"keep_awake,omitempty"`
}

// KeepAwakeStatus 是防睡眠的开关和现状。
type KeepAwakeStatus struct {
	Supported bool `json:"supported"` // 这个系统上能用
	Enabled   bool `json:"enabled"`
	Active    bool `json:"active"` // 现在正在防止睡眠
}

type keepAwake struct {
	mu       sync.Mutex
	settings *daemonSettings // 从文件读进来的，nil 表示还没读
	paused   bool            // 正在交接给新 daemon
	lastBusy time.Time
	held     *sleepHold                 // 正在运行的 caffeinate，没有则为 nil
	hold     func() (*sleepHold, error) // 开始防止睡眠；测试里替换
}

// sleepHold 是一个正在防止睡眠的 caffeinate。
type sleepHold struct {
	stop  func()
	ended <-chan struct{} // 它退出时关闭，不管是谁结束的
}

// activeLocked 报告现在是不是真的在防止睡眠。
func (k *keepAwake) activeLocked() bool {
	if k.held == nil {
		return false
	}
	select {
	case <-k.held.ended:
		k.held = nil
		return false
	default:
		return true
	}
}

func (m *WorkspaceManager) daemonSettingsPath() string {
	if p := m.StatePath(); p != "" {
		return filepath.Join(filepath.Dir(p), daemonSettingsName)
	}
	return ""
}

func (k *keepAwake) enabledLocked(path string) bool {
	if k.settings == nil {
		k.settings = &daemonSettings{}
		if path != "" {
			raw, err := os.ReadFile(path)
			if err == nil {
				err = json.Unmarshal(raw, k.settings)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("hivettyd: 读不到 %s: %v", path, err)
			}
		}
	}
	return k.settings.KeepAwake == nil || *k.settings.KeepAwake
}

// KeepAwake 返回防睡眠的开关和现状。
func (m *WorkspaceManager) KeepAwake() KeepAwakeStatus {
	path := m.daemonSettingsPath()
	m.awake.mu.Lock()
	defer m.awake.mu.Unlock()
	return KeepAwakeStatus{Supported: runtime.GOOS == "darwin", Enabled: m.awake.enabledLocked(path), Active: m.awake.activeLocked()}
}

// SetKeepAwake 打开或关闭防睡眠，马上生效。
func (m *WorkspaceManager) SetKeepAwake(on bool) error {
	path := m.daemonSettingsPath()
	m.awake.mu.Lock()
	defer m.awake.mu.Unlock()
	m.awake.enabledLocked(path)
	next := *m.awake.settings
	next.KeepAwake = &on
	if path != "" {
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicWriteFile(path, append(raw, '\n'), 0o600); err != nil {
			return fmt.Errorf("保存设置失败: %w", err)
		}
	}
	m.awake.settings = &next
	if !on {
		m.awake.releaseLocked()
	}
	return nil
}

// StartKeepAwake 开始跟着 Agent 的状态防止睡眠，直到 ctx 取消。
// linger 返回 Agent 停下后还要多等多久，nil 或不足一分钟时按一分钟。
func (m *WorkspaceManager) StartKeepAwake(ctx context.Context, linger func() time.Duration) {
	if runtime.GOOS != "darwin" {
		return
	}
	go func() {
		tick := time.NewTicker(keepAwakeEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				m.pauseKeepAwake(true)
				return
			case now := <-tick.C:
				wait := keepAwakeLinger
				if linger != nil {
					wait = max(wait, linger())
				}
				m.keepAwakeTick(now, wait)
			}
		}
	}()
}

func (m *WorkspaceManager) keepAwakeTick(now time.Time, linger time.Duration) {
	busy := m.agentWorking(now)
	path := m.daemonSettingsPath()
	k := &m.awake
	k.mu.Lock()
	defer k.mu.Unlock()
	if busy {
		k.lastBusy = now
	}
	want := !k.paused && k.enabledLocked(path) && !k.lastBusy.IsZero() && now.Sub(k.lastBusy) <= linger
	switch {
	case want && !k.activeLocked():
		hold := k.hold
		if hold == nil {
			hold = holdIdleSleep
		}
		held, err := hold()
		if err != nil {
			log.Printf("hivettyd: 没能防止睡眠: %v", err)
			return
		}
		k.held = held
	case !want:
		k.releaseLocked()
	}
}

func (k *keepAwake) releaseLocked() {
	if k.activeLocked() {
		k.held.stop()
		k.held = nil
	}
}

// pauseKeepAwake 在 daemon 换成新程序之前结束 caffeinate：exec 之后进程号不变，它不会自己退出，
// 新程序也不知道有它。
func (m *WorkspaceManager) pauseKeepAwake(on bool) {
	m.awake.mu.Lock()
	defer m.awake.mu.Unlock()
	m.awake.paused = on
	if on {
		m.awake.releaseLocked()
	}
}

// holdIdleSleep 拉起 caffeinate。daemon 意外退出时它靠 -w 自己退出。
func holdIdleSleep() (*sleepHold, error) {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	return &sleepHold{ended: ended, stop: func() {
		_ = cmd.Process.Kill()
		<-ended
	}}, nil
}

// agentWorking 判断现在有没有要靠这台电脑醒着才能干活的 Agent。
func (m *WorkspaceManager) agentWorking(now time.Time) bool {
	for _, w := range m.List() {
		if w.Kind == WorkspaceKindSSH && w.KeepRemote {
			continue
		}
		for _, t := range w.Terminals() {
			if st, _ := w.DetectTerminalState(t); st != AgentStateWorking || now.Sub(t.PTY.LastOutputAt()) > keepAwakeSilent {
				continue
			}
			if w.runsAgent(t) {
				return true
			}
		}
	}
	return false
}

// runsAgent 判断终端里跑的是不是 Agent（或者它启动前的 setup），而不是普通命令。
func (s *Workspace) runsAgent(t *WorkspaceTerminal) bool {
	if s.setupProgress(t).Phase == pty.SetupRunning {
		return true
	}
	if root, _ := t.PTY.ProgramStatus(); root != nil && root.App != "" {
		return true
	}
	s.refreshRuntimeIfStale(5 * time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.detectedAgent != "" {
		return true
	}
	// 自己注册的 Agent 从进程名认不出来，主终端按新建时选的算；内置的认得出来，没认出来就是已经退出了。
	if t != s.terminals[0] || s.Agent == "shell" || s.Kind == WorkspaceKindSSH {
		return false
	}
	_, known := LookupCatalogEntry(s.Agent)
	return !known
}

// refreshRuntimeIfStale 在后台更新各终端里跑着什么。平时由界面取工作区信息时顺带更新，界面关着时靠这里。
func (s *Workspace) refreshRuntimeIfStale(age time.Duration) {
	if s.Kind == WorkspaceKindSSH {
		return
	}
	pids := map[string]int{}
	for _, t := range s.Terminals() {
		if exited, _ := t.PTY.Exited(); !exited && t.PTY.Pid() > 0 {
			pids[t.ID] = t.PTY.Pid()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(pids) == 0 || s.portsRefreshing || time.Since(s.cachedPortsAt) <= age {
		return
	}
	s.portsRefreshing = true
	go s.refreshRuntime(pids)
}
