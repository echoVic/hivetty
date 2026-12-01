package remote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// 后端通过这些哨兵错误告诉协议层该返回哪个错误码；其他错误一律是 internal。
var (
	ErrNotFound       = errors.New("工作区不存在")
	ErrTerminalExited = errors.New("终端已退出")
	ErrStale          = errors.New("权限请求已变化")
	ErrBadParams      = errors.New("参数不合法")
)

const (
	maxTextBytes = 32 << 10
	maxNoteBytes = 8 << 10
)

// WorkspaceSummary 是列表页一张卡片需要的全部信息。
// State 取值 working / blocked / done / idle / error / exited。
type WorkspaceSummary struct {
	WID    string `json:"wid"`
	Name   string `json:"name"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Agent 是正在这个工作区里干活的 agent：优先取 hook 或进程探测到的，其次才是创建工作区时选的。
	Agent string `json:"agent"`
	// AgentLabel 是给人看的名字（"Claude Code"），纯终端是「终端」。
	AgentLabel  string    `json:"agent_label"`
	State       string    `json:"state"`
	StateDetail string    `json:"state_detail"`
	StateAt     time.Time `json:"state_at"`
	LastLine    string    `json:"last_line"`
	DiffAdd     int       `json:"diff_add"`
	DiffDel     int       `json:"diff_del"`
	ReviewState string    `json:"review_state"`
	Alive       bool      `json:"alive"`
}

// PermissionView 是一次待确认的权限请求。CanDecide 为真时页面才显示「允许 / 拒绝」。
type PermissionView struct {
	Seq       uint64 `json:"seq"`
	Tool      string `json:"tool"`
	Input     string `json:"input"`
	CanDecide bool   `json:"can_decide"`
}

// WorkspaceDetail 是详情页的数据。
type WorkspaceDetail struct {
	WorkspaceSummary
	LastMessage string          `json:"last_message"`
	Permission  *PermissionView `json:"permission,omitempty"`
	ScreenText  string          `json:"screen_text"`
}

// CreateRequest 是新建任务的参数。RepoID 是 Options 返回的仓库条目标识，路径由后端解析。
type CreateRequest struct {
	RepoID   string `json:"repo_id"`
	Agent    string `json:"agent"`
	Worktree bool   `json:"worktree"`
	Prompt   string `json:"prompt"`
}

// DiffFileView 是一个文件的改动。
type DiffFileView struct {
	Path      string `json:"path"`
	Add       int    `json:"add"`
	Del       int    `json:"del"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// DiffView 是工作区相对基线分支的全部改动。
type DiffView struct {
	Files []DiffFileView `json:"files"`
	Add   int            `json:"add"`
	Del   int            `json:"del"`
	Err   string         `json:"err,omitempty"`
}

// AgentOption / RepoOption 是新建任务页的可选项。
type AgentOption struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

type RepoOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Git  bool   `json:"git"`
}

type Options struct {
	Agents []AgentOption `json:"agents"`
	Repos  []RepoOption  `json:"repos"`
}

// Backend 是网关对 daemon 的全部依赖。
// SendKey 的 key 取值：enter / esc / up / down / ctrl-c / 1–9 / allow / deny；
// allow 与 deny 必须带当前权限请求的序号，后端在同一临界区内核对并发送，不匹配时返回 ErrStale。
type Backend interface {
	List() []WorkspaceSummary
	Detail(wid string) (WorkspaceDetail, error)
	Create(req CreateRequest) (WorkspaceSummary, error)
	SendText(wid, text string) error
	SendKey(wid, key string, permissionSeq uint64) error
	Diff(wid string) (DiffView, error)
	Review(wid, verdict, note string) error
	Options() Options
	Subscribe() (<-chan Event, func())
}

// Handlers 把协议方法映射到 Backend，并在调用后端之前做完参数校验。
type Handlers struct {
	Backend Backend
}

var plainKeys = map[string]bool{
	"enter": true, "esc": true, "up": true, "down": true, "ctrl-c": true,
	"backspace": true, "ctrl-u": true,
	"1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true,
}

func bad(msg string) *Error { return &Error{Code: CodeBadParams, Message: msg} }

func decodeParams(params json.RawMessage, v any) *Error {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return bad("参数格式错误")
	}
	return nil
}

func mapBackendError(err error) *Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return &Error{Code: CodeNotFound, Message: "工作区不存在或已归档"}
	case errors.Is(err, ErrTerminalExited):
		return &Error{Code: CodeTerminalExited, Message: "终端已退出，请在 Mac 上重启工作区"}
	case errors.Is(err, ErrStale):
		return &Error{Code: CodeStale, Message: "权限请求已变化，请刷新后再试"}
	case errors.Is(err, ErrBadParams):
		return &Error{Code: CodeBadParams, Message: err.Error()}
	default:
		return &Error{Code: CodeInternal, Message: err.Error()}
	}
}

// Dispatch 实现 Dispatcher。
func (h *Handlers) Dispatch(_ context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "workspaces.list":
		return h.Backend.List(), nil

	case "options.get":
		return h.Backend.Options(), nil

	case "workspace.detail", "workspace.diff":
		var p struct {
			WID string `json:"wid"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		if p.WID == "" {
			return nil, bad("缺少 wid")
		}
		if method == "workspace.diff" {
			res, err := h.Backend.Diff(p.WID)
			return res, mapBackendError(err)
		}
		res, err := h.Backend.Detail(p.WID)
		return res, mapBackendError(err)

	case "workspace.create":
		var p CreateRequest
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Prompt = strings.TrimSpace(p.Prompt)
		switch {
		case p.RepoID == "":
			return nil, bad("请选择仓库")
		case p.Agent == "":
			return nil, bad("请选择 agent")
		case p.Prompt == "":
			return nil, bad("请填写任务描述")
		case len(p.Prompt) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "任务描述过长"}
		}
		res, err := h.Backend.Create(p)
		return res, mapBackendError(err)

	case "workspace.send":
		var p struct {
			WID  string `json:"wid"`
			Text string `json:"text"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		switch {
		case p.WID == "":
			return nil, bad("缺少 wid")
		case strings.TrimSpace(p.Text) == "":
			return nil, bad("内容不能为空")
		case len(p.Text) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "内容过长"}
		}
		return nil, mapBackendError(h.Backend.SendText(p.WID, p.Text))

	case "workspace.key":
		var p struct {
			WID           string  `json:"wid"`
			Key           string  `json:"key"`
			PermissionSeq *uint64 `json:"permission_seq"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		if p.WID == "" {
			return nil, bad("缺少 wid")
		}
		switch {
		case p.Key == "allow" || p.Key == "deny":
			if p.PermissionSeq == nil {
				return nil, bad("应答权限请求必须带 permission_seq")
			}
			return nil, mapBackendError(h.Backend.SendKey(p.WID, p.Key, *p.PermissionSeq))
		case plainKeys[p.Key]:
			return nil, mapBackendError(h.Backend.SendKey(p.WID, p.Key, 0))
		default:
			return nil, bad("不支持的按键")
		}

	case "workspace.review":
		var p struct {
			WID     string `json:"wid"`
			Verdict string `json:"verdict"`
			Note    string `json:"note"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Note = strings.TrimSpace(p.Note)
		switch {
		case p.WID == "":
			return nil, bad("缺少 wid")
		case p.Verdict != "approved" && p.Verdict != "rejected":
			return nil, bad("verdict 只能是 approved 或 rejected")
		case p.Verdict == "rejected" && p.Note == "":
			return nil, bad("打回时请写明要改什么")
		case len(p.Note) > maxNoteBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "说明过长"}
		}
		return nil, mapBackendError(h.Backend.Review(p.WID, p.Verdict, p.Note))

	default:
		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法 " + method}
	}
}
