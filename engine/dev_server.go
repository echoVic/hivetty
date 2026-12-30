package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ── 一键启动开发服务器 ──
//
// 启动命令按顺序来自三处：用户自己给这个仓库填的、.hivetty.json 里的 "run"、从 package.json 认出来的。
// 仓库带来的命令和 setup 一样，头一次运行前要用户点头；认出来的只当作填表时的建议，不会直接运行。

const (
	// TerminalRoleDev 是跑着开发服务器的终端。重启电脑后它变回普通 shell，不会自己把命令再跑一遍。
	TerminalRoleDev = "dev"
	approvalDev     = "dev"

	DevSourceUser     = "user"     // 用户自己填的
	DevSourceRepo     = "repo"     // .hivetty.json 里的 run
	DevSourceDetected = "detected" // 认出来的，要用户确认后才算数
)

// DevCommand 是一条能启动开发服务器的命令。
type DevCommand struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"` // .hivetty.json 里起的名字
	Command  string `json:"command"`
	Shown    string `json:"shown"` // 给人看的样子，看不见的字符写成 \u
	Source   string `json:"source"`
	Approved bool   `json:"approved"` // 可以直接运行，不用再问
}

// DevServer 是一个工作区能怎么启动开发服务器。Commands 的第一条是点 ▶ 时用的。
type DevServer struct {
	Commands []DevCommand `json:"commands"`
	Preview  bool         `json:"preview"` // 启动后打开网页预览
}

var (
	// ErrDevNeedsApproval 表示命令来自仓库，用户还没同意过。
	ErrDevNeedsApproval = errors.New("这条启动命令来自仓库，确认后才能运行")
	errNoDevCommand     = errors.New("还没有设置启动命令")
)

// devDir 返回启动命令在哪个目录运行，以及它属于哪个仓库。
func (s *Workspace) devDir() (dir, repoRoot string) {
	if s.Kind == WorkspaceKindWorktree {
		if s.RepoRoot != "" {
			return s.Dir, s.RepoRoot
		}
		root, _ := DetectMainGitRoot(s.Dir)
		return s.Dir, root
	}
	dir, _ = DetectGitRoot(s.EffectiveDir())
	root, _ := DetectMainGitRoot(dir)
	return dir, root
}

// DevServer 列出工作区的启动命令。
func (m *WorkspaceManager) DevServer(wid string) (DevServer, error) {
	s, err := m.Get(wid)
	if err != nil {
		return DevServer{}, err
	}
	if err := s.RequireLocal(); err != nil {
		return DevServer{}, err
	}
	dir, repoRoot := s.devDir()
	saved := m.repoSettings(repoRoot)
	out := DevServer{Commands: []DevCommand{}, Preview: !saved.NoPreview}
	if saved.Dev != "" {
		out.Commands = append(out.Commands, DevCommand{ID: DevSourceUser, Command: saved.Dev, Source: DevSourceUser, Approved: true})
	}
	repo, err := loadRepoDevCommands(dir, repoRoot)
	if err != nil {
		return DevServer{}, err
	}
	for _, c := range repo {
		c.Approved = slices.Contains(saved.Approved, commandsHash(approvalDev, []string{c.Command}))
		out.Commands = append(out.Commands, c)
	}
	if len(out.Commands) == 0 {
		if cmd := detectDevCommand(dir); cmd != "" {
			out.Commands = append(out.Commands, DevCommand{ID: DevSourceDetected, Command: cmd, Source: DevSourceDetected})
		}
	}
	for i := range out.Commands {
		out.Commands[i].Shown = visibleCommand(out.Commands[i].Command)
	}
	return out, nil
}

// SetDevServer 改用户自己的启动命令和「启动后打开网页预览」，nil 表示不改。命令填空就是不要自己的了。
func (m *WorkspaceManager) SetDevServer(wid string, command *string, preview *bool) error {
	s, err := m.Get(wid)
	if err != nil {
		return err
	}
	if err := s.RequireLocal(); err != nil {
		return err
	}
	_, repoRoot := s.devDir()
	return m.updateRepoSettings(repoRoot, func(r *repoSettings) {
		if command != nil {
			r.Dev = strings.TrimSpace(*command)
		}
		if preview != nil {
			r.NoPreview = !*preview
		}
	})
}

// StartDevServer 在一个新终端里运行启动命令，id 为空时用第一条。已经在跑就返回那个终端。
// approve 是用户刚看过并同意的命令原文，和现在要跑的不一样就不算数。
func (m *WorkspaceManager) StartDevServer(wid, id, approve string) (*WorkspaceTerminal, error) {
	m.devMu.Lock()
	defer m.devMu.Unlock()
	info, err := m.DevServer(wid)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(info.Commands, func(c DevCommand) bool { return id == "" || c.ID == id })
	if i < 0 || info.Commands[i].Source == DevSourceDetected {
		return nil, errNoDevCommand
	}
	cmd := info.Commands[i]
	s, err := m.Get(wid)
	if err != nil {
		return nil, err
	}
	dir, repoRoot := s.devDir()
	if !cmd.Approved {
		if approve != cmd.Command {
			return nil, ErrDevNeedsApproval
		}
		if err := m.approveCommands(repoRoot, approvalDev, []string{cmd.Command}); err != nil {
			return nil, fmt.Errorf("没能记住这次确认: %w", err)
		}
	}
	for _, t := range s.Terminals() {
		if t.Role != TerminalRoleDev || t.DevID != cmd.ID {
			continue
		}
		if exited, _ := t.PTY.Exited(); !exited {
			return t, nil
		}
		_ = m.CloseTerminal(wid, t.ID) // 上次的已经退出，换成新的
	}
	title := cmd.Name
	if title == "" {
		title = shortenCmdLabel(cmd.Shown, 24)
	}
	return m.spawnTerminal(wid, TerminalRoleDev, title, dir, "", devShellArgv(cmd.Command), cmd.ID, "")
}

// devShellArgv 用用户自己的 shell 运行命令，nvm、pnpm 这类写在 .zshrc 里的东西才找得到。
func devShellArgv(command string) []string {
	sh := DefaultShell()
	switch filepath.Base(sh) {
	case "zsh", "bash", "fish":
		return []string{sh, "-l", "-i", "-c", command}
	}
	return []string{sh, "-c", command}
}

// loadRepoDevCommands 读 .hivetty.json（跟着分支走）和仓库主目录里的 .hivetty.local.json，后者排在前面。
func loadRepoDevCommands(dir, repoRoot string) ([]DevCommand, error) {
	var out []DevCommand
	seen := map[string]bool{}
	for _, path := range []string{filepath.Join(repoRoot, ".hivetty.local.json"), filepath.Join(dir, ".hivetty.json")} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取 %s: %w", filepath.Base(path), err)
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		cmds, err := parseDevCommands(raw)
		if err != nil {
			return nil, fmt.Errorf("解析 %s: %w", filepath.Base(path), err)
		}
		for _, c := range cmds {
			if !seen[c.ID] {
				seen[c.ID] = true
				out = append(out, c)
			}
		}
	}
	return out, nil
}

// parseDevCommands 读出 "run"：一条命令写成字符串，多条写成 {"名字": "命令"}，按写的顺序排。
func parseDevCommands(raw []byte) ([]DevCommand, error) {
	var env struct {
		Run json.RawMessage `json:"run"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	run := bytes.TrimSpace(env.Run)
	if len(run) == 0 || bytes.Equal(run, []byte("null")) {
		return nil, nil
	}
	repoCommand := func(name, command string) DevCommand {
		return DevCommand{ID: DevSourceRepo + ":" + name, Name: name, Command: strings.TrimSpace(command), Source: DevSourceRepo}
	}
	var one string
	if json.Unmarshal(run, &one) == nil {
		if strings.TrimSpace(one) == "" {
			return nil, nil
		}
		return []DevCommand{repoCommand("", one)}, nil
	}
	errShape := errors.New(`"run" 要写成 "命令" 或 {"名字": "命令"}`)
	dec := json.NewDecoder(bytes.NewReader(run))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errShape
	}
	var out []DevCommand
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, errShape
		}
		var command string
		if err := dec.Decode(&command); err != nil {
			return nil, errShape
		}
		if name, _ := key.(string); strings.TrimSpace(command) != "" {
			out = append(out, repoCommand(strings.TrimSpace(name), command))
		}
	}
	return out, nil
}

// detectDevCommand 猜一条启动命令，猜不出来返回空。
func detectDevCommand(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Scripts        map[string]string `json:"scripts"`
		PackageManager string            `json:"packageManager"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return ""
	}
	manager := "npm"
	if name, _, _ := strings.Cut(pkg.PackageManager, "@"); slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, name) {
		manager = name
	} else {
		for _, lock := range [][2]string{{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"bun.lock", "bun"}, {"bun.lockb", "bun"}} {
			if _, err := os.Stat(filepath.Join(dir, lock[0])); err == nil {
				manager = lock[1]
				break
			}
		}
	}
	for _, script := range []string{"dev", "start", "serve"} {
		if strings.TrimSpace(pkg.Scripts[script]) != "" {
			return manager + " run " + script
		}
	}
	return ""
}

var devURLPattern = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1?\]):(\d{2,5})(?:/[^\s"'<>)\]]*)?`)

// devURLFromOutput 从开发服务器打印的内容里找出它的网址，只认 ports 里真的在监听的端口。
func devURLFromOutput(out string, ports []int) string {
	for _, m := range devURLPattern.FindAllStringSubmatch(out, -1) {
		if port, _ := strconv.Atoi(m[1]); slices.Contains(ports, port) {
			for _, wildcard := range []string{"://0.0.0.0:", "://[::]:"} {
				m[0] = strings.Replace(m[0], wildcard, "://localhost:", 1)
			}
			return strings.TrimRight(m[0], ".,;")
		}
	}
	return ""
}

// updateDevURL 在端口开始监听后记下网址。先等它自己打印出来，过一轮还没有就按端口拼一个。调用方持有 s.mu。
func (t *WorkspaceTerminal) updateDevURL(ports []int, now time.Time) {
	if t.Role != TerminalRoleDev {
		return
	}
	if len(ports) == 0 {
		t.devURL, t.devPortAt = "", time.Time{}
		return
	}
	if t.devURL != "" {
		return
	}
	if t.devURL = devURLFromOutput(stripANSI(t.PTY.Tail(64*1024)), ports); t.devURL != "" {
		return
	}
	if t.devPortAt.IsZero() {
		t.devPortAt = now
		return
	}
	t.devURL = "http://localhost:" + strconv.Itoa(ports[0])
}
