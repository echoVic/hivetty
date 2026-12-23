package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/echoVic/hivetty/engine"
)

const (
	maxDiffFileBytes   = 200 << 10
	screenTextLines    = 200
	eventCoalesceEvery = 200 * time.Millisecond
)

type permissionKeySet struct {
	allow, deny []byte
}

// permissionKeys 是各 agent 权限确认提示的应答按键。只收录逐一实测过的 agent：
// 表里没有的 agent，手机上不显示「允许 / 拒绝」，只显示权限内容。
//
// claude：2026-11-30 用 Claude Code 2.1.332 实测（--permission-mode default）。提示形如
//
//	Do you want to proceed?
//	❯ 1. Yes
//	  2. Yes, and always allow access to … from this project
//	  3. Yes, and switch to auto mode
//	  4. No
//	Esc to cancel · Tab to amend
//
// 按 "1" 直接选中「Yes」，命令随即执行；按 Esc 取消本次请求，命令不执行，回到输入状态。
// 「No」的编号会随选项数量变化，所以拒绝用 Esc 而不用数字。
// Codex 没有收录：它的通知里不带工具名，daemon 不会为它生成权限请求。
var permissionKeys = map[string]permissionKeySet{
	"claude": {allow: []byte("1"), deny: []byte("\x1b")},
}

// backspace 发 DEL(0x7f)，与真实键盘的退格一致；ctrl-u 清掉当前输入行，
// 用来一次删掉用 ↑ 调出来的历史，不必逐字退格。
var plainKeyBytes = map[string]string{
	"enter": "\r", "esc": "\x1b", "up": "\x1b[A", "down": "\x1b[B", "ctrl-c": "\x03",
	"backspace": "\x7f", "ctrl-u": "\x15",
}

// EngineBackend 用 engine.WorkspaceManager 实现 Backend。
type EngineBackend struct {
	wm    *engine.WorkspaceManager
	gitMu sync.Mutex

	keyMu sync.Mutex
	keyAt map[string]time.Time // 手机上一次给各工作区按键的时间
}

func NewEngineBackend(wm *engine.WorkspaceManager) *EngineBackend {
	return &EngineBackend{wm: wm}
}

// truncateUTF8 把 s 裁到最多 max 字节且不切断字符。
func truncateUTF8(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut, true
}

// firstLine 取第一条非空行，超过 maxRunes 个字符时截断并加省略号。
func firstLine(s string, maxRunes int) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > maxRunes {
			return string(r[:maxRunes]) + "…"
		}
		return line
	}
	return ""
}

func agentKey(info engine.WorkspaceInfo) string {
	if a := strings.TrimSpace(info.DetectedAgent); a != "" {
		return strings.ToLower(a)
	}
	return strings.ToLower(strings.TrimSpace(info.Agent))
}

// workingAgent 返回正在干活的 agent。工作区的状态取自状态优先级最高的那个终端，
// 所以先看那个终端里探测到的 agent，再退回工作区级别的结果。
func workingAgent(info engine.WorkspaceInfo) string {
	for _, ti := range info.Terminals {
		if ti.AgentState == info.AgentState {
			if a := strings.TrimSpace(ti.DetectedAgent); a != "" {
				return strings.ToLower(a)
			}
			break
		}
	}
	return agentKey(info)
}

// agentLabel 把 agent 名换成给人看的名字。
func agentLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "shell") {
		return "终端"
	}
	if entry, ok := engine.LookupCatalogEntry(name); ok && entry.DisplayName != "" {
		return entry.DisplayName
	}
	return name
}

func (b *EngineBackend) summarize(ws *engine.Workspace) (WorkspaceSummary, engine.WorkspaceInfo, string, *engine.PermissionRequest) {
	info := ws.Info()
	lastMsg, perm := ws.AgentReply()
	last := firstLine(lastMsg, 120)
	if last == "" && info.LastNotify != nil {
		last = firstLine(info.LastNotify.Body, 120)
	}
	agent := workingAgent(info)
	return WorkspaceSummary{
		WID: info.ID, Name: info.Name, Repo: summaryRepo(info), Branch: info.Branch,
		Agent: agent, AgentLabel: agentLabel(agent),
		State: info.AgentState, StateDetail: info.StateReason.Detail, StateAt: info.StateReason.At,
		LastLine: last, DiffAdd: info.DiffAdd, DiffDel: info.DiffDel,
		ReviewState: info.ReviewState, Alive: info.Alive,
	}, info, lastMsg, perm
}

// summaryRepo 是手机上显示的仓库名；SSH 工作区显示主机。
func summaryRepo(info engine.WorkspaceInfo) string {
	if info.Kind == engine.WorkspaceKindSSH {
		return "SSH · " + info.SSHHost
	}
	if info.RepoRoot != "" {
		return filepath.Base(info.RepoRoot)
	}
	return filepath.Base(info.Dir)
}

func (b *EngineBackend) get(wid string) (*engine.Workspace, error) {
	ws, err := b.wm.Get(wid)
	if err != nil {
		return nil, ErrNotFound
	}
	return ws, nil
}

// liveMain 返回工作区，并确认主终端还活着。
func (b *EngineBackend) liveMain(wid string) (*engine.Workspace, error) {
	ws, err := b.get(wid)
	if err != nil {
		return nil, err
	}
	term, err := ws.Terminal("")
	if err != nil {
		return nil, ErrTerminalExited
	}
	if exited, _ := term.PTY.Exited(); exited {
		return nil, ErrTerminalExited
	}
	return ws, nil
}

func (b *EngineBackend) List() []WorkspaceSummary {
	all := b.wm.List()
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	out := make([]WorkspaceSummary, 0, len(all))
	for _, ws := range all {
		sum, _, _, _ := b.summarize(ws)
		out = append(out, sum)
	}
	return out
}

func (b *EngineBackend) Detail(wid string) (WorkspaceDetail, error) {
	ws, err := b.get(wid)
	if err != nil {
		return WorkspaceDetail{}, err
	}
	sum, info, lastMsg, perm := b.summarize(ws)
	text, err := b.wm.ScreenText(wid, "", screenTextLines)
	if err != nil {
		return WorkspaceDetail{}, err
	}
	d := WorkspaceDetail{WorkspaceSummary: sum, LastMessage: lastMsg, ScreenText: text}
	if perm != nil {
		_, can := permissionKeys[agentKey(info)]
		can = can || perm.Tool == engine.SetupTool
		d.Permission = &PermissionView{Seq: perm.Seq, Tool: perm.Tool, Input: perm.Input, CanDecide: can}
	}
	return d, nil
}

type repoEntry struct {
	RepoOption
	path string
}

func repoID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:6])
}

// repoEntries 列出手机上可选的仓库：daemon 的默认目录，加上现有工作区用过的仓库。
func (b *EngineBackend) repoEntries() []repoEntry {
	seen := map[string]bool{}
	var out []repoEntry
	add := func(p string, localDir bool) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		// 同一个目录经符号链接可以有多种写法（macOS 的 /tmp 与 /private/tmp），按解析后的真实路径去重。
		key := p
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			key = resolved
		}
		if seen[key] {
			return
		}
		seen[key] = true
		isGit := false
		if !localDir || probeGit(p) {
			_, isGit = engine.DetectMainGitRoot(p)
		}
		out = append(out, repoEntry{RepoOption: RepoOption{ID: repoID(key), Name: filepath.Base(p), Git: isGit}, path: p})
	}
	add(b.wm.Orchestrator().RepoDir(), false)
	for _, ws := range b.wm.List() {
		if ws.RepoRoot != "" {
			add(ws.RepoRoot, false)
		}
		if ws.Kind == engine.WorkspaceKindLocal {
			add(ws.Dir, true)
		}
	}
	return out
}

func (b *EngineBackend) Options() Options {
	opts := Options{Agents: []AgentOption{}, Repos: []RepoOption{}}
	for _, a := range b.wm.Agents() {
		if !a.Available {
			continue
		}
		label := a.DisplayName
		if label == "" {
			label = a.Name
		}
		opts.Agents = append(opts.Agents, AgentOption{Name: a.Name, Label: label})
	}
	for _, r := range b.repoEntries() {
		opts.Repos = append(opts.Repos, r.RepoOption)
	}
	return opts
}

// ListFolders 列出家目录下的一个文件夹（fs.list）。
func (b *EngineBackend) ListFolders(path string) (FolderList, error) {
	return listFolders(path)
}

func (b *EngineBackend) Create(req CreateRequest, images []string) (WorkspaceSummary, error) {
	var dir string
	var isGit bool
	if req.Dir != "" {
		clean, err := checkDir(req.Dir)
		if err != nil {
			return WorkspaceSummary{}, err
		}
		dir = clean
		if req.Worktree && probeGit(clean) {
			// 已有 worktree 也从主仓库创建独立分支，避免复用所选 worktree。
			if root, ok := engine.DetectMainGitRoot(clean); ok {
				dir, isGit = root, true
			}
		}
	} else {
		var repo *repoEntry
		for _, r := range b.repoEntries() {
			if r.ID == req.RepoID {
				r := r
				repo = &r
				break
			}
		}
		if repo == nil {
			return WorkspaceSummary{}, fmt.Errorf("%w: 未知仓库", ErrBadParams)
		}
		dir, isGit = repo.path, repo.Git
	}
	known := false
	for _, a := range b.wm.Agents() {
		if a.Name == req.Agent && a.Available {
			known = true
		}
	}
	if !known {
		return WorkspaceSummary{}, fmt.Errorf("%w: 未知 agent", ErrBadParams)
	}
	kind := engine.WorkspaceKindLocal
	if req.Worktree && isGit {
		kind = engine.WorkspaceKindWorktree
	}
	ws, err := b.wm.Create(engine.CreateWorkspaceRequest{
		Name: firstLine(req.Prompt, 40), Agent: req.Agent, Kind: kind, Dir: dir, DirIsLiteral: true,
		// 远程派任务没有人在终端前按回车，所以预填后直接提交。
		Prompt: req.Prompt, SubmitPrompt: true, PromptImages: images,
	})
	if err != nil {
		return WorkspaceSummary{}, err
	}
	sum, _, _, _ := b.summarize(ws)
	return sum, nil
}

func (b *EngineBackend) SendText(wid, text string, images []string) error {
	if _, err := b.liveMain(wid); err != nil {
		return err
	}
	if err := b.notAnswering(wid); err != nil {
		return err
	}
	return b.wm.Input(wid, "", engine.InputRequest{Data: text, Paste: true, Submit: true, Images: images, Force: true})
}

// notAnswering 在主终端等人确认、而用户还没在手机上按过键时返回错误：这时发一段话再回车，等于替用户点头。
// 按过键的说明用户正对着那个确认框操作（比如选了「自己输入」），接下来的文字就是写给它的。
func (b *EngineBackend) notAnswering(wid string) error {
	reason, since, blocked := b.wm.InputBlock(wid)
	if !blocked {
		return nil
	}
	b.keyMu.Lock()
	defer b.keyMu.Unlock()
	if b.keyAt[wid].After(since) && reason.Source != "setup" {
		return nil
	}
	return &engine.TerminalBusyError{Reason: reason}
}

func (b *EngineBackend) noteKey(wid string) {
	b.keyMu.Lock()
	defer b.keyMu.Unlock()
	if b.keyAt == nil {
		b.keyAt = map[string]time.Time{}
	}
	b.keyAt[wid] = time.Now()
}

func (b *EngineBackend) SendKey(wid, key string, permissionSeq uint64) error {
	ws, err := b.liveMain(wid)
	if err != nil {
		return err
	}
	if key == "allow" || key == "deny" {
		if _, perm := ws.AgentReply(); perm != nil && perm.Tool == engine.SetupTool {
			err := b.wm.AnswerSetup(wid, permissionSeq, key == "allow")
			if errors.Is(err, engine.ErrPermissionStale) {
				return ErrStale
			}
			return err
		}
		set, ok := permissionKeys[agentKey(ws.Info())]
		if !ok {
			return fmt.Errorf("%w: 这个 agent 不支持在手机上直接应答", ErrBadParams)
		}
		keys := set.allow
		if key == "deny" {
			keys = set.deny
		}
		if err := b.wm.SendPermissionKeys(wid, permissionSeq, keys); err != nil {
			if errors.Is(err, engine.ErrPermissionStale) {
				return ErrStale
			}
			return err
		}
		return nil
	}
	data, ok := plainKeyBytes[key]
	if !ok {
		if len(key) != 1 || key[0] < '1' || key[0] > '9' {
			return fmt.Errorf("%w: 不支持的按键", ErrBadParams)
		}
		data = key
	}
	if err := b.wm.Input(wid, "", engine.InputRequest{Data: data, Force: true}); err != nil {
		return err
	}
	b.noteKey(wid)
	return nil
}

func (b *EngineBackend) Diff(wid string) (DiffView, error) {
	ws, err := b.get(wid)
	if err != nil {
		return DiffView{}, err
	}
	if ws.RequireLocal() != nil {
		return b.sshDiff(ws), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	target := inspectGitTarget(ctx, ws)
	var res engine.DiffResult
	if target != nil {
		res, err = engine.CollectDiffAgainst(target.root, target.Branch, target.Base)
	} else {
		res, err = b.wm.Diff(wid)
	}
	if err != nil {
		return DiffView{}, err
	}
	view := newDiffView(res)
	if target != nil {
		view.Git = &target.GitView
	}
	return view, nil
}

func newDiffView(res engine.DiffResult) DiffView {
	view := DiffView{Files: make([]DiffFileView, 0, len(res.Files)), Add: res.Add, Del: res.Del, Err: res.Err}
	for _, f := range res.Files {
		text, cut := truncateUTF8(f.Content, maxDiffFileBytes)
		view.Files = append(view.Files, DiffFileView{Path: f.Path, Add: f.Add, Del: f.Del, Text: text, Truncated: cut})
	}
	return view
}

func (b *EngineBackend) Review(wid, verdict, note string) error {
	if _, err := b.get(wid); err != nil {
		return err
	}
	if verdict == "rejected" {
		// 先确认能把意见送达，再改评审状态：终端已退出时不留下一个 agent 永远收不到的「已打回」。
		if _, err := b.liveMain(wid); err != nil {
			return err
		}
		if reason, _, blocked := b.wm.InputBlock(wid); blocked {
			return &engine.TerminalBusyError{Reason: reason}
		}
	}
	if _, err := b.wm.SetReview(wid, verdict, note); err != nil {
		return err
	}
	if verdict == "rejected" {
		if _, err := b.wm.SendBack(wid, nil, note, true); err != nil {
			return err
		}
	}
	return nil
}

// Subscribe 把 daemon 事件翻译成三种协议事件，并把同一工作区的连续变化合并成每 200ms 一条，
// 每条都携带当时最新的完整摘要。
func (b *EngineBackend) Subscribe() (<-chan Event, func()) {
	src, unsub := b.wm.SubscribeEvents()
	out := make(chan Event, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		tick := time.NewTicker(eventCoalesceEvery)
		defer tick.Stop()
		pending := map[string]bool{}
		var order []string
		emit := func(ev Event) bool {
			select {
			case out <- ev:
				return true
			case <-done:
				return false
			}
		}
		summary := func(wid string) (WorkspaceSummary, bool) {
			ws, err := b.wm.Get(wid)
			if err != nil {
				return WorkspaceSummary{}, false
			}
			sum, _, _, _ := b.summarize(ws)
			return sum, true
		}
		for {
			select {
			case <-done:
				return
			case ev, ok := <-src:
				if !ok {
					return
				}
				switch {
				case ev.WorkspaceID == "":
				case ev.Type == engine.EventWorkspaceArchived:
					delete(pending, ev.WorkspaceID)
					if !emit(Event{Type: "workspace.removed", Data: map[string]string{"wid": ev.WorkspaceID}}) {
						return
					}
				case ev.Type == engine.EventWorkspaceCreated:
					if sum, ok := summary(ev.WorkspaceID); ok && !emit(Event{Type: "workspace.added", Data: sum}) {
						return
					}
				case !pending[ev.WorkspaceID]:
					pending[ev.WorkspaceID] = true
					order = append(order, ev.WorkspaceID)
				}
			case <-tick.C:
				for _, wid := range order {
					if !pending[wid] {
						continue
					}
					if sum, ok := summary(wid); ok && !emit(Event{Type: "workspace.changed", Data: sum}) {
						return
					}
				}
				pending, order = map[string]bool{}, nil
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			close(done)
			unsub()
		})
	}
}

// Notifications 实现 Backend：把 engine 里标了「推到手机」的工作区通知转出来。
// 手机来不及收时丢弃最旧以外的新通知不合适，这里直接丢新的：通道有 64 条的余量，推送本身也有限速。
func (b *EngineBackend) Notifications() (<-chan Notification, func()) {
	src, unsub := b.wm.SubscribeEvents()
	out := make(chan Notification, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case ev, ok := <-src:
				if !ok {
					return
				}
				if ev.Type != engine.EventNotification || ev.Data["push"] != true {
					continue
				}
				ws, err := b.wm.Get(ev.WorkspaceID)
				if err != nil {
					continue
				}
				sum, _, _, _ := b.summarize(ws)
				text, _ := ev.Data["body"].(string)
				if text == "" {
					text, _ = ev.Data["title"].(string)
				}
				select {
				case out <- Notification{WID: sum.WID, Name: sum.Name, AgentLabel: sum.AgentLabel, State: sum.State, Text: text, At: ev.At}:
				default:
				}
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			close(done)
			unsub()
		})
	}
}
