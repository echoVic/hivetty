package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HealthInfo 是 daemon /healthz 返回的信息。
type HealthInfo struct {
	OK   bool   `json:"ok"`
	Repo string `json:"repo"`
	Git  bool   `json:"git"`
	// Version 是 daemon 的版本号；旧版 daemon 不返回，为空。
	Version string `json:"version,omitempty"`
	// Handoff 是 daemon 支持的升级交接格式版本，0 表示不支持不中断会话的升级。
	Handoff int `json:"handoff,omitempty"`
	// PID 是 daemon 的进程号，升级交接前后不变。
	PID int `json:"pid,omitempty"`
	// ExeChanged 表示 daemon 启动之后磁盘上的程序文件被换掉了（应用更新或重新构建），
	// 即使版本号相同也需要升级。
	ExeChanged bool `json:"exe_changed,omitempty"`
	// OwnCopy 表示 daemon 从自己的副本运行，应用的包被换掉不影响它。不是的话（0.7.0 及更早），
	// 应用更新后它启动的终端在受保护目录里会出权限问题。
	OwnCopy bool `json:"own_copy,omitempty"`
	// Exe 是 daemon 运行的程序路径。0.5.0 及更早的 daemon 不报，也不认升级请求里的目标程序。
	Exe string `json:"exe,omitempty"`
}

// StateReason 解释一次 agent_state 判定的依据。
type StateReason struct {
	Source string `json:"source"`
	Rule   string `json:"rule,omitempty"`
	Detail string `json:"detail"`
	// Subject 是在等用户对什么点头，比如要运行的命令。
	Subject string    `json:"subject,omitempty"`
	At      time.Time `json:"at"`
}

// DirEntry 描述工作区里一个活跃目录的 Git 分支与脏状态。
type DirEntry struct {
	Cwd    string `json:"cwd"`
	Branch string `json:"branch,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
}

// ProgramStatus 是程序通过 OSC 7501 上报的结构化状态。
type ProgramStatus struct {
	ID        string    `json:"id,omitempty"`
	State     string    `json:"state"`
	Kind      string    `json:"kind,omitempty"`
	Progress  *int      `json:"progress,omitempty"`
	App       string    `json:"app,omitempty"`
	Title     string    `json:"title,omitempty"`
	Message   string    `json:"message,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WorkspaceTerminal 是工作区内一个 PTY 终端。
type WorkspaceTerminal struct {
	ID             string          `json:"id"`
	Role           string          `json:"role"`
	Title          string          `json:"title"`
	Cwd            string          `json:"cwd,omitempty"`
	Branch         string          `json:"branch,omitempty"`
	Dirty          bool            `json:"dirty,omitempty"`
	LiveTitle      string          `json:"live_title,omitempty"`
	Alive          bool            `json:"alive"`
	ExitCode       int             `json:"exit_code"`
	Gen            int             `json:"gen"`
	Cols           int             `json:"cols"`
	Rows           int             `json:"rows"`
	AgentState     string          `json:"agent_state"`
	ActiveCmd      string          `json:"active_cmd,omitempty"`
	DetectedAgent  string          `json:"detected_agent,omitempty"`
	StateReason    StateReason     `json:"state_reason"`
	StatusKind     string          `json:"status_kind,omitempty"`
	StatusProgress *int            `json:"status_progress,omitempty"`
	SubTasks       []ProgramStatus `json:"sub_tasks,omitempty"`
	AgentSessionID string          `json:"agent_session_id,omitempty"`
	ResumeAgent    string          `json:"resume_agent,omitempty"`
	Resumed        bool            `json:"resumed,omitempty"`
	DevID          string          `json:"dev_id,omitempty"` // 仅 dev 终端：跑的是哪条启动命令
	URL            string          `json:"url,omitempty"`    // 仅 dev 终端：开发服务器的网址，还没启动好时为空
}

// WorkspaceNotification 描述工作区的一条最近通知。
type WorkspaceNotification struct {
	Title string    `json:"title,omitempty"`
	Body  string    `json:"body"`
	At    time.Time `json:"at"`
}

// Workspace 是工作区的客户端视图。
type Workspace struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Branch         string                 `json:"branch"`
	BaseBranch     string                 `json:"base_branch,omitempty"`
	RepoRoot       string                 `json:"repo_root,omitempty"`
	Dirty          bool                   `json:"dirty,omitempty"`
	DiffAdd        int                    `json:"diff_add,omitempty"`
	DiffDel        int                    `json:"diff_del,omitempty"`
	DiffFiles      int                    `json:"diff_files,omitempty"`
	Ahead          int                    `json:"ahead,omitempty"`  // 仅 worktree：比 BaseBranch 多几个提交
	Behind         int                    `json:"behind,omitempty"` // 仅 worktree：比 BaseBranch 少几个提交
	Dir            string                 `json:"dir"`
	SSHHost        string                 `json:"ssh_host,omitempty"`
	RemoteDir      string                 `json:"remote_dir,omitempty"`
	KeepRemote     bool                   `json:"keep_remote,omitempty"`
	Cwd            string                 `json:"cwd,omitempty"`
	DirEntries     []DirEntry             `json:"dir_entries,omitempty"`
	Ports          []int                  `json:"ports,omitempty"`
	StatusText     string                 `json:"status_text,omitempty"`
	UnreadCount    int                    `json:"unread_count,omitempty"`
	LastNotify     *WorkspaceNotification `json:"last_notify,omitempty"`
	Agent          string                 `json:"agent"`
	Alive          bool                   `json:"alive"`
	ExitCode       int                    `json:"exit_code"`
	Kind           string                 `json:"kind"`
	Epoch          int                    `json:"epoch"`
	AgentState     string                 `json:"agent_state"`
	ActiveCmd      string                 `json:"active_cmd,omitempty"`
	DetectedAgent  string                 `json:"detected_agent,omitempty"`
	StateReason    StateReason            `json:"state_reason"`
	StatusKind     string                 `json:"status_kind,omitempty"`
	StatusProgress *int                   `json:"status_progress,omitempty"`
	SubTasks       []ProgramStatus        `json:"sub_tasks,omitempty"`
	AgentSessionID string                 `json:"agent_session_id,omitempty"`
	ResumeAgent    string                 `json:"resume_agent,omitempty"`
	Resumed        bool                   `json:"resumed,omitempty"`
	ReviewState    string                 `json:"review_state"`
	ReviewNote     string                 `json:"review_note"`
	ReviewLoop     *ReviewLoop            `json:"review_loop,omitempty"` // 审查循环，可能已经结束
	Terminals      []WorkspaceTerminal    `json:"terminals"`
	CreatedAt      time.Time              `json:"created_at"`
}

// CreateWorkspaceRequest 是创建工作区的请求体。
type CreateWorkspaceRequest struct {
	Name            string `json:"name,omitempty"`
	Agent           string `json:"agent"`
	Branch          string `json:"branch,omitempty"`
	BaseBranch      string `json:"base_branch,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Dir             string `json:"dir,omitempty"`
	ResumeSessionID string `json:"resume_session_id,omitempty"`
	ResumeAgent     string `json:"resume_agent,omitempty"`
	SSHHost         string `json:"ssh_host,omitempty"`
	RemoteDir       string `json:"remote_dir,omitempty"`
	RemoteWorktree  bool   `json:"remote_worktree,omitempty"`
	KeepRemote      bool   `json:"keep_remote,omitempty"`
}

// PRStatus 描述工作区分支关联的 Pull Request 状态。
type PRStatus struct {
	Number         int    `json:"number"`
	URL            string `json:"url"`
	State          string `json:"state"`
	IsDraft        bool   `json:"is_draft,omitempty"`
	Title          string `json:"title,omitempty"`
	ReviewDecision string `json:"review_decision,omitempty"`
}

// SendBackComment 是评审时挂在 diff 某行上的批注。
type SendBackComment struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Side    string `json:"side,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Body    string `json:"body"`
}

// SendBackRequest 是把批注/打回理由回传进活终端的请求体。
type SendBackRequest struct {
	Comments []SendBackComment `json:"comments"`
	Note     string            `json:"note,omitempty"`
	Submit   bool              `json:"submit"`
}

// TerminalBusyError 表示终端正在等人确认（或 Agent 还没启动），内容没有发出去。
type TerminalBusyError struct{ Message string }

func (e *TerminalBusyError) Error() string { return e.Message }

// DirtyWorktreeError 表示归档 worktree 时存在未提交改动。
type DirtyWorktreeError struct {
	Message string
	Files   []string
}

func (e *DirtyWorktreeError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "worktree 有未提交改动: " + strings.Join(e.Files, ", ")
}

type apiErrorBody struct {
	Error   string   `json:"error"`
	Message string   `json:"message"`
	Files   []string `json:"files,omitempty"`
}

func parseAPIError(status int, body []byte) error {
	var ae apiErrorBody
	if json.Unmarshal(body, &ae) == nil && (ae.Message != "" || ae.Error != "") {
		if ae.Error == "dirty_worktree" {
			return &DirtyWorktreeError{Message: ae.Message, Files: ae.Files}
		}
		if ae.Error == "branch_moved" {
			return ErrBranchMoved
		}
		if ae.Error == "needs_approval" {
			return ErrDevNeedsApproval
		}
		if ae.Error == "terminal_busy" {
			return &TerminalBusyError{Message: ae.Message}
		}
		if ae.Message != "" {
			return fmt.Errorf("%s", ae.Message)
		}
		return fmt.Errorf("%s", ae.Error)
	}
	return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(body)))
}

// HealthInfo 检查 daemon 并返回 repo 与是否为 git 仓库。
func (c *Client) HealthInfo() (HealthInfo, error) {
	var h HealthInfo
	err := c.getJSON("/healthz", &h)
	return h, err
}

// UpgradeDaemon 让 daemon 原地换成 exe 这个程序（空表示 daemon 自己启动时的那一份），终端里的进程不重启。
// 旧 daemon 不认 exe，总是换成自己启动时的那一份。
// 成功时 daemon 进程被替换，这次请求的连接会断开，所以连接中断不算失败；
// 调用方之后用 HealthInfo 确认版本。daemon 明确拒绝时返回它给的原因。
func (c *Client) UpgradeDaemon(exe string) error {
	body, err := json.Marshal(map[string]string{"exe": exe})
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Post(c.Base+"/api/v1/daemon/upgrade", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s", strings.TrimSpace(string(b)))
	}
	return nil
}

// Agents 获取已注册 agent 列表。
func (c *Client) Agents() ([]Agent, error) {
	var out []Agent
	err := c.getJSON("/api/v1/agents", &out)
	return out, err
}

// RescanAgents 触发 daemon 重新扫描本机已安装的主流 CLI agent。
func (c *Client) RescanAgents() ([]Agent, error) {
	var out []Agent
	err := c.doJSON(http.MethodPost, "/api/v1/agents/rescan", nil, &out)
	return out, err
}

// ListWorkspaces 返回全部工作区。
func (c *Client) ListWorkspaces() ([]Workspace, error) {
	var out []Workspace
	err := c.getJSON("/api/v1/workspaces", &out)
	return out, err
}

// GetWorkspace 返回单个工作区。
func (c *Client) GetWorkspace(wid string) (Workspace, error) {
	var ws Workspace
	err := c.getJSON("/api/v1/workspaces/"+wid, &ws)
	return ws, err
}

// CreateWorkspace 创建工作区并启动主终端。
func (c *Client) CreateWorkspace(req CreateWorkspaceRequest) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces", req, &ws)
	return ws, err
}

// TerminalRoleDev 是跑着开发服务器的终端。
const TerminalRoleDev = "dev"

// DevCommand 是一条能启动开发服务器的命令，字段含义见 engine.DevCommand。
type DevCommand struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Command  string `json:"command"`
	Shown    string `json:"shown"`
	Source   string `json:"source"` // user | repo | detected
	Approved bool   `json:"approved"`
}

// DevServer 是一个工作区能怎么启动开发服务器，第一条是点 ▶ 时用的。
type DevServer struct {
	Commands []DevCommand `json:"commands"`
	Preview  bool         `json:"preview"`
}

// ErrDevNeedsApproval 表示命令来自仓库，用户还没同意过。
var ErrDevNeedsApproval = errors.New("这条启动命令来自仓库，确认后才能运行")

// DevServer 查工作区的启动命令。
func (c *Client) DevServer(wid string) (DevServer, error) {
	var d DevServer
	err := c.doJSON(http.MethodGet, "/api/v1/workspaces/"+wid+"/dev-server", nil, &d)
	return d, err
}

// SetDevServer 改用户自己的启动命令和「启动后打开网页预览」，nil 表示不改。
func (c *Client) SetDevServer(wid string, command *string, preview *bool) (DevServer, error) {
	body := map[string]any{}
	if command != nil {
		body["command"] = *command
	}
	if preview != nil {
		body["preview"] = *preview
	}
	var d DevServer
	err := c.doJSON(http.MethodPut, "/api/v1/workspaces/"+wid+"/dev-server", body, &d)
	return d, err
}

// StartDevServer 运行启动命令，返回跑着它的终端。approve 是用户刚看过并同意的命令原文，不需要确认时留空。
func (c *Client) StartDevServer(wid, id, approve string) (string, error) {
	var out struct {
		TerminalID string `json:"terminal_id"`
	}
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/dev-server", map[string]string{"id": id, "approve": approve}, &out)
	return out.TerminalID, err
}

// archiveTimeout 要够删掉一个装满依赖的目录。
const archiveTimeout = 3 * time.Minute

func (c *Client) withTimeout(d time.Duration) *Client {
	long := *c
	long.HTTP = &http.Client{Transport: c.HTTP.Transport, Timeout: d}
	return &long
}

// ArchiveWorkspace 归档/关闭工作区。worktree 有未提交改动时返回 *DirtyWorktreeError。
func (c *Client) ArchiveWorkspace(wid string) error {
	return c.withTimeout(archiveTimeout).doJSON(http.MethodDelete, "/api/v1/workspaces/"+wid, nil, nil)
}

// ArchivePreview 说明归档一个 worktree 工作区会删掉什么，字段含义见 engine.ArchivePreview。
type ArchivePreview struct {
	Dir          string   `json:"dir"`
	Dirty        []string `json:"dirty,omitempty"`
	Ignored      []string `json:"ignored,omitempty"`
	IgnoredCount int      `json:"ignored_count,omitempty"`
	Terminals    int      `json:"terminals"`
	Working      int      `json:"working"`
	Branch       string   `json:"branch,omitempty"`
	Head         string   `json:"head,omitempty"`
	BaseBranch   string   `json:"base_branch,omitempty"`
	MergedInto   string   `json:"merged_into,omitempty"`
	Unmerged     int      `json:"unmerged,omitempty"`
	Unpushed     int      `json:"unpushed,omitempty"`
	BaseOf       string   `json:"base_of,omitempty"`
	KeptBranch   string   `json:"kept_branch,omitempty"`
	Orphans      int      `json:"orphans,omitempty"`
	FetchError   string   `json:"fetch_error,omitempty"`
}

// ArchiveResult 是归档之后的情况。
type ArchiveResult struct {
	DeletedBranch string `json:"deleted_branch,omitempty"`
	BranchError   string `json:"branch_error,omitempty"` // 目录已经删掉，但分支没删成
}

// ErrBranchMoved 表示确认之后分支又有了新提交，工作区没有归档。
var ErrBranchMoved = errors.New("分支刚刚有了新的提交，请重新确认后再归档")

// PreviewArchive 查出归档会删掉什么。fetch 为真时先从远端获取最新提交，会慢几秒。
func (c *Client) PreviewArchive(wid string, fetch bool) (ArchivePreview, error) {
	path := "/api/v1/workspaces/" + wid + "/archive-preview"
	if fetch {
		path += "?fetch=1"
	}
	var p ArchivePreview
	err := c.withTimeout(time.Minute).doJSON(http.MethodGet, path, nil, &p)
	return p, err
}

// ArchiveWorkspaceAndBranch 归档工作区并删除它的分支，head 是预览里的 Head。
func (c *Client) ArchiveWorkspaceAndBranch(wid, head string) (ArchiveResult, error) {
	var res ArchiveResult
	err := c.withTimeout(archiveTimeout).doJSON(http.MethodDelete, "/api/v1/workspaces/"+wid+"?delete_branch="+url.QueryEscape(head), nil, &res)
	return res, err
}

// ArchiveMergedWorkspace 归档工作区并删除它的分支，分支还没合并时什么都不做并返回错误。
func (c *Client) ArchiveMergedWorkspace(wid string) (ArchiveResult, error) {
	p, err := c.PreviewArchive(wid, true)
	if err != nil {
		return ArchiveResult{}, err
	}
	switch {
	case len(p.Dirty) > 0:
		return ArchiveResult{}, &DirtyWorktreeError{Files: p.Dirty}
	case p.Orphans > 0:
		return ArchiveResult{}, fmt.Errorf("Worktree 里有 %d 个提交不在任何分支上，归档后找不回来，没有归档", p.Orphans)
	case p.BaseOf != "":
		return ArchiveResult{}, fmt.Errorf("工作区「%s」以这个工作区的分支为基准，不能删除，没有归档", p.BaseOf)
	case p.Branch == "":
		return ArchiveResult{}, errors.New("这个工作区没有可以删除的独立分支")
	case p.MergedInto == "":
		return ArchiveResult{}, fmt.Errorf("分支 %s 还有 %d 个提交没合并到 %s，没有归档", p.Branch, p.Unmerged, p.BaseBranch)
	}
	return c.ArchiveWorkspaceAndBranch(wid, p.Head)
}

// CloseWorkspaceKeepingWorktree 关闭工作区但保留它的 Worktree 目录和分支。
func (c *Client) CloseWorkspaceKeepingWorktree(wid string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/workspaces/"+wid+"?keep_worktree=1", nil, nil)
}

// RenameWorkspace 重命名工作区。
func (c *Client) RenameWorkspace(wid, name string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPatch, "/api/v1/workspaces/"+wid, map[string]string{"name": name}, &ws)
	return ws, err
}

// SetWorkspaceStatus 设置或清空工作区自定义状态文本。
func (c *Client) SetWorkspaceStatus(wid, status string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPatch, "/api/v1/workspaces/"+wid, map[string]string{"status_text": status}, &ws)
	return ws, err
}

// NotifyWorkspace 向工作区发送通知并点亮未读标记。调用它的是 Mac 上的界面，在转述自己已经显示过的通知
// （工作区转为等待确认、终端提醒），所以带 push:false：agent 的 hook 已经推过手机，不再推第二遍。
func (c *Client) NotifyWorkspace(wid, title, body string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/notify",
		map[string]any{"title": title, "body": body, "push": false}, &ws)
	return ws, err
}

// MarkWorkspaceRead 清除工作区未读通知计数。
func (c *Client) MarkWorkspaceRead(wid string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/read", nil, &ws)
	return ws, err
}

// TerminalOutput 是终端末尾文本输出的客户端视图。
type TerminalOutput struct {
	WorkspaceID string `json:"workspace_id"`
	TerminalID  string `json:"terminal_id"`
	Text        string `json:"text"`
	Lines       int    `json:"lines"`
	TotalBytes  int    `json:"total_bytes"`
	Truncated   bool   `json:"truncated,omitempty"`
	Alive       bool   `json:"alive"`
	ExitCode    int    `json:"exit_code"`
	AgentState  string `json:"agent_state"`
}

// InputRequest 描述向终端注入输入或控制信号的参数。
type InputRequest struct {
	Data      string `json:"data,omitempty"`
	Paste     bool   `json:"paste,omitempty"`
	Submit    bool   `json:"submit,omitempty"`
	Interrupt bool   `json:"interrupt,omitempty"`
	BumpEpoch bool   `json:"bump_epoch,omitempty"`
	Force     bool   `json:"force,omitempty"`      // 终端在等人确认时也照发，用来回答那个确认
	WhenReady bool   `json:"when_ready,omitempty"` // 终端在等人确认时等它处理完再发
	TimeoutMs int    `json:"timeout_ms,omitempty"` // WhenReady 最多等多久
}

// WaitRequest 描述阻塞等待终端状态或输出模式的请求体。
type WaitRequest struct {
	States         []string `json:"states,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	TimeoutMs      int      `json:"timeout_ms,omitempty"`
	TimeoutSeconds float64  `json:"timeout_seconds,omitempty"`
	TailLines      int      `json:"tail_lines,omitempty"`
}

// WaitResult 是等待终端返回的结构化结果。
type WaitResult struct {
	Matched     bool        `json:"matched"`
	TimedOut    bool        `json:"timed_out,omitempty"`
	WorkspaceID string      `json:"workspace_id"`
	TerminalID  string      `json:"terminal_id"`
	State       string      `json:"state"`
	StateReason StateReason `json:"state_reason"`
	Alive       bool        `json:"alive"`
	ExitCode    int         `json:"exit_code"`
	Output      string      `json:"output"`
	ElapsedMs   int64       `json:"elapsed_ms"`
}

// Event 是 daemon SSE 推送的单条实时事件。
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

// RestartWorkspace 重启工作区主终端。
func (c *Client) RestartWorkspace(wid string) (Workspace, error) {
	return c.RestartWorkspaceOptions(wid, false, "")
}

// RestartWorkspaceOptions 重启工作区主终端，可选传入 resume/sessionID 原生续接对话。
func (c *Client) RestartWorkspaceOptions(wid string, resume bool, sessionID string) (Workspace, error) {
	var ws Workspace
	payload := map[string]any{
		"resume":     resume,
		"session_id": strings.TrimSpace(sessionID),
	}
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/restart", payload, &ws)
	return ws, err
}

// TerminalOutput 读取指定终端的末尾文本输出（tid 为空默认 "agent"）。
func (c *Client) TerminalOutput(wid, tid string, lines int, raw bool) (TerminalOutput, error) {
	if strings.TrimSpace(tid) == "" {
		tid = "agent"
	}
	q := url.Values{}
	if lines > 0 {
		q.Set("lines", fmt.Sprintf("%d", lines))
	}
	if raw {
		q.Set("raw", "1")
	}
	path := "/api/v1/workspaces/" + wid + "/terminals/" + tid + "/output"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out TerminalOutput
	err := c.getJSON(path, &out)
	return out, err
}

// SendInput 向指定终端注入文本/bracketed paste、回车或 Ctrl-C 中断。
func (c *Client) SendInput(wid, tid string, req InputRequest) error {
	if strings.TrimSpace(tid) == "" {
		tid = "agent"
	}
	if req.WhenReady {
		long := *c
		long.HTTP = &http.Client{Transport: c.HTTP.Transport} // 要等多久由请求里的 TimeoutMs 定
		c = &long
	}
	return c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/terminals/"+tid+"/input", req, nil)
}

// WaitTerminal 阻塞等待终端进入目标状态或匹配输出正则。
func (c *Client) WaitTerminal(ctx context.Context, wid, tid string, req WaitRequest) (WaitResult, error) {
	if strings.TrimSpace(tid) == "" {
		tid = "agent"
	}
	b, err := json.Marshal(req)
	if err != nil {
		return WaitResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/v1/workspaces/"+wid+"/terminals/"+tid+"/wait", bytes.NewReader(b))
	if err != nil {
		return WaitResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	longClient := &http.Client{}
	resp, err := longClient.Do(httpReq)
	if err != nil {
		return WaitResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return WaitResult{}, parseAPIError(resp.StatusCode, raw)
	}
	var res WaitResult
	err = json.NewDecoder(resp.Body).Decode(&res)
	return res, err
}

// SubscribeEvents 连接 daemon SSE /api/v1/events 流，直到 ctx 取消或连接断开。
func (c *Client) SubscribeEvents(ctx context.Context, workspaceID string) (<-chan Event, error) {
	path := "/api/v1/events"
	if wid := strings.TrimSpace(workspaceID); wid != "" {
		path += "?workspace_id=" + url.QueryEscape(wid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	streamClient := &http.Client{}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, parseAPIError(resp.StatusCode, raw)
	}

	ch := make(chan Event, 32)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var evName string
		var dataLines []string
		flush := func() bool {
			if len(dataLines) == 0 {
				evName = ""
				return true
			}
			raw := strings.Join(dataLines, "\n")
			name := evName
			evName = ""
			dataLines = dataLines[:0]
			if name == "ready" {
				return true
			}
			var ev Event
			if json.Unmarshal([]byte(raw), &ev) == nil && ev.Type != "" {
				select {
				case ch <- ev:
				case <-ctx.Done():
					return false
				}
			}
			return true
		}
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				if !flush() {
					return
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				evName = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimSpace(v))
			}
		}
	}()
	return ch, nil
}

// AddTerminalRequest 描述新增终端窗格的参数。
type AddTerminalRequest struct {
	Role    string   `json:"role,omitempty"`
	Title   string   `json:"title,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Split   string   `json:"split,omitempty"`
	Command []string `json:"command,omitempty"`
}

// RunRequest 描述在可见终端中执行命令并可选等待的参数。
type RunRequest struct {
	Command        []string `json:"command,omitempty"`
	ShellCmd       string   `json:"shell_cmd,omitempty"`
	Title          string   `json:"title,omitempty"`
	Dir            string   `json:"dir,omitempty"`
	Split          string   `json:"split,omitempty"`
	Wait           bool     `json:"wait,omitempty"`
	TimeoutMs      int      `json:"timeout_ms,omitempty"`
	TimeoutSeconds float64  `json:"timeout_seconds,omitempty"`
	TailLines      int      `json:"tail_lines,omitempty"`
}

// RunResult 是 RunCommand 返回的结构化结果。
type RunResult struct {
	WorkspaceID string `json:"workspace_id"`
	TerminalID  string `json:"terminal_id"`
	Title       string `json:"title,omitempty"`
	Split       string `json:"split,omitempty"`
	Alive       bool   `json:"alive"`
	Exited      bool   `json:"exited"`
	ExitCode    int    `json:"exit_code"`
	TimedOut    bool   `json:"timed_out,omitempty"`
	Output      string `json:"output,omitempty"`
	ElapsedMs   int64  `json:"elapsed_ms,omitempty"`
}

// AddTerminal 在工作区内新开一个终端。
func (c *Client) AddTerminal(wid, role, title string) (WorkspaceTerminal, error) {
	return c.AddTerminalInDir(wid, role, title, "")
}

// AddTerminalInDir 在工作区内指定目录（空则继承工作区实时目录）新开一个终端。
func (c *Client) AddTerminalInDir(wid, role, title, dir string) (WorkspaceTerminal, error) {
	return c.AddTerminalWithOptions(wid, AddTerminalRequest{
		Role:  role,
		Title: title,
		Dir:   dir,
	})
}

// AddTerminalWithOptions 在工作区内创建带可选分屏方向与自定义命令的新终端。
func (c *Client) AddTerminalWithOptions(wid string, req AddTerminalRequest) (WorkspaceTerminal, error) {
	var t WorkspaceTerminal
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/terminals", req, &t)
	return t, err
}

// RunCommand 在工作区新开可见终端（或分屏）执行命令，wait=true 时阻塞直到退出并带回输出和退出码。
func (c *Client) RunCommand(ctx context.Context, wid string, req RunRequest) (RunResult, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return RunResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Base+"/api/v1/workspaces/"+wid+"/run", bytes.NewReader(b))
	if err != nil {
		return RunResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	longClient := &http.Client{}
	resp, err := longClient.Do(httpReq)
	if err != nil {
		return RunResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return RunResult{}, parseAPIError(resp.StatusCode, raw)
	}
	var res RunResult
	err = json.NewDecoder(resp.Body).Decode(&res)
	return res, err
}

// CloseTerminal 关闭工作区内指定的辅助终端。
func (c *Client) CloseTerminal(wid, tid string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/workspaces/"+wid+"/terminals/"+tid, nil, nil)
}

// WorkspaceDiff 采集工作区目录相对 main 的改动。
func (c *Client) WorkspaceDiff(wid string) (Diff, error) {
	var d Diff
	err := c.getJSON("/api/v1/workspaces/"+wid+"/diff", &d)
	return d, err
}

// ReviewWorkspace 提交工作区评审结论（approve / reject）。
func (c *Client) ReviewWorkspace(wid, verdict, note string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/review",
		map[string]string{"verdict": verdict, "note": note}, &ws)
	return ws, err
}

// SendBackWorkspace 把行内批注与打回备注回传进工作区主终端。
func (c *Client) SendBackWorkspace(wid string, req SendBackRequest) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/send-back", req, &ws)
	return ws, err
}

// MergeWorkspace 把已通过评审的 worktree 工作区分支合并回 main。
func (c *Client) MergeWorkspace(wid string) (string, error) {
	var m struct {
		Merged string `json:"merged"`
		Output string `json:"output"`
	}
	if err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/merge", nil, &m); err != nil {
		return "", err
	}
	return m.Output, nil
}

// RevertDiffHunk 将单个 hunk patch 真实反向应用（git apply -R）到工作区文件。
func (c *Client) RevertDiffHunk(wid, patch string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/diff/revert-hunk", map[string]string{"patch": patch}, &ws)
	return ws, err
}

// CommitWorkspace 暂存并提交工作区中的全部本地改动，返回提交短 hash。
func (c *Client) CommitWorkspace(wid, message string) (string, Workspace, error) {
	var resp struct {
		Hash      string    `json:"hash"`
		Workspace Workspace `json:"workspace"`
	}
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/git/commit", map[string]string{"message": message}, &resp)
	return resp.Hash, resp.Workspace, err
}

// WorkspacePRStatus 查询工作区当前分支的 Pull Request 状态。
func (c *Client) WorkspacePRStatus(wid string) (*PRStatus, error) {
	var resp struct {
		PR *PRStatus `json:"pr"`
	}
	if err := c.getJSON("/api/v1/workspaces/"+wid+"/git/pr", &resp); err != nil {
		return nil, err
	}
	return resp.PR, nil
}

// CreatePullRequest 推送分支并创建 GitHub Pull Request。
func (c *Client) CreatePullRequest(wid, title, body, baseBranch string) (*PRStatus, error) {
	var resp struct {
		PR *PRStatus `json:"pr"`
	}
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/git/pr", map[string]string{
		"title":       title,
		"body":        body,
		"base_branch": baseBranch,
	}, &resp)
	return resp.PR, err
}

// SaveState 触发 daemon 立即持久化工作区会话状态。
func (c *Client) SaveState() error {
	return c.doJSON(http.MethodPost, "/api/v1/state/save", nil, nil)
}

// RestoreState 触发 daemon 从持久化状态文件恢复尚未运行的工作区。
func (c *Client) RestoreState() (int, []Workspace, error) {
	var resp struct {
		Restored   int         `json:"restored"`
		Workspaces []Workspace `json:"workspaces"`
	}
	err := c.doJSON(http.MethodPost, "/api/v1/state/restore", nil, &resp)
	return resp.Restored, resp.Workspaces, err
}

func (c *Client) doJSON(method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return parseAPIError(resp.StatusCode, b)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// KeepAwake 是「Agent 干活时不让电脑睡眠」的开关和现状。
type KeepAwake struct {
	Supported bool `json:"supported"`
	Enabled   bool `json:"enabled"`
	Active    bool `json:"active"`
}

type daemonSettingsBody struct {
	KeepAwake KeepAwake `json:"keep_awake"`
}

// KeepAwake 读取防睡眠的开关和现状。旧 daemon 没有这个接口，返回错误。
func (c *Client) KeepAwake() (KeepAwake, error) {
	var out daemonSettingsBody
	err := c.getJSON("/api/v1/settings", &out)
	return out.KeepAwake, err
}

// SetKeepAwake 打开或关闭防睡眠。
func (c *Client) SetKeepAwake(on bool) (KeepAwake, error) {
	var out daemonSettingsBody
	err := c.doJSON(http.MethodPut, "/api/v1/settings", map[string]any{"keep_awake": map[string]bool{"enabled": on}}, &out)
	return out.KeepAwake, err
}
