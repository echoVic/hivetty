package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HealthInfo 是 daemon /healthz 返回的信息。
type HealthInfo struct {
	OK   bool   `json:"ok"`
	Repo string `json:"repo"`
	Git  bool   `json:"git"`
}

// StateReason 解释一次 agent_state 判定的依据。
type StateReason struct {
	Source string    `json:"source"`
	Rule   string    `json:"rule,omitempty"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

// DirEntry 描述工作区里一个活跃目录的 Git 分支与脏状态。
type DirEntry struct {
	Cwd    string `json:"cwd"`
	Branch string `json:"branch,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
}

// WorkspaceTerminal 是工作区内一个 PTY 终端。
type WorkspaceTerminal struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Dirty     bool   `json:"dirty,omitempty"`
	LiveTitle string `json:"live_title,omitempty"`
	Alive     bool   `json:"alive"`
	ExitCode  int    `json:"exit_code"`
	Gen       int    `json:"gen"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

// WorkspaceNotification 描述工作区的一条最近通知。
type WorkspaceNotification struct {
	Title string    `json:"title,omitempty"`
	Body  string    `json:"body"`
	At    time.Time `json:"at"`
}

// Workspace 是工作区的客户端视图。
type Workspace struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Branch        string                 `json:"branch"`
	BaseBranch    string                 `json:"base_branch,omitempty"`
	RepoRoot      string                 `json:"repo_root,omitempty"`
	Dirty         bool                   `json:"dirty,omitempty"`
	DiffAdd       int                    `json:"diff_add,omitempty"`
	DiffDel       int                    `json:"diff_del,omitempty"`
	DiffFiles     int                    `json:"diff_files,omitempty"`
	Dir           string                 `json:"dir"`
	Cwd           string                 `json:"cwd,omitempty"`
	DirEntries    []DirEntry             `json:"dir_entries,omitempty"`
	Ports         []int                  `json:"ports,omitempty"`
	StatusText    string                 `json:"status_text,omitempty"`
	UnreadCount   int                    `json:"unread_count,omitempty"`
	LastNotify    *WorkspaceNotification `json:"last_notify,omitempty"`
	Agent         string                 `json:"agent"`
	Alive         bool                   `json:"alive"`
	ExitCode      int                    `json:"exit_code"`
	Kind          string                 `json:"kind"`
	Epoch         int                    `json:"epoch"`
	AgentState    string                 `json:"agent_state"`
	ActiveCmd     string                 `json:"active_cmd,omitempty"`
	DetectedAgent string                 `json:"detected_agent,omitempty"`
	StateReason   StateReason            `json:"state_reason"`
	ReviewState   string                 `json:"review_state"`
	ReviewNote    string                 `json:"review_note"`
	Terminals     []WorkspaceTerminal    `json:"terminals"`
	CreatedAt     time.Time              `json:"created_at"`
}

// CreateWorkspaceRequest 是创建工作区的请求体。
type CreateWorkspaceRequest struct {
	Name       string `json:"name,omitempty"`
	Agent      string `json:"agent"`
	Branch     string `json:"branch,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Dir        string `json:"dir,omitempty"`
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

// Agents 获取已注册 agent 列表。
func (c *Client) Agents() ([]Agent, error) {
	var out []Agent
	err := c.getJSON("/api/v1/agents", &out)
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

// ArchiveWorkspace 归档/关闭工作区。worktree 有未提交改动时返回 *DirtyWorktreeError。
func (c *Client) ArchiveWorkspace(wid string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/workspaces/"+wid, nil, nil)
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

// NotifyWorkspace 向工作区发送通知并点亮未读标记。
func (c *Client) NotifyWorkspace(wid, title, body string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/notify",
		map[string]string{"title": title, "body": body}, &ws)
	return ws, err
}

// MarkWorkspaceRead 清除工作区未读通知计数。
func (c *Client) MarkWorkspaceRead(wid string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/read", nil, &ws)
	return ws, err
}

// RestartWorkspace 重启工作区主终端。
func (c *Client) RestartWorkspace(wid string) (Workspace, error) {
	var ws Workspace
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/restart", nil, &ws)
	return ws, err
}

// AddTerminal 在工作区内新开一个终端。
func (c *Client) AddTerminal(wid, role, title string) (WorkspaceTerminal, error) {
	return c.AddTerminalInDir(wid, role, title, "")
}

// AddTerminalInDir 在工作区内指定目录（空则继承工作区实时目录）新开一个终端。
func (c *Client) AddTerminalInDir(wid, role, title, dir string) (WorkspaceTerminal, error) {
	var t WorkspaceTerminal
	payload := map[string]string{"role": role, "title": title}
	if d := strings.TrimSpace(dir); d != "" {
		payload["dir"] = d
	}
	err := c.doJSON(http.MethodPost, "/api/v1/workspaces/"+wid+"/terminals", payload, &t)
	return t, err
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
