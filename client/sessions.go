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

// SessionTerminal 是会话内一个 PTY 终端。
type SessionTerminal struct {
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

// SessionNotification 描述工作区的一条最近通知。
type SessionNotification struct {
	Title string    `json:"title,omitempty"`
	Body  string    `json:"body"`
	At    time.Time `json:"at"`
}

// Session 是 v3 会话的客户端视图。
type Session struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Branch      string               `json:"branch"`
	Dirty       bool                 `json:"dirty,omitempty"`
	Dir         string               `json:"dir"`
	Cwd         string               `json:"cwd,omitempty"`
	DirEntries  []DirEntry           `json:"dir_entries,omitempty"`
	Ports       []int                `json:"ports,omitempty"`
	StatusText  string               `json:"status_text,omitempty"`
	UnreadCount int                  `json:"unread_count,omitempty"`
	LastNotify  *SessionNotification `json:"last_notify,omitempty"`
	Agent       string               `json:"agent"`
	Alive       bool                 `json:"alive"`
	ExitCode    int                  `json:"exit_code"`
	Kind          string               `json:"kind"`
	Epoch         int                  `json:"epoch"`
	AgentState    string               `json:"agent_state"`
	ActiveCmd     string               `json:"active_cmd,omitempty"`
	DetectedAgent string               `json:"detected_agent,omitempty"`
	StateReason   StateReason          `json:"state_reason"`
	ReviewState string               `json:"review_state"`
	ReviewNote  string               `json:"review_note"`
	Terminals   []SessionTerminal    `json:"terminals"`
	CreatedAt   time.Time            `json:"created_at"`
}

// CreateSessionRequest 是创建会话的请求体。
type CreateSessionRequest struct {
	Name   string `json:"name,omitempty"`
	Agent  string `json:"agent"`
	Branch string `json:"branch,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Dir    string `json:"dir,omitempty"`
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

// AgentsV1 获取已注册 agent 列表（优先 /api/v1/agents，兼容旧 daemon /api/agents）。
func (c *Client) AgentsV1() ([]Agent, error) {
	var out []Agent
	if err := c.getJSON("/api/v1/agents", &out); err == nil {
		return out, nil
	}
	return c.Agents()
}

// ListSessions 返回全部会话。
func (c *Client) ListSessions() ([]Session, error) {
	var out []Session
	err := c.getJSON("/api/v1/sessions", &out)
	return out, err
}

// GetSession 返回单个会话。
func (c *Client) GetSession(sid string) (Session, error) {
	var s Session
	err := c.getJSON("/api/v1/sessions/"+sid, &s)
	return s, err
}

// CreateSession 创建会话并启动主终端。
func (c *Client) CreateSession(req CreateSessionRequest) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions", req, &s)
	return s, err
}

// ArchiveSession 归档/关闭会话。worktree 有未提交改动时返回 *DirtyWorktreeError。
func (c *Client) ArchiveSession(sid string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/sessions/"+sid, nil, nil)
}

// RenameSession 重命名工作区。
func (c *Client) RenameSession(sid, name string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPatch, "/api/v1/sessions/"+sid, map[string]string{"name": name}, &s)
	return s, err
}

// SetSessionStatus 设置或清空工作区自定义状态文本。
func (c *Client) SetSessionStatus(sid, status string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPatch, "/api/v1/sessions/"+sid, map[string]string{"status_text": status}, &s)
	return s, err
}

// NotifySession 向工作区发送通知并点亮未读标记。
func (c *Client) NotifySession(sid, title, body string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/notify",
		map[string]string{"title": title, "body": body}, &s)
	return s, err
}

// MarkSessionRead 清除工作区未读通知计数。
func (c *Client) MarkSessionRead(sid string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/read", nil, &s)
	return s, err
}

// RestartSession 重启会话主终端。
func (c *Client) RestartSession(sid string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/restart", nil, &s)
	return s, err
}

// AddTerminal 在会话内新开一个终端。
func (c *Client) AddTerminal(sid, role, title string) (SessionTerminal, error) {
	return c.AddTerminalInDir(sid, role, title, "")
}

// AddTerminalInDir 在会话内指定目录（空则继承会话实时目录）新开一个终端。
func (c *Client) AddTerminalInDir(sid, role, title, dir string) (SessionTerminal, error) {
	var t SessionTerminal
	payload := map[string]string{"role": role, "title": title}
	if d := strings.TrimSpace(dir); d != "" {
		payload["dir"] = d
	}
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/terminals", payload, &t)
	return t, err
}

// CloseTerminal 关闭会话内指定的辅助终端。
func (c *Client) CloseTerminal(sid, tid string) error {
	return c.doJSON(http.MethodDelete, "/api/v1/sessions/"+sid+"/terminals/"+tid, nil, nil)
}

// SessionDiff 采集会话目录相对 main 的改动。
func (c *Client) SessionDiff(sid string) (Diff, error) {
	var d Diff
	err := c.getJSON("/api/v1/sessions/"+sid+"/diff", &d)
	return d, err
}

// ReviewSession 提交会话评审结论（approve / reject）。
func (c *Client) ReviewSession(sid, verdict, note string) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/review",
		map[string]string{"verdict": verdict, "note": note}, &s)
	return s, err
}

// SendBackSession 把行内批注与打回备注回传进会话主终端。
func (c *Client) SendBackSession(sid string, req SendBackRequest) (Session, error) {
	var s Session
	err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/send-back", req, &s)
	return s, err
}

// MergeSession 把已通过评审的 worktree 会话分支合并回 main。
func (c *Client) MergeSession(sid string) (string, error) {
	var m struct {
		Merged string `json:"merged"`
		Output string `json:"output"`
	}
	if err := c.doJSON(http.MethodPost, "/api/v1/sessions/"+sid+"/merge", nil, &m); err != nil {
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
