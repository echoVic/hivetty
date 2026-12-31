package engine

import (
	"fmt"
	"log"
	"syscall"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// ── daemon 升级交接 ──
//
// 升级 daemon 不重启终端里的进程：旧 daemon 把所有会话冻结、导出成一份 DaemonHandoff，
// 带着各个 PTY 的 fd 直接 exec 成新版本的自己；新 daemon 用 RestoreHandoff 把工作区
// 照持久化状态重建出来，终端接回仍在运行的进程（见 pty.Handoff）。

// HandoffVersion 是交接格式的版本。新旧 daemon 的版本不一致时不做交接。
const HandoffVersion = 1

// DaemonHandoff 是旧 daemon 交给下一个进程的全部内容。
type DaemonHandoff struct {
	Version    int                  `json:"version"`
	CreatedAt  time.Time            `json:"created_at"`
	State      PersistedDaemonState `json:"state"`
	Terminals  []HandoffTerminal    `json:"terminals"`
	Workspaces []HandoffWorkspace   `json:"workspaces"`
}

// HandoffTerminal 是一个仍在运行的终端：冻结了的 PTY 会话，加上状态文件里不存的运行时状态。
type HandoffTerminal struct {
	WID     string      `json:"wid"`
	TID     string      `json:"tid"`
	Session pty.Handoff `json:"session"`

	Gen           int       `json:"gen,omitempty"`
	Resumed       bool      `json:"resumed,omitempty"`
	DetectedAgent string    `json:"detected_agent,omitempty"`
	ActiveCmd     string    `json:"active_cmd,omitempty"`
	SpawnEpoch    int       `json:"spawn_epoch,omitempty"`
	HookState     string    `json:"hook_state,omitempty"`
	HookAt        time.Time `json:"hook_at,omitempty"`
	HookInfo      string    `json:"hook_info,omitempty"`
	HookAgent     string    `json:"hook_agent,omitempty"`
	LastState     string    `json:"last_state,omitempty"`
	TurnAt        time.Time `json:"turn_at,omitzero"`
	TurnReply     string    `json:"turn_reply,omitempty"`
	DevID         string    `json:"dev_id,omitempty"`
}

// HandoffWorkspace 是一个工作区不在状态文件里的运行时状态。
// 等待确认的权限请求不带过去：发起它的那次 HTTP 调用撑不过 exec。
type HandoffWorkspace struct {
	WID              string                 `json:"wid"`
	Unread           int                    `json:"unread,omitempty"`
	LastNotify       *WorkspaceNotification `json:"last_notify,omitempty"`
	LastAgentMessage string                 `json:"last_agent_message,omitempty"`
	DetectedAgent    string                 `json:"detected_agent,omitempty"`
	ActiveCmd        string                 `json:"active_cmd,omitempty"`
	HookState        string                 `json:"hook_state,omitempty"`
	HookAt           time.Time              `json:"hook_at,omitempty"`
	HookInfo         string                 `json:"hook_info,omitempty"`
	HookAgent        string                 `json:"hook_agent,omitempty"`
	Setup            *worktreeSetup         `json:"setup,omitempty"`   // 还没跑完的 setup
	Pending          *pendingPrompt         `json:"pending,omitempty"` // 还没交给 Agent 的任务
}

// PrepareHandoff 冻结所有仍在运行的终端并导出交接内容，各 PTY 的 fd 设成 exec 后保持打开。
// 之后要么 exec，要么调 AbortHandoff 恢复；任何一个终端冻结不了都会整体放弃并恢复原状。
// 已经退出的终端不在交接里，新 daemon 会像普通重启那样处理它们。
func (m *WorkspaceManager) PrepareHandoff() (*DaemonHandoff, error) {
	m.freezeReviews()
	m.saveStateBestEffort()
	m.pauseKeepAwake(true)
	h := &DaemonHandoff{Version: HandoffVersion, CreatedAt: time.Now(), State: m.snapshotState()}
	for _, w := range m.List() {
		w.mu.Lock()
		h.Workspaces = append(h.Workspaces, HandoffWorkspace{
			WID:              w.ID,
			Unread:           w.unread,
			LastNotify:       w.lastNotify,
			LastAgentMessage: w.lastAgentMessage,
			DetectedAgent:    w.detectedAgent,
			ActiveCmd:        w.activeCmd,
			HookState:        w.hookState,
			HookAt:           w.hookAt,
			HookInfo:         w.hookInfo,
			HookAgent:        w.hookAgent,
			Setup:            w.setup,
			Pending:          w.pending,
		})
		terms := append([]*WorkspaceTerminal(nil), w.terminals...)
		metas := make([]HandoffTerminal, len(terms))
		for i, t := range terms {
			metas[i] = HandoffTerminal{
				WID: w.ID, TID: t.ID,
				Gen: t.Gen, Resumed: t.Resumed, DetectedAgent: t.detectedAgent, ActiveCmd: t.activeCmd,
				SpawnEpoch: t.spawnEpoch, HookState: t.hookState, HookAt: t.hookAt, HookInfo: t.hookInfo, HookAgent: t.hookAgent,
				LastState: t.lastState, TurnAt: t.turnAt, TurnReply: t.turnReply, DevID: t.DevID,
			}
		}
		w.mu.Unlock()

		for i, t := range terms {
			if t.PTY == nil {
				continue
			}
			sess, err := t.PTY.Freeze()
			if err == pty.ErrExited {
				continue
			}
			if err == nil {
				err = t.PTY.KeepOnExec(true)
			}
			if err != nil {
				m.AbortHandoff()
				return nil, fmt.Errorf("终端 %s/%s 无法交接: %w", w.ID, t.ID, err)
			}
			metas[i].Session = *sess
			h.Terminals = append(h.Terminals, metas[i])
		}
	}
	return h, nil
}

// AbortHandoff 撤销 PrepareHandoff：所有终端接着读，fd 恢复成 exec 时关闭。
func (m *WorkspaceManager) AbortHandoff() {
	m.reviewsFrozen.Store(false)
	m.pauseKeepAwake(false)
	for _, w := range m.List() {
		for _, t := range w.Terminals() {
			if t.PTY == nil {
				continue
			}
			_ = t.PTY.KeepOnExec(false)
			t.PTY.Thaw()
		}
	}
}

// RestoreHandoff 在新 daemon 里按交接内容重建工作区，返回重建的工作区数和接回的终端数。
// 没能接回的终端（状态里没有它的工作区，或接管失败改为重新启动）会被结束，不留下没人管的进程。
func (m *WorkspaceManager) RestoreHandoff(h *DaemonHandoff) (restored, adopted int, err error) {
	if h == nil {
		return 0, 0, fmt.Errorf("没有交接内容")
	}
	if h.Version != HandoffVersion {
		return 0, 0, fmt.Errorf("交接格式版本是 %d，本程序只认 %d", h.Version, HandoffVersion)
	}
	a := &adoption{terminals: map[string]*HandoffTerminal{}, workspaces: map[string]*HandoffWorkspace{}}
	for i := range h.Terminals {
		t := &h.Terminals[i]
		a.terminals[terminalKey(t.WID, t.TID)] = t
	}
	for i := range h.Workspaces {
		a.workspaces[h.Workspaces[i].WID] = &h.Workspaces[i]
	}
	restored, err = m.restoreState(h.State, a)
	for _, t := range a.terminals {
		log.Printf("hivettyd: 终端 %s/%s 没有接回，结束它的进程（pid %d）", t.WID, t.TID, t.Session.PID)
		if t.Session.PID > 0 {
			_ = syscall.Kill(-t.Session.PID, syscall.SIGHUP)
		}
		if t.Session.FD >= 0 {
			_ = syscall.Close(t.Session.FD)
		}
	}
	return restored, a.adopted, err
}

// adoption 记着交接里还没被接回的终端。nil 表示普通恢复，所有方法都可以在 nil 上调用。
type adoption struct {
	terminals  map[string]*HandoffTerminal
	workspaces map[string]*HandoffWorkspace
	adopted    int
}

// holds 报告交接里有没有这个工作区的终端。
func (a *adoption) holds(wid string) bool {
	if a == nil {
		return false
	}
	for _, t := range a.terminals {
		if t.WID == wid {
			return true
		}
	}
	return false
}

func terminalKey(wid, tid string) string { return wid + "\x00" + tid }

// sessionFor 返回 wid/tid 这个终端的会话：交接里有就接回来，没有或接不回来就用 spawn 新起一个。
// 接回来时同时返回它的运行时状态。
func (a *adoption) sessionFor(wid, tid string, spawn func() (*pty.Session, error)) (*pty.Session, *HandoffTerminal, error) {
	if a != nil {
		key := terminalKey(wid, tid)
		if ht := a.terminals[key]; ht != nil {
			ps, err := pty.Adopt(ht.Session)
			if err == nil {
				delete(a.terminals, key)
				a.adopted++
				return ps, ht, nil
			}
			// 留在 terminals 里，RestoreHandoff 收尾时会结束这个接不回来的进程。
			log.Printf("hivettyd: 接回终端 %s/%s 失败，改为重新启动: %v", wid, tid, err)
		}
	}
	ps, err := spawn()
	return ps, nil, err
}

// applyTo 把交接带来的运行时状态放回接回来的终端。
func (ht *HandoffTerminal) applyTo(t *WorkspaceTerminal) {
	if ht == nil {
		return
	}
	t.Gen = ht.Gen
	t.Resumed = ht.Resumed
	t.detectedAgent = ht.DetectedAgent
	t.activeCmd = ht.ActiveCmd
	t.spawnEpoch = ht.SpawnEpoch // 旧版本交过来的没有这一项，留 0：接着跑的进程，它的上报都收
	t.hookState = ht.HookState
	t.hookAt = ht.HookAt
	t.hookInfo = ht.HookInfo
	t.hookAgent = ht.HookAgent
	t.turnAt, t.turnReply = ht.TurnAt, ht.TurnReply
	if ht.LastState != "" {
		t.lastState = ht.LastState
	}
	// 旧 daemon 不交这个时间。留零的话，闲着的终端看上去已经闲了很久，审查循环会马上暂停。
	t.stateSince = time.Now()
	if ht.DevID != "" {
		t.Role, t.DevID = TerminalRoleDev, ht.DevID
	}
}

// applyWorkspace 把交接带来的工作区运行时状态放回去。
func (a *adoption) applyWorkspace(w *Workspace) {
	if a == nil {
		return
	}
	hw := a.workspaces[w.ID]
	if hw == nil {
		return
	}
	w.unread = hw.Unread
	w.lastNotify = hw.LastNotify
	w.lastAgentMessage = hw.LastAgentMessage
	w.detectedAgent = hw.DetectedAgent
	w.activeCmd = hw.ActiveCmd
	w.hookState = hw.HookState
	w.hookAt = hw.HookAt
	w.hookInfo = hw.HookInfo
	w.hookAgent = hw.HookAgent
	w.setup = hw.Setup
	w.pending = hw.Pending
}
