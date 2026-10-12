// Package client 是 agentor headless daemon（agentord）的 REST/SSE 客户端。
// GUI（MyGo）、CLI 之外的任何前端都通过它驱动同一套编排语义：
// 任务生命周期、实时输出流、diff 评审与合并。
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Task 是任务对外视图（与 daemon 的 taskJSON 对齐）。
type Task struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Branch   string `json:"branch"`
	Dir      string `json:"dir"`
	Agent    string `json:"agent,omitempty"`
	Status   string `json:"status"`
	ExitCode int    `json:"exitCode"`
	Review   Review `json:"review"`
}

// Review 是一次评审结论。
type Review struct {
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

// Agent 是 daemon 注册的 agent 适配器（真实 CLI coding agent 的配置视图）。
type Agent struct {
	Name      string   `json:"name"`
	Bin       string   `json:"bin"`
	Args      []string `json:"args"`
	Desc      string   `json:"desc"`
	Available bool     `json:"available"`
}

// DiffFile 是一个改动的文件及其完整 diff 内容（供 GUI 逐文件预览）。
type DiffFile struct {
	Path    string `json:"path"`
	Add     int    `json:"add"`
	Del     int    `json:"del"`
	Content string `json:"content"`
}

// Diff 是任务 diff 采集结果。
type Diff struct {
	TaskID string     `json:"taskId"`
	Branch string     `json:"branch"`
	Files  []DiffFile `json:"files"`
	Add    int        `json:"add"`
	Del    int        `json:"del"`
	Text   string     `json:"text"`
	Err    string     `json:"err"`
}

// Client 是 daemon 的 HTTP 客户端，所有方法线程安全。
type Client struct {
	Base string
	HTTP *http.Client
}

// New 创建客户端，base 形如 "127.0.0.1:18080"（自动补 http://）。
func New(base string) *Client {
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &Client{
		Base: strings.TrimSuffix(base, "/"),
		HTTP: &http.Client{Timeout: 10 * time.Second},
	}
}

// Health 检查 daemon 是否存活，返回健康信息。
func (c *Client) Health() (map[string]any, error) {
	var v map[string]any
	err := c.getJSON("/healthz", &v)
	return v, err
}

// List 返回全部任务。
func (c *Client) List() ([]Task, error) {
	var tasks []Task
	err := c.getJSON("/api/tasks", &tasks)
	return tasks, err
}

// Agents 返回 daemon 已注册的 agent 列表（含可用性探测）。
func (c *Client) Agents() ([]Agent, error) {
	var agents []Agent
	err := c.getJSON("/api/agents", &agents)
	return agents, err
}

// CreateTask 通过 daemon 创建任务（真实 agent 接入入口）：
// 自动创建独立 worktree 并登记任务（pending），随后由 Start 启动。
// branch 为空时 daemon 自动生成 feat/<id>。
func (c *Client) CreateTask(name, prompt, agent, branch string) (Task, error) {
	body := map[string]string{
		"name": name, "prompt": prompt, "agent": agent, "branch": branch,
	}
	var t Task
	err := c.postJSON("/api/tasks", body, &t)
	return t, err
}

// State 返回单个任务。
func (c *Client) State(id string) (Task, error) {
	var t Task
	err := c.getJSON("/api/tasks/"+id, &t)
	return t, err
}

// Start / Stop 控制任务生命周期。
func (c *Client) Start(id string) error { return c.postJSON("/api/tasks/"+id+"/start", nil, nil) }
func (c *Client) Stop(id string) error  { return c.postJSON("/api/tasks/"+id+"/stop", nil, nil) }

// Diff 采集任务相对 main 的改动。
func (c *Client) Diff(id string) (Diff, error) {
	var d Diff
	err := c.getJSON("/api/tasks/"+id+"/diff", &d)
	return d, err
}

// Review 返回任务当前评审结论。
func (c *Client) Review(id string) (Review, error) {
	var r Review
	err := c.getJSON("/api/tasks/"+id+"/review", &r)
	return r, err
}

// SetReview 提交评审结论（verdict: approve / reject）。
func (c *Client) SetReview(id, verdict, note string) (Review, error) {
	var r Review
	err := c.postJSON("/api/tasks/"+id+"/review",
		map[string]string{"verdict": verdict, "note": note}, &r)
	return r, err
}

// Merge 把任务分支合并回 main，返回合并输出。
func (c *Client) Merge(id string) (string, error) {
	var m struct {
		Merged string `json:"merged"`
		Output string `json:"output"`
	}
	err := c.postJSON("/api/tasks/"+id+"/merge", nil, &m)
	if err != nil {
		return "", err
	}
	return m.Output, nil
}

// Tail 订阅任务的 SSE 流并在独立 goroutine 中回调：
//   - onSnapshot：连接建立时的状态快照
//   - onOutput：输出块（首个块为历史累积）
//   - onExit：任务退出（含退出码），随后流关闭
//   - onErr：连接或协议错误（流正常结束时 onExit 已被调用）
//
// ctx 取消或 daemon 关闭连接时返回。
// 注意：SSE 的 data 字段可以跨多行（daemon 把整块输出放进一个字段），
// 必须累积 "data: " 行直到空行再组装，不能逐行单独处理。
func (c *Client) Tail(ctx context.Context, id string,
	onSnapshot func(Task), onOutput func([]byte), onExit func(Task), onErr func(error)) {

	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/api/tasks/"+id+"/stream", nil)
		if err != nil {
			onErr(err)
			return
		}
		// SSE 是长连接：不能用带 Timeout 的共享 client（读 body 会超时），
		// 用独立 client，生命周期完全由 ctx 控制。
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			onErr(err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			onErr(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
			return
		}

		var cur Task
		var event, data string
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				// 空行 = 一个 SSE 事件结束
				if data != "" {
					switch event {
					case "snapshot":
						if json.Unmarshal([]byte(data), &cur) == nil {
							onSnapshot(cur)
						}
					case "output":
						onOutput([]byte(data))
					case "exit":
						if json.Unmarshal([]byte(data), &cur) == nil {
							onExit(cur)
						}
						return
					}
				}
				event, data = "", ""
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				event = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				if data != "" {
					data += "\n"
				}
				data += strings.TrimPrefix(line, "data: ")
			}
		}
		if err := sc.Err(); err != nil {
			onErr(err)
			return
		}
		// 流被服务端关闭但未收到 exit：按当前状态收尾
		if cur.ID != "" {
			onExit(cur)
		}
	}()
}

// ---------- 内部工具 ----------

func (c *Client) getJSON(path string, v any) error {
	resp, err := c.HTTP.Get(c.Base + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (c *Client) postJSON(path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	resp, err := c.HTTP.Post(c.Base+path, "application/json", rd)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
