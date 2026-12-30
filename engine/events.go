package engine

import "time"

const (
	EventWorkspaceCreated  = "workspace.created"
	EventWorkspaceUpdated  = "workspace.updated"
	EventWorkspaceArchived = "workspace.archived"
	EventTerminalCreated   = "terminal.created"
	EventTerminalClosed    = "terminal.closed"
	EventTerminalState     = "terminal.state"
	EventTerminalExited    = "terminal.exited"
	EventNotification      = "notification"
	EventReviewUpdated     = "review.updated"
	EventMergeCompleted    = "merge.completed"
	EventReviewLoop        = "review_loop.updated"
)

// Event 是 daemon 内部与 SSE 事件流广播的实时状态/生命周期事件。
type Event struct {
	ID          uint64         `json:"id"`
	Type        string         `json:"type"`
	WorkspaceID string         `json:"workspace_id,omitempty"`
	TerminalID  string         `json:"terminal_id,omitempty"`
	State       string         `json:"state,omitempty"`
	PrevState   string         `json:"prev_state,omitempty"`
	Detail      string         `json:"detail,omitempty"`
	At          time.Time      `json:"at"`
	Data        map[string]any `json:"data,omitempty"`
}

// SubscribeEvents 订阅 daemon 的实时事件流，返回只读 channel 与取消订阅函数。
func (m *WorkspaceManager) SubscribeEvents() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	m.eventMu.Lock()
	if !m.closed {
		if m.eventSubs == nil {
			m.eventSubs = make(map[chan Event]struct{})
		}
		m.eventSubs[ch] = struct{}{}
	}
	m.eventMu.Unlock()

	unsub := func() {
		m.eventMu.Lock()
		delete(m.eventSubs, ch)
		m.eventMu.Unlock()
	}
	return ch, unsub
}

// PublishEvent 分配递增序号并向所有订阅者非阻塞广播事件。
func (m *WorkspaceManager) PublishEvent(ev Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	m.eventMu.Lock()
	if m.closed {
		m.eventMu.Unlock()
		return
	}
	m.eventSeq++
	ev.ID = m.eventSeq
	for ch := range m.eventSubs {
		select {
		case ch <- ev:
		default:
		}
	}
	m.eventMu.Unlock()
}

func (m *WorkspaceManager) ensureWatcher() {
	m.eventMu.Lock()
	closed := m.closed
	m.eventMu.Unlock()
	if closed {
		return
	}
	m.watcherOnce.Do(func() {
		stop := make(chan struct{})
		m.eventMu.Lock()
		if m.closed {
			close(stop)
			m.eventMu.Unlock()
			return
		}
		m.watcherStop = stop
		m.eventMu.Unlock()
		go m.watchStateTransitions(stop)
	})
}

func (m *WorkspaceManager) stopWatcher() {
	m.eventMu.Lock()
	m.closed = true
	stop := m.watcherStop
	m.watcherStop = nil
	m.eventMu.Unlock()
	if stop != nil {
		close(stop)
	}
}

// isClosed 报告 daemon 是不是正在退出。
func (m *WorkspaceManager) isClosed() bool {
	m.eventMu.Lock()
	defer m.eventMu.Unlock()
	return m.closed
}

func (m *WorkspaceManager) watchStateTransitions(stop <-chan struct{}) {
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			for _, w := range m.List() {
				for _, tm := range w.Terminals() {
					cur, reason := w.DetectTerminalState(tm)
					progRev := tm.PTY.ProgramStatusRevision()
					w.mu.Lock()
					prev := tm.lastState
					prevRev := tm.lastProgRev
					changed := prev != cur
					progChanged := progRev != prevRev && progRev > 0
					if changed {
						tm.lastState = cur
						tm.stateSince = time.Now()
					}
					if progChanged {
						tm.lastProgRev = progRev
					}
					w.mu.Unlock()
					if (changed && prev != "") || progChanged {
						var evData map[string]any
						if root, subs := tm.PTY.ProgramStatus(); root != nil || len(subs) > 0 {
							evData = make(map[string]any, 3)
							if root != nil {
								if root.Kind != "" {
									evData["kind"] = root.Kind
								}
								if root.Progress != nil {
									evData["progress"] = *root.Progress
								}
							}
							if len(subs) > 0 {
								evData["sub_tasks_count"] = len(subs)
							}
						}
						m.PublishEvent(Event{
							Type:        EventTerminalState,
							WorkspaceID: w.ID,
							TerminalID:  tm.ID,
							State:       cur,
							PrevState:   prev,
							Detail:      reason.Detail,
							At:          reason.At,
							Data:        evData,
						})
					}
					if changed && prev != "" {
						m.notifySSHAgent(w, tm, cur, reason)
					}
				}
			}
		}
	}
}

func (m *WorkspaceManager) watchTerminalExit(w *Workspace, t *WorkspaceTerminal) {
	if w == nil || t == nil || t.PTY == nil {
		return
	}
	done := t.PTY.Done()
	wid, tid := w.ID, t.ID
	go func() {
		<-done
		_, code := t.PTY.Exited()
		scroll := stripANSI(t.PTY.Scrollback())
		var ag, sid string
		if w.Kind != WorkspaceKindSSH {
			ag, sid = ExtractAgentSessionID(scroll)
		}
		sessionCaptured := false

		w.mu.Lock()
		if t.AgentSessionID == "" && sid != "" {
			t.AgentSessionID = sid
			t.ResumeAgent = ag
			sessionCaptured = true
		}
		prev := t.lastState
		t.lastState = AgentStateExited
		w.mu.Unlock()

		if sessionCaptured {
			m.saveStateBestEffort()
		}
		now := time.Now()
		m.PublishEvent(Event{
			Type:        EventTerminalExited,
			WorkspaceID: wid,
			TerminalID:  tid,
			State:       AgentStateExited,
			PrevState:   prev,
			At:          now,
			Data:        map[string]any{"exit_code": code, "session_id": sid},
		})
		if prev != AgentStateExited {
			m.PublishEvent(Event{
				Type:        EventTerminalState,
				WorkspaceID: wid,
				TerminalID:  tid,
				State:       AgentStateExited,
				PrevState:   prev,
				Detail:      "进程已退出",
				At:          now,
			})
		}
	}()
}
