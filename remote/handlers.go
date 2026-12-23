package remote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// 后端通过这些哨兵错误告诉协议层该返回哪个错误码；其他错误一律是 internal。
var (
	ErrNotFound       = errors.New("工作区不存在")
	ErrTerminalExited = errors.New("终端已退出")
	ErrStale          = errors.New("权限请求已变化")
	ErrGitTargetMoved = errors.New("Git 目标已变化，请刷新改动后重试")
	ErrBadParams      = errors.New("参数不合法")
	ErrTooLarge       = errors.New("内容过大")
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

// CreateRequest 是新建任务的参数。目录二选一：RepoID 是 Options 返回的仓库条目标识，路径由后端解析；
// Dir 是 fs.list 返回的文件夹路径，后端按 fs.list 的规则重新校验。
// Images 是 image.upload 返回的图片 id，由 Handlers 换成文件路径后单独传给 Backend.Create。
type CreateRequest struct {
	RepoID   string   `json:"repo_id"`
	Dir      string   `json:"dir,omitempty"`
	Agent    string   `json:"agent"`
	Worktree bool     `json:"worktree"`
	Prompt   string   `json:"prompt"`
	Images   []string `json:"images,omitempty"`
}

// ImageUploadResult 是 image.upload 的结果：已收到的字节数；收齐后带上图片 id。
type ImageUploadResult struct {
	Received int    `json:"received"`
	ID       string `json:"id,omitempty"`
}

// FeatureImages 在握手时告诉手机：可以上传图片、随消息和新任务发给 agent。
const FeatureImages = "images"

// FeaturePush 在握手时告诉手机：可以注册推送通知（push.register 等）。
const FeaturePush = "push"

// FeatureFolders 在握手时告诉手机：新建任务时可以浏览这台 Mac 家目录下的文件夹（fs.list）。
const FeatureFolders = "fs"

// FeatureGit enables Git actions on the phone's diff page.
const FeatureGit = "git"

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
	Git   *GitView       `json:"git,omitempty"`
	// ReadOnly 表示不能评审，手机上不显示通过和打回（SSH 工作区没连上时）。Git 操作另看 Git。
	ReadOnly bool `json:"read_only,omitempty"`
	// NoMerge 表示通过之后没有合并这一步（SSH 工作区）。
	NoMerge bool `json:"no_merge,omitempty"`
}

type GitView struct {
	Target    string `json:"target"`
	Repo      string `json:"repo"`
	GitHub    string `json:"github,omitempty"`
	Branch    string `json:"branch"`
	Base      string `json:"base"`
	CanCommit bool   `json:"can_commit"`
	CanPR     bool   `json:"can_pr"`
}

type CommitResult struct {
	Hash string `json:"hash"`
}

type PullRequestResult struct {
	URL      string `json:"url"`
	Existing bool   `json:"existing,omitempty"`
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
// images 是图片文件的绝对路径（已由 Handlers 校验），在文字之前逐张交给 agent。
// SendKey 的 key 取值：enter / esc / up / down / ctrl-c / 1–9 / allow / deny；
// allow 与 deny 必须带当前权限请求的序号，后端在同一临界区内核对并发送，不匹配时返回 ErrStale。
type Backend interface {
	List() []WorkspaceSummary
	Detail(wid string) (WorkspaceDetail, error)
	Create(req CreateRequest, images []string) (WorkspaceSummary, error)
	SendText(wid, text string, images []string) error
	SendKey(wid, key string, permissionSeq uint64) error
	Diff(wid string) (DiffView, error)
	Commit(ctx context.Context, wid, target, message string) (CommitResult, error)
	PullRequest(ctx context.Context, wid, target, title, body, base string) (PullRequestResult, error)
	Review(wid, verdict, note string) error
	Options() Options
	ListFolders(path string) (FolderList, error)
	Subscribe() (<-chan Event, func())
	// Notifications 给出要推到手机的工作区通知（只在 Mac 上显示的那些不在其中）；用完调用返回的函数停止。
	Notifications() (<-chan Notification, func())
}

// Handlers 把协议方法映射到 Backend，并在调用后端之前做完参数校验。
// Images 为 nil 时不接受图片（image.upload 是未知方法）；Push 为 nil 时不接受推送相关的方法。
type Handlers struct {
	Backend Backend
	Images  *ImageStore
	Push    PushService
}

// Features 是握手时告诉手机的功能列表。
func (h *Handlers) Features() []string {
	features := []string{FeatureFolders, FeatureGit}
	if h.Images != nil {
		features = append(features, FeatureImages)
	}
	if h.Push != nil {
		features = append(features, FeaturePush)
	}
	return features
}

// imagePaths 校验一条消息附带的图片 id 并换成文件路径。
func (h *Handlers) imagePaths(ids []string) ([]string, *Error) {
	if len(ids) > maxImagesPerMessage {
		return nil, bad("一次最多附 4 张图片")
	}
	paths, err := h.Images.paths(ids)
	if err != nil {
		return nil, mapBackendError(err)
	}
	return paths, nil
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
	var busy *engine.TerminalBusyError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return &Error{Code: CodeNotFound, Message: "工作区不存在或已归档"}
	case errors.Is(err, ErrTerminalExited):
		return &Error{Code: CodeTerminalExited, Message: "终端已退出，请在 Mac 上重启工作区"}
	case errors.Is(err, ErrStale):
		return &Error{Code: CodeStale, Message: "权限请求已变化，请刷新后再试"}
	case errors.As(err, &busy): // 页面收到 stale 会重新取一次详情，把要确认的内容显示出来
		if busy.Reason.Rule == engine.SetupRunningRule {
			return &Error{Code: CodeStale, Message: "setup 还没跑完，等 Agent 启动后再发"}
		}
		return &Error{Code: CodeStale, Message: "Agent 在等你确认，先处理它，再发消息"}
	case errors.Is(err, ErrGitTargetMoved):
		return &Error{Code: CodeStale, Message: err.Error()}
	case errors.Is(err, ErrBadParams), errors.Is(err, errBadSubscription), errors.Is(err, errNoSubscription),
		errors.Is(err, errPushUnavailable), errors.Is(err, errPushGone):
		return &Error{Code: CodeBadParams, Message: err.Error()}
	case errors.Is(err, ErrFolderNotFound):
		return &Error{Code: CodeNotFound, Message: err.Error()}
	case errors.Is(err, ErrNoAccess):
		return &Error{Code: CodePermissionDenied, Message: err.Error()}
	case errors.Is(err, ErrFolderTimeout):
		return &Error{Code: CodeTimeout, Message: err.Error()}
	case errors.Is(err, ErrTooLarge):
		return &Error{Code: CodeTooLarge, Message: err.Error()}
	default:
		return &Error{Code: CodeInternal, Message: err.Error()}
	}
}

// dispatchPush 处理推送相关的方法。设备取自这条连接握手时校验过的 token，不取自参数。
func (h *Handlers) dispatchPush(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
	sess := sessionFrom(ctx)
	if sess == nil {
		return nil, &Error{Code: CodeInternal, Message: "这条连接没有设备信息"}
	}
	switch method {
	case "push.register":
		var p struct {
			Endpoint     string `json:"endpoint"`
			P256dh       string `json:"p256dh"`
			Auth         string `json:"auth"`
			VAPIDPublic  string `json:"vapid_public"`
			VAPIDPrivate string `json:"vapid_private"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		sub := PushSubscription{Endpoint: p.Endpoint, P256dh: p.P256dh, Auth: p.Auth, VAPIDPublic: p.VAPIDPublic, VAPIDPrivate: p.VAPIDPrivate}
		if err := validatePushSubscription(sub); err != nil {
			return nil, mapBackendError(err)
		}
		return nil, mapBackendError(h.Push.Register(sess.Device.ID, sub))
	case "push.unregister":
		return nil, mapBackendError(h.Push.Unregister(sess.Device.ID))
	case "push.test":
		return nil, mapBackendError(h.Push.Test(ctx, sess.Device.ID))
	default: // client.visibility
		var p struct {
			Visible *bool `json:"visible"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		if p.Visible == nil {
			return nil, bad("参数格式错误")
		}
		sess.SetVisible(*p.Visible)
		return nil, nil
	}
}

// Dispatch 实现 Dispatcher。
func (h *Handlers) Dispatch(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case "push.register", "push.unregister", "push.test", "client.visibility":
		if h.Push != nil {
			return h.dispatchPush(ctx, method, params)
		}
		return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法 " + method}

	case "workspaces.list":
		return h.Backend.List(), nil

	case "options.get":
		return h.Backend.Options(), nil

	case "fs.list":
		var p struct {
			Path string `json:"path"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		res, err := h.Backend.ListFolders(p.Path)
		return res, mapBackendError(err)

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

	case "workspace.commit":
		var p struct {
			WID     string `json:"wid"`
			Target  string `json:"target"`
			Message string `json:"message"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Message = strings.TrimSpace(p.Message)
		switch {
		case p.WID == "" || p.Target == "":
			return nil, bad("缺少工作区或 Git 目标")
		case p.Message == "":
			return nil, bad("提交说明不能为空")
		case len(p.Message) > maxNoteBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "说明过长"}
		}
		res, err := h.Backend.Commit(ctx, p.WID, p.Target, p.Message)
		return res, mapBackendError(err)

	case "workspace.pr":
		var p struct {
			WID    string `json:"wid"`
			Target string `json:"target"`
			Title  string `json:"title"`
			Body   string `json:"body"`
			Base   string `json:"base"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Title, p.Body, p.Base = strings.TrimSpace(p.Title), strings.TrimSpace(p.Body), strings.TrimSpace(p.Base)
		switch {
		case p.WID == "" || p.Target == "":
			return nil, bad("缺少工作区或 Git 目标")
		case p.Title == "":
			return nil, bad("PR 标题不能为空")
		case strings.ContainsAny(p.Title, "\r\n") || strings.HasPrefix(p.Base, "-"):
			return nil, bad("参数格式错误")
		case len(p.Title) > 256 || len(p.Base) > 256 || len(p.Body) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "内容过长"}
		}
		res, err := h.Backend.PullRequest(ctx, p.WID, p.Target, p.Title, p.Body, p.Base)
		return res, mapBackendError(err)

	case "workspace.create":
		var p CreateRequest
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		p.Prompt = strings.TrimSpace(p.Prompt)
		switch {
		case p.RepoID == "" && p.Dir == "":
			return nil, bad("请选择仓库")
		case p.RepoID != "" && p.Dir != "":
			return nil, bad("仓库和目录只能选一个")
		case p.Agent == "":
			return nil, bad("请选择 agent")
		case p.Prompt == "":
			return nil, bad("请填写任务描述")
		case len(p.Prompt) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "任务描述过长"}
		}
		images, perr := h.imagePaths(p.Images)
		if perr != nil {
			return nil, perr
		}
		res, err := h.Backend.Create(p, images)
		return res, mapBackendError(err)

	case "workspace.send":
		var p struct {
			WID    string   `json:"wid"`
			Text   string   `json:"text"`
			Images []string `json:"images"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		switch {
		case p.WID == "":
			return nil, bad("缺少 wid")
		case strings.TrimSpace(p.Text) == "" && len(p.Images) == 0:
			return nil, bad("内容不能为空")
		case len(p.Text) > maxTextBytes:
			return nil, &Error{Code: CodeTooLarge, Message: "内容过长"}
		}
		images, perr := h.imagePaths(p.Images)
		if perr != nil {
			return nil, perr
		}
		// 只附了图片时不发空白文字。
		if strings.TrimSpace(p.Text) == "" {
			p.Text = ""
		}
		return nil, mapBackendError(h.Backend.SendText(p.WID, p.Text, images))

	case "image.upload":
		if h.Images == nil {
			return nil, &Error{Code: CodeUnknownMethod, Message: "未知方法 " + method}
		}
		var p struct {
			Upload string `json:"upload"`
			Offset int    `json:"offset"`
			Total  int    `json:"total"`
			Data   string `json:"data"`
		}
		if perr := decodeParams(params, &p); perr != nil {
			return nil, perr
		}
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			return nil, bad("图片数据格式错误")
		}
		id, err := h.Images.Put(p.Upload, p.Offset, p.Total, data)
		if err != nil {
			return nil, mapBackendError(err)
		}
		return ImageUploadResult{Received: p.Offset + len(data), ID: id}, nil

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
