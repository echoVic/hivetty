package engine

import (
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/echoVic/hivetty/engine/pty"
)

// ── Agent 启动前的 setup ──
//
// setup 命令在主终端里跑，跑完同一个终端接着启动 Agent：装依赖的输出看得见，要回答的问题答得了，
// Ctrl-C 能停。有一条不成功就不启动 Agent，留在 shell 里等用户处理。没同意过的命令先在终端里问一次。
// 脚本走到哪一步用 OSC 7501 的 hivetty=setup… 标记报告，见 pty.SetupProgress。

// worktreeSetup 是一次新建要在 Agent 之前做的事。
type worktreeSetup struct {
	RepoRoot string   `json:"repo_root"`
	Cmds     []string `json:"cmds"`
}

const (
	// SetupTool 是「要不要运行 setup」这个问题在 PermissionRequest 里的 Tool。
	SetupTool = "setup"
	// SetupRunningRule 是 setup 正在运行时 StateReason 的 Rule。
	SetupRunningRule = "running"
)

// listing 是给用户看的命令清单。
func (su worktreeSetup) listing() string {
	var b strings.Builder
	for i, c := range su.Cmds {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, strings.ReplaceAll(visibleCommand(c), "\n", "\n     "))
	}
	out := strings.TrimRight(b.String(), "\n")
	if n := screenLines(out); n > 15 {
		out += "\n" + fmt.Sprintf(bilingual("（一共 %d 行，先往上翻，从头看完再决定）", "(%d lines in total: scroll up and read them from the top first)"), n)
	}
	return out
}

// screenLines 估计文字在 80 列的终端里占几行。
func screenLines(text string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		n += 1 + max(0, utf8.RuneCountInString(line)-1)/80
	}
	return n
}

// AnswerSetup 替用户在终端里回答「要不要运行 setup」。seq 对不上说明那个问题已经过去了。
func (m *WorkspaceManager) AnswerSetup(wid string, seq uint64, yes bool) error {
	w, err := m.Get(wid)
	if err != nil {
		return err
	}
	_, req := w.AgentReply()
	if req == nil || req.Tool != SetupTool || req.Seq != seq {
		return ErrPermissionStale
	}
	key := "n\r"
	if yes {
		key = "y\r"
	}
	if _, err := w.PTY().Write([]byte(key)); err != nil {
		return fmt.Errorf("写入终端失败: %w", err)
	}
	return nil
}

// pendingPrompt 是还没交给 Agent 的任务描述。
type pendingPrompt struct {
	Text   string   `json:"text,omitempty"`
	Images []string `json:"images,omitempty"`
	Submit bool     `json:"submit,omitempty"`
}

const worktreeSetupTemplate = `trap ':' INT
sh_bin="$1"; HV_R="$2"; HV_W="$3"; HV_B="$4"; HV_BASE="$5"; ask="$6"; list="$7"; total="$8"; shift 8
if [ "$ask" = 1 ]; then
  printf '\033]7501;hivetty=setup-ask\007\033[1m{{ask}}\033[0m\r\n%s\r\n' "$list"
  while :; do
    printf '{{question}}'
    read -r ans || ans=n
    case "$ans" in
      [yY]|[yY][eE][sS]) printf '\033]7501;hivetty=setup-yes\007'; break ;;
      ''|[nN]|[nN][oO]) printf '\033[2m{{skipped}}\033[0m\r\n'; shift $((total * 2)); total=0; break ;;
    esac
  done
fi
i=0
failed=0
while [ "$i" -lt "$total" ]; do
  i=$((i + 1))
  printf '\033]7501;hivetty=setup;%d;%d\007\033[2m[setup %d/%d]\033[0m %s\r\n' "$i" "$total" "$i" "$total" "$1"
  HIVETTY_REPO_ROOT="$HV_R" HIVETTY_WORKTREE_DIR="$HV_W" HIVETTY_BRANCH="$HV_B" HIVETTY_BASE_BRANCH="$HV_BASE" /bin/sh -c "$2"
  ec=$?
  if [ "$ec" -ne 0 ]; then
    printf '\033]7501;hivetty=setup-failed;%d;%d;%d\007\r\n\033[33m{{failed}}\033[0m\r\n' "$i" "$total" "$ec" "$i" "$ec"
    failed=1
    break
  fi
  shift 2
done
if [ "$failed" = 0 ]; then
  printf '\033]7501;hivetty=run\007'
  if [ $# -gt 0 ]; then
    trap - INT
    exec "$@"
  fi
fi
` + interactiveShellTail

// worktreeSetupScript 的提示按界面语言写。plainShell 表示这个工作区不启动 Agent。
func worktreeSetupScript(plainShell bool) string {
	text := map[string]string{
		"ask": bilingual("这个仓库的 .hivetty.json 要求新建 Worktree 后先运行：",
			"This repository's .hivetty.json asks to run the following in a new worktree first:"),
		"question": bilingual("要运行吗？同意后，这个仓库的这组命令以后不再问。输入 y 运行，n 跳过：",
			"Run them? If you say yes, Hivetty won't ask again for these commands in this repository. Type y to run, n to skip: "),
		"skipped": bilingual("已跳过 setup", "Setup skipped"),
		"failed": bilingual("[setup 第 %d 条没有成功 (code=%d)，Agent 没有启动 · 处理好以后重启工作区就会启动 Agent]",
			"[setup step %d failed (code=%d), so the agent was not started · fix it, then restart the workspace to start the agent]"),
	}
	if plainShell {
		text["failed"] = bilingual("[setup 第 %d 条没有成功 (code=%d)，后面的没有运行]",
			"[setup step %d failed (code=%d); the remaining steps were not run]")
	}
	script := worktreeSetupTemplate
	for k, v := range text {
		script = strings.Replace(script, "{{"+k+"}}", shellSingleQuoted(v), 1)
	}
	return script
}

// shellSingleQuoted 让文字能放进脚本里已经写好的一对单引号中间。
func shellSingleQuoted(s string) string { return strings.ReplaceAll(s, "'", `'\''`) }

// visibleCommand 把命令写成看得全的样子：要用户点头的内容必须原样看得到，不能靠转义序列、双向文字控制符
// 藏起来，也不能用一大片空白挤到视线外面。看不见的字符写成 \u 的样子，大片空白写成 ⏎×行数、␣×个数。
func visibleCommand(cmd string) string {
	var b strings.Builder
	runes := []rune(cmd)
	for i := 0; i < len(runes); {
		end := i
		for end < len(runes) && strings.ContainsRune(" \t\n", runes[end]) {
			end++
		}
		if end > i {
			b.WriteString(visibleBlank(string(runes[i:end])))
			i = end
			continue
		}
		r := runes[i]
		if unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar || strings.ContainsRune(blankRunes, r) {
			fmt.Fprintf(&b, "\\u%04x", r)
		} else {
			b.WriteRune(r)
		}
		i++
	}
	return b.String()
}

// blankRunes 是不算空白、但画出来什么都没有的字符：空的盲文和几个韩文填充字符。
const blankRunes = "\u2800\u115f\u1160\u3164\uffa0"

// visibleBlank 原样返回正常的缩进和空行，太大片的换成记号。
func visibleBlank(blank string) string {
	const maxLines, maxSpaces = 2, 16
	lines := strings.Count(blank, "\n")
	spaces := len(blank) - lines
	if lines <= maxLines && spaces <= maxSpaces {
		return blank
	}
	var marks []string
	if lines > maxLines {
		marks = append(marks, fmt.Sprintf("⏎×%d", lines))
	}
	if spaces > maxSpaces {
		marks = append(marks, fmt.Sprintf("␣×%d", spaces))
	}
	end := " "
	if lines > 0 {
		end = "\n"
	}
	return " " + strings.Join(marks, " ") + end
}

// wrapWithSetup 把 Agent 的启动命令包成「先 setup 再启动」。plainShell 时 argv 不用，跑完进交互式 shell。
func wrapWithSetup(su worktreeSetup, w *Workspace, ask bool, shellBin string, plainShell bool, argv []string) []string {
	askArg := "0"
	if ask {
		askArg = "1"
	}
	out := []string{"/bin/sh", "-c", worktreeSetupScript(plainShell), "_",
		shellBin, su.RepoRoot, w.Dir, w.Branch, w.BaseBranch, askArg, su.listing(), fmt.Sprint(len(su.Cmds))}
	for _, c := range su.Cmds {
		out = append(out, visibleCommand(c), c)
	}
	if !plainShell {
		out = append(out, argv...)
	}
	return out
}

// setupText 是侧栏上显示的 setup 进度，没有时为空。
func (w *Workspace) setupText(sp pty.SetupProgress) string {
	switch sp.Phase {
	case pty.SetupRunning:
		w.mu.Lock()
		defer w.mu.Unlock()
		text := fmt.Sprintf("setup (%d/%d)", max(sp.Step, 1), max(sp.Total, 1))
		if w.setup != nil && sp.Step >= 1 && sp.Step <= len(w.setup.Cmds) {
			text += ": " + shortenCmdLabel(visibleCommand(w.setup.Cmds[sp.Step-1]), 60)
		}
		return text
	case pty.SetupFailed:
		return "setup failed"
	}
	return ""
}

func (w *Workspace) setupSubject() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.setup == nil {
		return ""
	}
	return truncateOneLine(visibleCommand(strings.Join(w.setup.Cmds, "; ")), 160)
}

// setupProgress 返回终端里 setup 的进度。只有新建 Worktree 时启动的主终端才有；
// 失败以后用户在终端里动过手，就当作已经在处理了。
func (w *Workspace) setupProgress(t *WorkspaceTerminal) pty.SetupProgress {
	if w.Kind != WorkspaceKindWorktree || t.ID != MainTerminalID {
		return pty.SetupProgress{}
	}
	sp := t.PTY.Setup()
	if sp.Phase == pty.SetupAsking || sp.Phase == pty.SetupRunning {
		w.mu.Lock()
		has := w.setup != nil
		w.mu.Unlock()
		if !has { // 没有要跑的 setup，标记是终端里别的程序打印的
			return pty.SetupProgress{}
		}
	}
	if sp.Phase == pty.SetupFailed && t.PTY.LastInputAt().After(sp.At) {
		return pty.SetupProgress{}
	}
	return sp
}

// superviseLaunch 跟着启动脚本走：记住用户的同意，失败时通知，Agent 启动后把任务交给它。
func (m *WorkspaceManager) superviseLaunch(w *Workspace, ps *pty.Session) {
	w.mu.Lock()
	su := w.setup
	w.mu.Unlock()
	if su != nil {
		defer func() {
			w.mu.Lock()
			if w.setup == su {
				w.setup = nil
			}
			w.mu.Unlock()
		}()
		var last pty.SetupProgress
		approved := false
		for {
			if exited, _ := ps.Exited(); exited {
				return
			}
			running, sp := ps.AgentRunning(), ps.Setup()
			if sp.Approved && !approved {
				approved = true
				if err := m.approveCommands(su.RepoRoot, approvalSetup, su.Cmds); err != nil {
					log.Printf("workspace %s: 没能记住 setup 的确认: %v", w.ID, err)
				}
			}
			if sp.Phase != last.Phase || sp.Step != last.Step {
				last = sp
				m.PublishEvent(Event{
					Type: EventWorkspaceUpdated, WorkspaceID: w.ID, At: time.Now(),
					Data: map[string]any{"status_text": w.setupText(sp)},
				})
				switch sp.Phase {
				case pty.SetupAsking:
					w.mu.Lock()
					w.permissionSeq++
					w.setupSeq = w.permissionSeq
					w.mu.Unlock()
					_, _ = m.Notify(w.ID, "setup 等你确认", "这个仓库的 .hivetty.json 要先运行几条命令，在终端里回答 y 或 n")
				case pty.SetupFailed:
					m.notifySetupFailed(w, ps, su, sp)
					return
				}
			}
			if running {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	m.deliverPrompt(w, ps)
}

func (m *WorkspaceManager) notifySetupFailed(w *Workspace, ps *pty.Session, su *worktreeSetup, sp pty.SetupProgress) {
	cmd := ""
	if sp.Step >= 1 && sp.Step <= len(su.Cmds) {
		cmd = shortenCmdLabel(visibleCommand(su.Cmds[sp.Step-1]), 60)
	}
	body := fmt.Sprintf("`%s` 没有成功 (code=%d)，Agent 没有启动。处理好以后重启工作区", cmd, sp.Code)
	w.mu.Lock()
	if w.pending != nil {
		w.pending.Submit = false // 隔了一段时间才交出去，让用户看一眼再发
		body = fmt.Sprintf("`%s` 没有成功 (code=%d)，Agent 没有启动。处理好以后重启工作区，任务会填进输入框", cmd, sp.Code)
	}
	w.mu.Unlock()
	_, _ = m.Notify(w.ID, "Worktree setup 失败", body)
}

// deliverPrompt 等终端就绪（首次输出后连续静默）再把任务粘贴给 Agent。
func (m *WorkspaceManager) deliverPrompt(w *Workspace, ps *pty.Session) {
	w.mu.Lock()
	p := w.pending
	w.mu.Unlock()
	if p == nil {
		return
	}
	defer func() {
		w.mu.Lock()
		if w.pending == p {
			w.pending = nil
		}
		w.mu.Unlock()
	}()
	if !ps.WaitForReady(1500*time.Millisecond, 20*time.Second) {
		log.Printf("workspace %s: 等待终端就绪超时，放弃注入 prompt", w.ID)
		return
	}
	// 新目录里 agent 可能先弹出必须由用户回答的启动确认（Claude Code 的「是否信任此目录」，
	// 默认选中「No, exit」）。此时投递会被对话框吃掉，自动提交的回车还会直接选中默认项。
	// 等用户在 Mac 或手机上回答完，终端重新就绪后再投递。
	if waited, ok := waitStartupDialogGone(ps, startupDialogTimeout); !ok {
		log.Printf("workspace %s: 启动确认未处理，放弃注入 prompt", w.ID)
		return
	} else if waited {
		ps.WaitForReady(1500*time.Millisecond, 20*time.Second)
	}
	_ = writePastes(ps, p.Images, p.Text, p.Submit)
}
