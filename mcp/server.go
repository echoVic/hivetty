// Package mcp 实现面向 Coding Agent / 外部客户端的 JSON-RPC 2.0 Stdio MCP Server，
// 通过 Hivetty daemon HTTP/SSE API 暴露工作区编排、输出读取、输入注入、状态等待与评审回传能力。
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/echoVic/hivetty/client"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type toolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var registeredTools = []toolSpec{
	{
		Name:        "list_workspaces",
		Description: "列出当前全部 Hivetty 工作区与各终端窗格状态（working / blocked / error / done / idle / exited）、OSC 7501 进度与子任务、Git 分支、端口与 Diff 统计。",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	},
	{
		Name:        "create_workspace",
		Description: "创建一个新的 Hivetty 工作区并启动主终端（支持 Git Worktree 隔离或本地目录，可选预填初始 Prompt）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent":       map[string]any{"type": "string", "description": "Agent 类型：shell / claude / codex / opencode / demo"},
				"kind":        map[string]any{"type": "string", "enum": []string{"local", "worktree"}, "description": "工作区模式：local 或 worktree"},
				"dir":         map[string]any{"type": "string", "description": "目标项目目录或 Git 仓库路径"},
				"name":        map[string]any{"type": "string", "description": "可选工作区名称"},
				"branch":      map[string]any{"type": "string", "description": "worktree 模式分支名"},
				"base_branch": map[string]any{"type": "string", "description": "worktree 基础分支名"},
				"prompt":      map[string]any{"type": "string", "description": "终端就绪后预填的初始 Prompt"},
			},
			"required": []string{"agent"},
		},
	},
	{
		Name:        "add_terminal",
		Description: "在已有工作区内新增一个辅助终端标签页/分屏窗格，可选指定分屏方向与自定义启动命令。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "工作区 ID，例如 ws-1a2b3c4d"},
				"role":         map[string]any{"type": "string", "enum": []string{"shell", "agent"}, "description": "终端角色：shell 或 agent"},
				"title":        map[string]any{"type": "string", "description": "终端标签页标题"},
				"dir":          map[string]any{"type": "string", "description": "工作目录（空则沿用工作区实时目录）"},
				"split":        map[string]any{"type": "string", "enum": []string{"horizontal", "vertical"}, "description": "可选：同时在 GUI 中拆分新窗格（horizontal 或 vertical）"},
				"command":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：自定义进程 argv"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "run_command",
		Description: "在工作区新开一个可见终端（或分屏）执行命令，适合跑测试/构建；wait=true 时阻塞等待退出并返回 exit_code 与尾部输出。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":    map[string]any{"type": "string", "description": "工作区 ID"},
				"command":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "进程 argv（与 shell_cmd 二选一）"},
				"shell_cmd":       map[string]any{"type": "string", "description": "单条 /bin/sh -c 命令字符串"},
				"title":           map[string]any{"type": "string", "description": "窗格标签标题"},
				"dir":             map[string]any{"type": "string", "description": "工作目录（空则沿用工作区实时目录）"},
				"split":           map[string]any{"type": "string", "enum": []string{"horizontal", "vertical"}, "description": "在 GUI 中拆分方向：horizontal 或 vertical"},
				"wait":            map[string]any{"type": "boolean", "description": "是否阻塞等待命令结束并返回退出码与输出"},
				"timeout_seconds": map[string]any{"type": "number", "description": "wait=true 时的最大等待秒数，默认 300"},
				"tail_lines":      map[string]any{"type": "integer", "description": "返回尾部输出行数，默认 100"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "get_output",
		Description: "读取指定工作区终端的尾部输出快照（默认去除 ANSI 控制符，按行数裁剪）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "工作区 ID"},
				"terminal_id":  map[string]any{"type": "string", "description": "终端 ID，默认 agent"},
				"lines":        map[string]any{"type": "integer", "description": "返回末尾行数，默认 100"},
				"raw":          map[string]any{"type": "boolean", "description": "是否保留原始 ANSI 转义序列"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "send_input",
		Description: "向指定终端发送文本输入、bracketed paste、回车提交或 Ctrl-C 中断信号。目标正在等人确认（如权限请求）时不会发送并返回原因：用 when_ready 等它处理完再发。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":    map[string]any{"type": "string", "description": "工作区 ID"},
				"terminal_id":     map[string]any{"type": "string", "description": "终端 ID，默认 agent"},
				"data":            map[string]any{"type": "string", "description": "要写入的文本"},
				"paste":           map[string]any{"type": "boolean", "description": "以 bracketed paste 写入多行文本或 Prompt"},
				"submit":          map[string]any{"type": "boolean", "description": "写入后自动追加回车提交"},
				"interrupt":       map[string]any{"type": "boolean", "description": "先发送 Ctrl-C (0x03) 中断当前命令"},
				"when_ready":      map[string]any{"type": "boolean", "description": "目标在等人确认时，等它处理完再发"},
				"timeout_seconds": map[string]any{"type": "number", "description": "when_ready 最多等多少秒，默认 600"},
				"force":           map[string]any{"type": "boolean", "description": "目标在等人确认时也照发，等于替用户回答那个确认。只有用户明确要求你代为回答时才用"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "wait_for_state",
		Description: "阻塞等待终端进入目标状态（如 blocked / error / done / idle / exited）或输出匹配指定正则，用于多 Agent 编排同步。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":    map[string]any{"type": "string", "description": "工作区 ID"},
				"terminal_id":     map[string]any{"type": "string", "description": "终端 ID，默认 agent"},
				"states":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "期望等待的状态列表，默认 [blocked, error, done, idle, exited]"},
				"pattern":         map[string]any{"type": "string", "description": "可选正则表达式，要求尾部输出同时匹配"},
				"timeout_seconds": map[string]any{"type": "number", "description": "最大等待秒数，默认 60"},
				"tail_lines":      map[string]any{"type": "integer", "description": "结果中包含的尾部输出行数，默认 40"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "get_diff",
		Description: "获取工作区当前的 Git Diff 统计与文件列表（可选包含完整补丁内容）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":  map[string]any{"type": "string", "description": "工作区 ID"},
				"include_patch": map[string]any{"type": "boolean", "description": "是否包含完整 unified diff 原文，默认 false"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "send_back_review",
		Description: "将代码评审批注与修改意见回传注入主终端输入框（epoch +1，评审状态置为 rejected）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "工作区 ID"},
				"note":         map[string]any{"type": "string", "description": "整体打回说明"},
				"submit":       map[string]any{"type": "boolean", "description": "注入后是否自动回车发送给 agent"},
				"comments": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"file":    map[string]any{"type": "string"},
							"line":    map[string]any{"type": "integer"},
							"side":    map[string]any{"type": "string"},
							"snippet": map[string]any{"type": "string"},
							"body":    map[string]any{"type": "string"},
						},
						"required": []string{"file", "line", "body"},
					},
				},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "resume_workspace",
		Description: "重启工作区主终端；resume=true 时优先使用已记录或显式传入的 session_id 原生续接 Claude/Codex/OpenCode 对话。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "工作区 ID"},
				"resume":       map[string]any{"type": "boolean", "description": "是否使用原生 --resume / resume 续接，默认 true"},
				"session_id":   map[string]any{"type": "string", "description": "可选显式 session ID"},
			},
			"required": []string{"workspace_id"},
		},
	},
	{
		Name:        "archive_workspace",
		Description: "安全关闭并归档工作区（worktree 有未提交改动时会拒绝并返回错误，绝不强删）。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":  map[string]any{"type": "string", "description": "工作区 ID"},
				"delete_branch": map[string]any{"type": "boolean", "description": "同时删除这个工作区的分支。只在分支已经合并时才行，没合并会返回错误且不归档"},
			},
			"required": []string{"workspace_id"},
		},
	},
}

// ServeStdio 运行基于标准输入输出的 JSON-RPC 2.0 MCP 服务端。
func ServeStdio(ctx context.Context, cli *client.Client, in io.Reader, out io.Writer) error {
	var writeMu sync.Mutex
	send := func(resp rpcResponse) error {
		b, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err = out.Write(append(b, '\n'))
		return err
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = send(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "invalid JSON: " + err.Error()},
			})
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			// JSON-RPC Notification（例如 notifications/initialized）不需要响应。
			continue
		}
		switch req.Method {
		case "initialize":
			_ = send(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "hivetty", "version": "0.1.0"},
				},
			})
		case "ping":
			_ = send(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
		case "tools/list":
			_ = send(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  map[string]any{"tools": registeredTools},
			})
		case "tools/call":
			var params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				_ = send(rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
				})
				continue
			}
			res, toolErr := dispatchTool(ctx, cli, params.Name, params.Arguments)
			if toolErr != nil {
				_ = send(rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result: map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": toolErr.Error()}},
					},
				})
				continue
			}
			txt, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				txt = []byte(fmt.Sprintf("%v", res))
			}
			_ = send(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{{"type": "text", "text": string(txt)}},
				},
			})
		default:
			_ = send(rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
			})
		}
	}
	return sc.Err()
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func dispatchTool(ctx context.Context, cli *client.Client, name string, rawArgs json.RawMessage) (any, error) {
	switch name {
	case "list_workspaces":
		return cli.ListWorkspaces()

	case "create_workspace":
		var req client.CreateWorkspaceRequest
		if err := decodeArgs(rawArgs, &req); err != nil {
			return nil, err
		}
		if strings.TrimSpace(req.Agent) == "" {
			req.Agent = "shell"
		}
		return cli.CreateWorkspace(req)

	case "add_terminal":
		var args struct {
			WorkspaceID string   `json:"workspace_id"`
			Role        string   `json:"role"`
			Title       string   `json:"title"`
			Dir         string   `json:"dir"`
			Split       string   `json:"split"`
			Command     []string `json:"command"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		return cli.AddTerminalWithOptions(args.WorkspaceID, client.AddTerminalRequest{
			Role:    args.Role,
			Title:   args.Title,
			Dir:     args.Dir,
			Split:   args.Split,
			Command: args.Command,
		})

	case "run_command":
		var args struct {
			WorkspaceID    string   `json:"workspace_id"`
			Command        []string `json:"command"`
			ShellCmd       string   `json:"shell_cmd"`
			Title          string   `json:"title"`
			Dir            string   `json:"dir"`
			Split          string   `json:"split"`
			Wait           bool     `json:"wait"`
			TimeoutSeconds float64  `json:"timeout_seconds"`
			TailLines      int      `json:"tail_lines"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		return cli.RunCommand(ctx, args.WorkspaceID, client.RunRequest{
			Command:        args.Command,
			ShellCmd:       args.ShellCmd,
			Title:          args.Title,
			Dir:            args.Dir,
			Split:          args.Split,
			Wait:           args.Wait,
			TimeoutSeconds: args.TimeoutSeconds,
			TailLines:      args.TailLines,
		})

	case "get_output":
		var args struct {
			WorkspaceID string `json:"workspace_id"`
			TerminalID  string `json:"terminal_id"`
			Lines       int    `json:"lines"`
			Raw         bool   `json:"raw"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		return cli.TerminalOutput(args.WorkspaceID, args.TerminalID, args.Lines, args.Raw)

	case "send_input":
		var args struct {
			WorkspaceID string  `json:"workspace_id"`
			TerminalID  string  `json:"terminal_id"`
			Data        string  `json:"data"`
			Paste       bool    `json:"paste"`
			Submit      bool    `json:"submit"`
			Interrupt   bool    `json:"interrupt"`
			Force       bool    `json:"force"`
			WhenReady   bool    `json:"when_ready"`
			Timeout     float64 `json:"timeout_seconds"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		if err := cli.SendInput(args.WorkspaceID, args.TerminalID, client.InputRequest{
			Data:      args.Data,
			Paste:     args.Paste,
			Submit:    args.Submit,
			Interrupt: args.Interrupt,
			Force:     args.Force,
			WhenReady: args.WhenReady,
			TimeoutMs: int(args.Timeout * 1000),
		}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "wait_for_state":
		var args struct {
			WorkspaceID    string   `json:"workspace_id"`
			TerminalID     string   `json:"terminal_id"`
			States         []string `json:"states"`
			Pattern        string   `json:"pattern"`
			TimeoutSeconds float64  `json:"timeout_seconds"`
			TailLines      int      `json:"tail_lines"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		return cli.WaitTerminal(ctx, args.WorkspaceID, args.TerminalID, client.WaitRequest{
			States:         args.States,
			Pattern:        args.Pattern,
			TimeoutSeconds: args.TimeoutSeconds,
			TailLines:      args.TailLines,
		})

	case "get_diff":
		var args struct {
			WorkspaceID  string `json:"workspace_id"`
			IncludePatch bool   `json:"include_patch"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		d, err := cli.WorkspaceDiff(args.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if !args.IncludePatch {
			d.Text = ""
			for i := range d.Files {
				d.Files[i].Content = ""
			}
		}
		return d, nil

	case "send_back_review":
		var args struct {
			WorkspaceID string                   `json:"workspace_id"`
			Comments    []client.SendBackComment `json:"comments"`
			Note        string                   `json:"note"`
			Submit      bool                     `json:"submit"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		return cli.SendBackWorkspace(args.WorkspaceID, client.SendBackRequest{
			Comments: args.Comments,
			Note:     args.Note,
			Submit:   args.Submit,
		})

	case "resume_workspace":
		var args struct {
			WorkspaceID string `json:"workspace_id"`
			Resume      *bool  `json:"resume"`
			SessionID   string `json:"session_id"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		resume := true
		if args.Resume != nil {
			resume = *args.Resume
		}
		return cli.RestartWorkspaceOptions(args.WorkspaceID, resume, args.SessionID)

	case "archive_workspace":
		var args struct {
			WorkspaceID  string `json:"workspace_id"`
			DeleteBranch bool   `json:"delete_branch"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.WorkspaceID) == "" {
			return nil, fmt.Errorf("workspace_id 不能为空")
		}
		if args.DeleteBranch {
			res, err := cli.ArchiveMergedWorkspace(args.WorkspaceID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"archived": args.WorkspaceID, "ok": true, "deleted_branch": res.DeletedBranch, "branch_error": res.BranchError}, nil
		}
		if err := cli.ArchiveWorkspace(args.WorkspaceID); err != nil {
			return nil, err
		}
		return map[string]any{"archived": args.WorkspaceID, "ok": true}, nil

	default:
		return nil, fmt.Errorf("未知工具 %q", name)
	}
}
