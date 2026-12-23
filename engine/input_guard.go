package engine

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// ── 别把消息发进确认框 ──
//
// Agent 弹出权限确认时，默认选中的往往是「允许」。这时发一段话再回车，话会丢掉，回车会替用户点头。
// 所以给终端发内容前先看它是不是在等人回答：是就不发，把原因告诉调用方。
// 确实要回答那个确认的，由调用方明说（InputRequest.Force）。

// TerminalBusyError 表示终端正在等人回答，或者 Agent 还没启动，现在发内容会发错地方。
type TerminalBusyError struct{ Reason StateReason }

func (e *TerminalBusyError) Error() string {
	return "目标终端现在不能收消息：" + e.Reason.Detail
}

// ErrInputTimeout 表示等了很久，终端还是不能收消息。
var ErrInputTimeout = errors.New("等待超时，消息没有发送")

// dialogOnScreen 是 Claude Code 和 Codex 的确认框在屏幕上的样子（小写）。
var dialogOnScreen = regexp.MustCompile(`esc to cancel|enter to (confirm|select)|do you want to|would you like to|allow once|permission required|[(\[]y/n[)\]]|(?m)^\W*[❯›]\s*\d+\.`)

// dialogSettle 是用户按键之后等屏幕重画的时间。
const dialogSettle = 400 * time.Millisecond

// hookDialogAnswered 判断 hook 上报的「等确认」是不是已经被用户回答了。
// 允许之后要等工具跑完才有下一次上报，拒绝之后则完全没有，所以看确认框还在不在屏幕上。
func hookDialogAnswered(t *WorkspaceTerminal, reported, lastIn, now time.Time) bool {
	if !lastIn.After(reported) || now.Sub(lastIn) < dialogSettle {
		return false
	}
	current, ok := currentScreen(t)
	return ok && !dialogOnScreen.MatchString(current)
}

// currentScreen 返回终端当前屏幕上的文字（小写，不含回滚区）。没有屏幕仿真器时 ok 为 false。
func currentScreen(t *WorkspaceTerminal) (text string, ok bool) {
	text, ok = t.PTY.ScreenText()
	if !ok {
		return "", false
	}
	_, rows := t.PTY.Size()
	text, _, _ = tailLinesText(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n \t"), rows)
	return strings.ToLower(text), true
}

// clearAnsweredHook 丢掉已经回答过的「等确认」。其间 hook 又报了新的就不动。
func (s *Workspace) clearAnsweredHook(t *WorkspaceTerminal, reported time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.hookState != AgentStateBlocked || !t.hookAt.Equal(reported) {
		return
	}
	t.hookState, t.hookInfo = "", ""
	if len(s.terminals) > 0 && t == s.terminals[0] {
		s.hookState, s.hookInfo, s.permission = "", "", nil
	}
}

// inputBlock 返回终端现在为什么不能收消息；ok 为 false 表示可以收。
func (s *Workspace) inputBlock(t *WorkspaceTerminal) (reason StateReason, ok bool) {
	st, reason := s.DetectTerminalState(t)
	if st == AgentStateBlocked {
		return reason, true
	}
	if s.setupProgress(t).Phase == pty.SetupRunning {
		return reason, true
	}
	if text, has := t.PTY.ScreenText(); has {
		if _, rows := t.PTY.Size(); startupDialogVisible(text, rows) {
			return StateReason{Source: "heuristic", Rule: "startup_dialog", Detail: "等待信任目录确认", At: time.Now()}, true
		}
	}
	return StateReason{}, false
}

// InputBlock 返回主终端现在为什么不能收消息，以及从什么时候开始的。
func (m *WorkspaceManager) InputBlock(wid string) (reason StateReason, since time.Time, blocked bool) {
	s, err := m.Get(wid)
	if err != nil {
		return StateReason{}, time.Time{}, false
	}
	t := s.main()
	if reason, blocked = s.inputBlock(t); !blocked {
		return StateReason{}, time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	since = time.Now()
	if t.lastState == AgentStateBlocked && !t.stateSince.IsZero() {
		since = t.stateSince
	}
	return reason, since, true
}

// InputWhenReady 等终端能收消息了再发，最多等 timeout。
func (m *WorkspaceManager) InputWhenReady(ctx context.Context, wid, tid string, req InputRequest, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req.Force = false
	starting := false
	for {
		s, err := m.Get(wid)
		if err != nil {
			return err
		}
		t, err := s.Terminal(tid)
		if err != nil {
			return err
		}
		reason, blocked := s.inputBlock(t)
		if !blocked {
			if starting { // Agent 刚启动，等它画好输入框
				t.PTY.WaitForReady(1500*time.Millisecond, 20*time.Second)
				starting = false
				continue
			}
			err := m.Input(wid, tid, req)
			var busy *TerminalBusyError
			if !errors.As(err, &busy) {
				return err
			}
			reason = busy.Reason
		} else if reason.Source == "setup" || reason.Rule == "startup_dialog" {
			starting = true
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errors.Join(ErrInputTimeout, &TerminalBusyError{Reason: reason})
			}
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
