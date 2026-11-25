// agentorctl — agentor headless daemon 的命令行客户端。
//
//	agentorctl list                列出所有任务
//	agentorctl status <id>         查看单个任务
//	agentorctl tail <id>           跟踪任务实时输出（SSE）
//	agentorctl start <id>          启动任务
//	agentorctl stop <id>           停止任务
//	agentorctl diff <id>           查看任务 diff（评审入口）
//	agentorctl review <id>         查看评审结论
//	agentorctl review <id> approve|reject [-n 备注]   提交评审
//	agentorctl merge <id>          把任务分支合并回 main
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"agentor/engine"
)

func defaultCTLAddr() string {
	a := strings.TrimSpace(os.Getenv("AGENTOR_ADDR"))
	a = strings.TrimPrefix(a, "http://")
	a = strings.TrimPrefix(a, "https://")
	a = strings.TrimSuffix(a, "/")
	if a == "" {
		return "127.0.0.1:18080"
	}
	return a
}

var addr = flag.String("addr", defaultDaemonAddrEnv(), "agentord 地址（默认 AGENTOR_ADDR 或 127.0.0.1:18080）")

func defaultDaemonAddrEnv() string { return defaultCTLAddr() }

func main() {
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	base := "http://" + *addr
	switch args[0] {
	case "hook", "hooks":
		if err := engine.RunHookCLI(args); err != nil {
			fatal(err)
		}
	case "notify":
		ctlSessionsNotify(base, args[1:])
	case "set-status":
		ctlTopSetStatus(base, args[1:])
	case "list":
		cmdList(base)
	case "agents":
		cmdAgents(base)
	case "create":
		need(args, 2)
		cmdCreate(base, args[1:])
	case "sessions":
		cmdSessions(base, args[1:])
	case "status":
		need(args, 2)
		cmdStatus(base, args[1])
	case "tail":
		need(args, 2)
		cmdTail(base, args[1])
	case "start":
		need(args, 2)
		cmdPost(base, args[1], "/start")
	case "stop":
		need(args, 2)
		cmdPost(base, args[1], "/stop")
	case "diff":
		need(args, 2)
		cmdDiff(base, args[1])
	case "review":
		need(args, 2)
		cmdReview(base, args[1:])
	case "merge":
		need(args, 2)
		cmdMerge(base, args[1])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "agentorctl: 未知命令 %q\n\n", args[0])
		usage()
		os.Exit(2)
	}
}

func need(args []string, n int) {
	if len(args) < n {
		fmt.Fprintf(os.Stderr, "agentorctl: %s 缺少参数\n", args[0])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `用法:
  agentorctl agents               列出已注册 agent（含可用性）
  agentorctl create <名称> -agent <agent> -p "<prompt>" [-branch <分支>]   创建任务
  agentorctl list                列出所有任务
  agentorctl status <id>         查看单个任务
  agentorctl tail <id>           跟踪任务实时输出（Ctrl+C 退出）
  agentorctl start <id>          启动任务
  agentorctl stop <id>           停止任务
  agentorctl diff <id>           查看任务 diff（评审入口）
  agentorctl review <id>         查看评审结论
  agentorctl review <id> approve|reject [-n 备注]   提交评审
  agentorctl merge <id>          把任务分支合并回 main

  agentorctl sessions ...          管理交互式终端工作区
  agentorctl notify [-title T] <msg>   向当前/指定工作区发通知
  agentorctl set-status [text]         更新工作区侧栏状态标签
  agentorctl hooks <status|install|uninstall>  配置 Claude Code / Codex Hook
  agentorctl hook <claude|codex|report>        Agent Hook 回调入口

全局参数:
  -addr 127.0.0.1:18080   agentord 地址（默认读取 AGENTOR_ADDR）
`)
}

type taskJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Branch   string `json:"branch"`
	Dir      string `json:"dir"`
	Status   string `json:"status"`
	ExitCode int    `json:"exitCode"`
	Review   struct {
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	} `json:"review"`
}

func reviewMark(r struct {
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}) string {
	switch r.Verdict {
	case "approved":
		return "✔ 已通过"
	case "rejected":
		return "✘ 已打回"
	default:
		return "— 未评审"
	}
}

// cmdAgents 列出 daemon 注册的 agent。
func cmdAgents(base string) {
	var agents []struct {
		Name      string   `json:"name"`
		Bin       string   `json:"bin"`
		Args      []string `json:"args"`
		Desc      string   `json:"desc"`
		Available bool     `json:"available"`
	}
	getJSON(base+"/api/agents", &agents)
	if len(agents) == 0 {
		fmt.Println("（无注册 agent）")
		return
	}
	fmt.Printf("%-10s %-6s %s\n", "名称", "可用", "说明")
	for _, a := range agents {
		avail := "✗"
		if a.Available {
			avail = "✔"
		}
		line := fmt.Sprintf("%-10s %-6s %s（%s", a.Name, avail, a.Desc, a.Bin)
		if len(a.Args) > 0 {
			line += " " + strings.Join(a.Args, " ")
		}
		line += "）"
		fmt.Println(line)
	}
}

// cmdCreate 通过 daemon 创建任务（真实 agent 接入入口）。
// 用法：agentorctl create <名称> -agent <agent> -p "<prompt>" [-branch <分支>]
func cmdCreate(base string, args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "agentorctl: create 需要任务名称")
		os.Exit(2)
	}
	name := args[0]
	var agent, prompt, branch string
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "-agent":
			if i+1 < len(rest) {
				agent = rest[i+1]
				i++
			}
		case "-p":
			if i+1 < len(rest) {
				prompt = rest[i+1]
				i++
			}
		case "-branch":
			if i+1 < len(rest) {
				branch = rest[i+1]
				i++
			}
		}
	}
	if agent == "" || prompt == "" {
		fmt.Fprintln(os.Stderr, "agentorctl: create 需要 -agent <agent> 与 -p \"<prompt>\"")
		os.Exit(2)
	}
	body, _ := json.Marshal(map[string]string{
		"name": name, "prompt": prompt, "agent": agent, "branch": branch,
	})
	resp, err := http.Post(base+"/api/tasks", "application/json", bytes.NewReader(body))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("创建失败 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var t taskJSON
	_ = json.NewDecoder(resp.Body).Decode(&t)
	fmt.Printf("✔ 已创建 %s（%s，agent=%s，状态 %s）\n", t.ID, t.Name, agent, t.Status)
	fmt.Printf("  下一步：agentorctl start %s\n", t.ID)
}

func cmdList(base string) {
	var tasks []taskJSON
	getJSON(base+"/api/tasks", &tasks)
	if len(tasks) == 0 {
		fmt.Println("（无任务）")
		return
	}
	fmt.Printf("%-8s %-16s %-14s %-10s %-8s %-10s\n", "ID", "名称", "分支", "状态", "退出码", "评审")
	for _, t := range tasks {
		fmt.Printf("%-8s %-16s %-14s %-10s %-8d %-10s\n", t.ID, t.Name, t.Branch, t.Status, t.ExitCode, reviewMark(t.Review))
	}
}

func cmdStatus(base, id string) {
	var t taskJSON
	getJSON(base+"/api/tasks/"+id, &t)
	fmt.Printf("ID:       %s\n名称:     %s\n分支:     %s\nworktree: %s\n状态:     %s\n退出码:   %d\n评审:     %s\n",
		t.ID, t.Name, t.Branch, t.Dir, t.Status, t.ExitCode, reviewMark(t.Review))
	if t.Review.Note != "" {
		fmt.Printf("评审备注: %s\n", t.Review.Note)
	}
}

// cmdDiff 拉取并打印任务的 diff（评审入口）。
func cmdDiff(base, id string) {
	var d struct {
		TaskID string `json:"taskId"`
		Branch string `json:"branch"`
		Files  []struct {
			Path string `json:"path"`
			Add  int    `json:"add"`
			Del  int    `json:"del"`
		} `json:"files"`
		Add  int    `json:"add"`
		Del  int    `json:"del"`
		Text string `json:"text"`
		Err  string `json:"err"`
	}
	getJSON(base+"/api/tasks/"+id+"/diff", &d)
	fmt.Printf("%s 相对 main 的改动（%s）:\n", d.TaskID, d.Branch)
	if d.Err != "" {
		fmt.Printf("采集异常: %s\n", d.Err)
	}
	if len(d.Files) == 0 {
		fmt.Println("（无改动）")
		return
	}
	for _, f := range d.Files {
		fmt.Printf("  %+5d  %-5d  %s\n", f.Add, f.Del, f.Path)
	}
	fmt.Printf("  合计 +%d -%d\n\n", d.Add, d.Del)
	if d.Text != "" {
		fmt.Print(d.Text)
	} else {
		fmt.Println("（diff 文本为空，可能是二进制或未跟踪文件未读取）")
	}
}

// cmdReview 无结论参数时查看当前评审；有则提交。
func cmdReview(base string, args []string) {
	id := args[0]
	if len(args) == 1 {
		var r struct {
			Verdict string `json:"verdict"`
			Note    string `json:"note"`
		}
		getJSON(base+"/api/tasks/"+id+"/review", &r)
		fmt.Printf("%s 评审: %s\n", id, reviewMark(r))
		if r.Note != "" {
			fmt.Printf("备注: %s\n", r.Note)
		}
		return
	}
	verdict := args[1]
	var note string
	rest := args[2:]
	for i := 0; i < len(rest); i++ {
		if rest[i] == "-n" && i+1 < len(rest) {
			note = rest[i+1]
			i++
		}
	}
	body, _ := json.Marshal(map[string]string{"verdict": verdict, "note": note})
	resp, err := http.Post(base+"/api/tasks/"+id+"/review", "application/json", bytes.NewReader(body))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var r struct {
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&r)
	fmt.Printf("%s 评审已更新: %s\n", id, reviewMark(r))
	if r.Note != "" {
		fmt.Printf("备注: %s\n", r.Note)
	}
}

// cmdMerge 把任务分支合并回 main。
func cmdMerge(base, id string) {
	var t taskJSON
	getJSON(base+"/api/tasks/"+id, &t)
	resp, err := http.Post(base+"/api/tasks/"+id+"/merge", "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("合并失败 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var m struct {
		Merged string `json:"merged"`
		Output string `json:"output"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	fmt.Printf("✔ %s 已合并回 main\n", m.Merged)
	if m.Output != "" {
		fmt.Println(m.Output)
	}
}

func cmdPost(base, id, action string) {
	resp, err := http.Post(base+"/api/tasks/"+id+action, "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("%s %s 失败 HTTP %d: %s", action[1:], id, resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var t taskJSON
	_ = json.NewDecoder(resp.Body).Decode(&t)
	fmt.Printf("%s %s -> %s\n", action[1:], id, t.Status)
}

// cmdTail 解析 SSE 流，把 output 事件的内容打印到 stdout。
func cmdTail(base, id string) {
	resp, err := http.Get(base + "/api/tasks/" + id + "/stream")
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")
			var ev map[string]any
			if json.Unmarshal([]byte(data), &ev) == nil {
				if ev["id"] != nil { // snapshot/exit 事件：打印状态
					fmt.Fprintf(os.Stderr, "[%s] %s (exit=%v)\n", ev["id"], ev["status"], ev["exitCode"])
					if ev["status"] == "done" || ev["status"] == "failed" {
						return
					}
					continue
				}
			}
			// output 事件：原始文本块
			fmt.Print(data)
		}
	}
	if err := sc.Err(); err != nil {
		fatal(err)
	}
}

func getJSON(url string, v any) {
	resp, err := http.Get(url)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "agentorctl:", err)
	os.Exit(1)
}
