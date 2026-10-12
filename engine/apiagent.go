package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// APIProtocol 是 API agent 使用的协议。
type APIProtocol string

const (
	// ProtoOpenAI 使用 OpenAI-compatible /chat/completions（DeepSeek、Kimi、
	// OpenRouter、自建网关等绝大多数服务都兼容此协议）。
	ProtoOpenAI APIProtocol = "openai"
	// ProtoAnthropic 使用 Anthropic Messages API（Claude 官方与兼容代理）。
	ProtoAnthropic APIProtocol = "anthropic"
)

// APIAgent 描述一个基于 API 的 coding agent（自定义 base URL + key）。
// 与 CLI agent 不同，它不需要本机安装任何二进制：引擎直接与 LLM API 对话，
// 实现完整的 agent 循环 —— LLM 决定下一步 → 引擎在 worktree 里执行工具
// （读/写文件、列目录、跑命令）→ 结果回喂 → 直到 LLM 不再要求工具调用。
type APIAgent struct {
	Name     string      // 注册标识，如 "deepseek"、"claude-api"
	Protocol APIProtocol // openai | anthropic
	BaseURL  string      // 例如 https://api.deepseek.com/v1 或 https://api.anthropic.com/v1
	Model    string      // 例如 deepseek-chat、claude-sonnet-4-20250514
	APIKey   string      // 为空时不可用（提示设置 AGENTOR_API_KEY 或 AGENTOR_<NAME>_API_KEY）
	MaxSteps int         // 单次任务的最大 agent 循环步数，默认 20
	Desc     string
}

// RunOptions 控制一次 API agent 运行。
type RunOptions struct {
	Prompt string    // 任务提示词
	Dir    string    // worktree 绝对路径（工具执行的工作目录）
	Out    io.Writer // 输出流（写 Runner 环形缓冲/订阅者）
}

const (
	defaultMaxSteps    = 20
	apiStepTimeout     = 150 * time.Second // 单步 LLM 请求超时
	maxToolResultChars = 4000              // 工具结果回喂 LLM 时截断的长度
)

// RunAgent 在 opt.Dir（worktree）里执行 API agent 的完整 agent 循环，直到
// LLM 不再要求工具调用（任务完成）或达到 MaxSteps。每步把思考/工具调用/结果
// 写到 opt.Out（实时可见），ctx 取消时中止。
func RunAgent(ctx context.Context, a *APIAgent, opt RunOptions) error {
	if a == nil {
		return fmt.Errorf("engine: nil API agent")
	}
	if opt.Out == nil {
		opt.Out = io.Discard
	}
	if opt.Dir == "" {
		return fmt.Errorf("engine: RunAgent 需要 worktree 目录")
	}
	maxSteps := a.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	hc := &http.Client{Timeout: apiStepTimeout}

	switch a.Protocol {
	case ProtoOpenAI:
		return runOpenAI(ctx, a, opt, hc, maxSteps)
	case ProtoAnthropic:
		return runAnthropic(ctx, a, opt, hc, maxSteps)
	default:
		return fmt.Errorf("engine: 未知 API 协议 %q", a.Protocol)
	}
}

func logf(out io.Writer, format string, args ...any) {
	fmt.Fprintf(out, format+"\n", args...)
}

// ---------- 工具执行（两种协议共用） ----------

// toolDef 描述一个工具。
type toolDef struct {
	Name        string
	Description string
	// schema 是 OpenAI 格式的 parameters；Anthropic 需要转成 input_schema。
	Schema map[string]any
}

// apiTools 是 API agent 暴露给 LLM 的工具集（全部限定在 worktree 内）。
func apiTools() []toolDef {
	str := func(d string) map[string]any {
		return map[string]any{"type": "string", "description": d}
	}
	return []toolDef{
		{Name: "read_file", Description: "读取 worktree 内一个文本文件的内容（按需截断）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"path":   str("相对 worktree 根目录的文件路径"),
				"offset": map[string]any{"type": "integer", "description": "起始行（1 开始，默认 1）"},
				"limit":  map[string]any{"type": "integer", "description": "最多读取行数，默认 200"},
			}, "required": []any{"path"}}},
		{Name: "write_file", Description: "创建或覆盖 worktree 内一个文本文件（自动建目录）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"path":    str("相对 worktree 根目录的文件路径"),
				"content": str("完整文件内容"),
			}, "required": []any{"path", "content"}}},
		{Name: "list_dir", Description: "列出 worktree 内一个目录的内容",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"path": str("相对 worktree 根目录的目录路径，默认 ."),
			}, "required": []any{}}},
		{Name: "run_command", Description: "在 worktree 根目录执行一条 shell 命令（如 git status、go build ./...）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"command": str("要执行的 shell 命令字符串"),
			}, "required": []any{"command"}}},
	}
}

// execTool 执行工具调用，返回要回喂给 LLM 的结果文本。
// dir 为 worktree 绝对路径；path 参数解析限定在 dir 内（防越界）。
func execTool(dir, name string, args map[string]any) string {
	switch name {
	case "read_file":
		path, _ := args["path"].(string)
		fp, err := safePath(dir, path)
		if err != nil {
			return "error: " + err.Error()
		}
		offset, _ := args["offset"].(float64)
		limit, _ := args["limit"].(float64)
		b, err := readFilePart(fp, int(offset), int(limit))
		if err != nil {
			return "error: " + err.Error()
		}
		return string(b)
	case "write_file":
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		fp, err := safePath(dir, path)
		if err != nil {
			return "error: " + err.Error()
		}
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			return "error: " + err.Error()
		}
		if err := os.WriteFile(fp, []byte(content), 0o644); err != nil {
			return "error: " + err.Error()
		}
		return fmt.Sprintf("已写入 %s（%d 字节）", rel(dir, fp), len(content))
	case "list_dir":
		path, _ := args["path"].(string)
		if path == "" {
			path = "."
		}
		fp, err := safePath(dir, path)
		if err != nil {
			return "error: " + err.Error()
		}
		entries, err := os.ReadDir(fp)
		if err != nil {
			return "error: " + err.Error()
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			suffix := ""
			if e.IsDir() {
				suffix = "/"
			}
			names = append(names, e.Name()+suffix)
		}
		if len(names) == 0 {
			return "（空目录）"
		}
		return strings.Join(names, "\n")
	case "run_command":
		cmdline, _ := args["command"].(string)
		if strings.TrimSpace(cmdline) == "" {
			return "error: command 为空"
		}
		// 非交互运行：禁用 git pager，避免命令在管道里挂起
		cmd := exec.Command("bash", "-c", cmdline)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_PAGER=cat")
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		res := out.String()
		if len(res) > maxToolResultChars {
			res = res[:maxToolResultChars] + "\n…（输出过长已截断）"
		}
		if err != nil {
			return fmt.Sprintf("exit error: %v\n%s", err, res)
		}
		return res
	default:
		return fmt.Sprintf("error: 未知工具 %q", name)
	}
}

// safePath 把 worktree 内相对/绝对路径解析到 worktree 内（防越界）。
func safePath(dir, p string) (string, error) {
	abs := filepath.Join(dir, p)
	rel, err := filepath.Rel(dir, abs)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径越出 worktree：%q", p)
	}
	return abs, nil
}

func rel(dir, fp string) string {
	r, err := filepath.Rel(dir, fp)
	if err != nil {
		return fp
	}
	return r
}

// readFilePart 读取文件的一部分（offset 从 1 开始，limit<=0 默认 200 行）。
func readFilePart(fp string, offset, limit int) ([]byte, error) {
	if offset <= 0 {
		offset = 1
	}
	if limit <= 0 {
		limit = 200
	}
	b, err := os.ReadFile(fp)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	start := offset - 1
	if start >= len(lines) {
		return []byte("（文件已结束）"), nil
	}
	end := start + limit
	if end > len(lines) {
		end = len(lines)
	}
	out := lines[start:end]
	return []byte(fmt.Sprintf("%s（第 %d-%d 行，共 %d 行）\n%s",
		fp, start+1, end, len(lines), strings.Join(out, "\n"))), nil
}

// ---------- OpenAI-compatible ----------

// openaiMessage 是 chat/completions 的 message（含工具调用时用指针）。
type openaiMessage struct {
	Role       string                 `json:"role"`
	Content    string                 `json:"content,omitempty"`
	ToolCalls  []openaiToolCall       `json:"tool_calls,omitempty"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	Name       string                 `json:"name,omitempty"`
}

type openaiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func runOpenAI(ctx context.Context, a *APIAgent, opt RunOptions, hc *http.Client, maxSteps int) error {
	url := strings.TrimSuffix(a.BaseURL, "/") + "/chat/completions"
	messages := []openaiMessage{{Role: "system",
		Content: "你是 agentor 编排的 coding agent，在指定的 git worktree 里完成任务。使用工具完成实际工作，完成后用一句话总结。"}}
	messages = append(messages, openaiMessage{Role: "user", Content: opt.Prompt})

	for step := 1; step <= maxSteps; step++ {
		reqBody, _ := json.Marshal(map[string]any{
			"model":    a.Model,
			"messages": messages,
			"tools":    openaiToolSchemas(),
			"tool_choice": "auto",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+a.APIKey)

		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("engine: API agent 第 %d 步请求失败: %w", step, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("engine: API agent 第 %d 步 HTTP %d: %s", step, resp.StatusCode, truncate(string(body), 800))
		}
		var out struct {
			Choices []struct {
				Message openaiMessage `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return fmt.Errorf("engine: API 响应解析失败: %w", err)
		}
		if len(out.Choices) == 0 {
			return fmt.Errorf("engine: API 响应没有 choices")
		}
		msg := out.Choices[0].Message
		messages = append(messages, msg)
		logf(opt.Out, "[api-agent] 第 %d 步：%s", step, firstLine(msg.Content))

		if len(msg.ToolCalls) == 0 {
			logf(opt.Out, "[api-agent] 完成：%s", msg.Content)
			return nil
		}
		for _, tc := range msg.ToolCalls {
			var args map[string]any
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
			logf(opt.Out, "[api-agent] 第 %d 步工具调用：%s(%s)", step, tc.Function.Name, joinArgs(args))
			result := execTool(opt.Dir, tc.Function.Name, args)
			logf(opt.Out, "[api-agent] 工具结果：%s", truncate(result, 600))
			messages = append(messages, openaiMessage{
				Role: "tool", ToolCallID: tc.ID, Content: truncate(result, maxToolResultChars),
			})
		}
	}
	return fmt.Errorf("engine: API agent 超过 %d 步仍未完成（可调 maxsteps）", maxSteps)
}

func openaiToolSchemas() []map[string]any {
	out := make([]map[string]any, 0, 4)
	for _, t := range apiTools() {
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.Schema,
			},
		})
	}
	return out
}

// ---------- Anthropic Messages ----------

type anthropicContentBlock struct {
	Type         string         `json:"type"` // text | tool_use | tool_result
	Text         string         `json:"text,omitempty"`
	ID           string         `json:"id,omitempty"`
	Name         string         `json:"name,omitempty"`
	Input        map[string]any `json:"input,omitempty"`
	ToolUseID    string         `json:"tool_use_id,omitempty"`
	Content      string         `json:"content,omitempty"`
	IsError      bool           `json:"is_error,omitempty"`
}

func runAnthropic(ctx context.Context, a *APIAgent, opt RunOptions, hc *http.Client, maxSteps int) error {
	url := strings.TrimSuffix(a.BaseURL, "/") + "/messages"
	type anMsg struct {
		Role    string                `json:"role"` // user | assistant
		Content []anthropicContentBlock `json:"content"`
	}
	messages := []anMsg{{Role: "user", Content: []anthropicContentBlock{{Type: "text", Text: opt.Prompt}}}}

	for step := 1; step <= maxSteps; step++ {
		reqBody, _ := json.Marshal(map[string]any{
			"model":      a.Model,
			"max_tokens": 4096,
			"system":     "你是 agentor 编排的 coding agent，在指定的 git worktree 里完成任务。使用工具完成实际工作，完成后用一句话总结。",
			"messages":   messages,
			"tools":      anthropicToolSchemas(),
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", a.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")

		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("engine: API agent 第 %d 步请求失败: %w", step, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("engine: API agent 第 %d 步 HTTP %d: %s", step, resp.StatusCode, truncate(string(body), 800))
		}
		var out struct {
			Content []anthropicContentBlock `json:"content"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return fmt.Errorf("engine: API 响应解析失败: %w", err)
		}

		assistant := anMsg{Role: "assistant", Content: out.Content}
		messages = append(messages, assistant)

		hasToolUse := false
		for _, b := range out.Content {
			if b.Type == "text" {
				logf(opt.Out, "[api-agent] 第 %d 步：%s", step, firstLine(b.Text))
			}
		}
		for _, b := range out.Content {
			if b.Type != "tool_use" {
				continue
			}
			hasToolUse = true
			logf(opt.Out, "[api-agent] 第 %d 步工具调用：%s(%s)", step, b.Name, joinArgs(b.Input))
			result := execTool(opt.Dir, b.Name, b.Input)
			logf(opt.Out, "[api-agent] 工具结果：%s", truncate(result, 600))
			// 工具结果以 user 消息 + tool_result 块回喂
			userBlocks := []anthropicContentBlock{{
				Type: "tool_result", ToolUseID: b.ID,
				Content: truncate(result, maxToolResultChars),
			}}
			messages = append(messages, anMsg{Role: "user", Content: userBlocks})
		}
		if !hasToolUse {
			logf(opt.Out, "[api-agent] 完成")
			return nil
		}
	}
	return fmt.Errorf("engine: API agent 超过 %d 步仍未完成（可调 maxsteps）", maxSteps)
}

func anthropicToolSchemas() []map[string]any {
	out := make([]map[string]any, 0, 4)
	for _, t := range apiTools() {
		out = append(out, map[string]any{
			"name": t.Name, "description": t.Description, "input_schema": t.Schema,
		})
	}
	return out
}

// ---------- 解析与展示 ----------

// ParseAPIAgentSpec 解析 daemon -apiagent 参数：
//
//	name=protocol:model:baseURL
//
// 协议与模型名一般不含冒号，而 baseURL 取剩余全部（可含 "://" 与端口），
// 例如 "deepseek=openai:deepseek-chat:https://api.deepseek.com/v1" 或
// "claude-api=anthropic:claude-sonnet-4-20250514:https://api.anthropic.com/v1"。
// MaxSteps 不进入规格字符串（默认 20），需要时在代码/后续配置中调整。
func ParseAPIAgentSpec(s string) (APIAgent, error) {
	name, rest, ok := strings.Cut(s, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" || strings.TrimSpace(rest) == "" {
		return APIAgent{}, fmt.Errorf("API agent 规格 %q 无效，格式应为 name=protocol:model:baseURL", s)
	}
	proto, tail, ok := strings.Cut(rest, ":")
	if !ok {
		return APIAgent{}, fmt.Errorf("API agent 规格 %q 无效：缺少协议", s)
	}
	model, baseURL, ok := strings.Cut(tail, ":")
	if !ok || model == "" || baseURL == "" {
		return APIAgent{}, fmt.Errorf("API agent 规格 %q 无效：需要 protocol:model:baseURL", s)
	}
	ag := APIAgent{
		Name:     name,
		Protocol: APIProtocol(strings.ToLower(strings.TrimSpace(proto))),
		Model:    strings.TrimSpace(model),
		BaseURL:  baseURL, // 剩余全部（含 :// 与端口）
	}
	if ag.Protocol != ProtoOpenAI && ag.Protocol != ProtoAnthropic {
		return APIAgent{}, fmt.Errorf("API agent %q 协议 %q 无效（支持 openai / anthropic）", name, ag.Protocol)
	}
	return ag, nil
}

// APIAgentInfo 是 APIAgent 的对外只读视图。
type APIAgentInfo struct {
	Name      string   `json:"name"`
	Protocol  string   `json:"protocol"`
	BaseURL   string   `json:"baseUrl"`
	Model     string   `json:"model"`
	MaxSteps  int      `json:"maxSteps"`
	HasKey    bool     `json:"hasKey"`
	Available bool     `json:"available"`
	Desc      string   `json:"desc"`
}

// Info 返回对外视图（API key 永不上传）。
func (a *APIAgent) Info() APIAgentInfo {
	return APIAgentInfo{
		Name: a.Name, Protocol: string(a.Protocol), BaseURL: a.BaseURL,
		Model: a.Model, MaxSteps: a.MaxSteps, HasKey: a.APIKey != "",
		Available: a.APIKey != "", Desc: a.Desc,
	}
}

// EnvKeyName 返回该 agent 的专用 API key 环境变量名（AGENTOR_<NAME>_API_KEY）。
func (a *APIAgent) EnvKeyName() string {
	return "AGENTOR_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(a.Name)) + "_API_KEY"
}

// truncate 截断长文本到 max 字符（保留首尾各一段）。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	half := max / 2
	return s[:half] + "\n…（截断）\n" + s[len(s)-half:]
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func joinArgs(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	var sb strings.Builder
	for k, v := range args {
		s := fmt.Sprintf("%v", v)
		if len(s) > 120 {
			s = s[:120] + "…"
		}
		sb.WriteString(k + "=" + s + " ")
	}
	return strings.TrimSpace(sb.String())
}
