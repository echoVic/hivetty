package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

// cmdWorkspaces 处理 `hivettyctl workspaces|ws ...` 子命令。
func cmdWorkspaces(base string, args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: hivettyctl workspaces new|list|attach|term|diff|merge|archive|rename|status|notify|read")
		os.Exit(2)
	}
	switch args[0] {
	case "new":
		ctlWorkspacesNew(base, args[1:])
	case "list":
		ctlWorkspacesList(base)
	case "attach":
		if len(args) < 2 {
			fatal(fmt.Errorf("attach 需要 <wid> [tid]"))
		}
		tid := "agent"
		if len(args) >= 3 {
			tid = args[2]
		}
		ctlWorkspacesAttach(base, args[1], tid)
	case "term":
		if len(args) < 2 {
			fatal(fmt.Errorf("term 需要 <wid>"))
		}
		ctlWorkspacesTerm(base, args[1])
	case "diff":
		if len(args) < 2 {
			fatal(fmt.Errorf("diff 需要 <wid>"))
		}
		ctlWorkspacesDiff(base, args[1])
	case "merge":
		if len(args) < 2 {
			fatal(fmt.Errorf("merge 需要 <wid>"))
		}
		ctlWorkspacesMerge(base, args[1])
	case "archive":
		if len(args) < 2 {
			fatal(fmt.Errorf("archive 需要 <wid>"))
		}
		ctlWorkspacesArchive(base, args[1])
	case "rename":
		wid, rest, ok := resolveWorkspaceArg(args[1:], true)
		if !ok || len(rest) == 0 {
			fatal(fmt.Errorf("rename 需要 [<wid>] <name>（在 hivetty 终端内可省略 <wid>）"))
		}
		ctlWorkspacesPatch(base, wid, map[string]string{"name": strings.Join(rest, " ")})
	case "status":
		wid, rest, ok := resolveWorkspaceArg(args[1:], false)
		if !ok {
			fatal(fmt.Errorf("status 需要 [<wid>] [text]（在 hivetty 终端内可省略 <wid>）"))
		}
		ctlWorkspacesPatch(base, wid, map[string]string{"status_text": strings.Join(rest, " ")})
	case "notify":
		ctlWorkspacesNotify(base, args[1:])
	case "read":
		wid, _, ok := resolveWorkspaceArg(args[1:], false)
		if !ok {
			fatal(fmt.Errorf("read 需要 [<wid>]（在 hivetty 终端内可省略 <wid>）"))
		}
		ctlWorkspacesRead(base, wid)
	default:
		fmt.Fprintf(os.Stderr, "未知 workspaces 子命令 %q\n", args[0])
		os.Exit(2)
	}
}

type workspaceView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Branch      string `json:"branch"`
	Dir         string `json:"dir"`
	Cwd         string `json:"cwd"`
	Ports       []int  `json:"ports"`
	StatusText  string `json:"status_text"`
	UnreadCount int    `json:"unread_count"`
	Agent       string `json:"agent"`
	AgentState  string `json:"agent_state"`
	ReviewState string `json:"review_state"`
	Terminals   []struct {
		ID    string `json:"id"`
		Role  string `json:"role"`
		Title string `json:"title"`
	} `json:"terminals"`
}

func ctlWorkspacesList(base string) {
	var wsList []workspaceView
	getJSON(base+"/api/v1/workspaces", &wsList)
	if len(wsList) == 0 {
		fmt.Println("（无工作区）")
		return
	}
	fmt.Printf("%-10s %-14s %-9s %-16s %-8s %-8s %-6s %-12s %s\n", "ID", "名称", "类型", "分支", "agent", "状态", "终端", "端口", "未读/状态")
	for _, s := range wsList {
		kind := s.Kind
		if kind == "" {
			kind = "-"
		}
		st := s.AgentState
		if st == "" {
			st = "-"
		}
		var portStrs []string
		for _, p := range s.Ports {
			portStrs = append(portStrs, fmt.Sprintf(":%d", p))
		}
		portsCol := "-"
		if len(portStrs) > 0 {
			portsCol = strings.Join(portStrs, ",")
		}
		note := s.StatusText
		if s.UnreadCount > 0 {
			note = fmt.Sprintf("[%d未读] %s", s.UnreadCount, note)
		}
		if strings.TrimSpace(note) == "" {
			note = s.ReviewState
		}
		fmt.Printf("%-10s %-14s %-9s %-16s %-8s %-8s %-6d %-12s %s\n",
			s.ID, s.Name, kind, s.Branch, s.Agent, st, len(s.Terminals), portsCol, strings.TrimSpace(note))
	}
}

func ctlWorkspacesNew(base string, args []string) {
	fs := flag.NewFlagSet("workspaces new", flag.ExitOnError)
	var (
		name       = fs.String("name", "", "工作区名")
		agent      = fs.String("agent", "shell", "agent 名（shell / claude / codex / demo …）")
		kind       = fs.String("kind", "", "工作区类型：local | worktree（空则自动）")
		dir        = fs.String("dir", "", "工作目录（local 与 worktree 均支持指定项目路径）")
		branch     = fs.String("branch", "", "分支（空则自动）")
		baseBranch = fs.String("base", "", "worktree 基础分支（空则自动探测仓库默认主分支）")
		prompt     = fs.String("prompt", "", "初始 prompt（bracketed paste 预填，不自动回车）")
	)
	_ = fs.Parse(args)
	body, _ := json.Marshal(map[string]string{
		"name": *name, "agent": *agent, "kind": *kind, "dir": *dir, "branch": *branch, "base_branch": *baseBranch, "prompt": *prompt,
	})
	resp, err := http.Post(base+"/api/v1/workspaces", "application/json", strings.NewReader(string(body)))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var s workspaceView
	_ = json.NewDecoder(resp.Body).Decode(&s)
	fmt.Printf("✔ 工作区 %s（kind=%s，agent=%s，branch=%s，dir=%s）\n", s.ID, s.Kind, s.Agent, s.Branch, s.Dir)
	fmt.Printf("  attach: hivettyctl ws attach %s\n", s.ID)
}

func ctlWorkspacesPatch(base, wid string, payload map[string]string) {
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPatch, base+"/api/v1/workspaces/"+wid, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var s workspaceView
	_ = json.NewDecoder(resp.Body).Decode(&s)
	fmt.Printf("✔ %s（name=%q, status=%q）\n", s.ID, s.Name, s.StatusText)
}

func envWorkspaceID() string {
	return strings.TrimSpace(os.Getenv("HIVETTY_WORKSPACE_ID"))
}

func resolveWorkspaceArg(args []string, needText bool) (wid string, rest []string, ok bool) {
	if len(args) > 0 && strings.HasPrefix(args[0], "ws-") {
		return args[0], args[1:], true
	}
	if envWID := envWorkspaceID(); envWID != "" {
		if needText && len(args) == 0 {
			return "", nil, false
		}
		return envWID, args, true
	}
	if len(args) > 0 && !needText {
		return args[0], args[1:], true
	}
	return "", nil, false
}

func ctlTopSetStatus(base string, args []string) {
	fs := flag.NewFlagSet("set-status", flag.ExitOnError)
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	_ = fs.Parse(args)
	rest := fs.Args()
	wid := strings.TrimSpace(*widFlag)
	if wid == "" {
		wid = envWorkspaceID()
	}
	if wid == "" {
		fatal(fmt.Errorf("set-status 需要 -wid <wid> 或处于 hivetty 终端内"))
	}
	ctlWorkspacesPatch(base, wid, map[string]string{"status_text": strings.Join(rest, " ")})
}

func ctlWorkspacesNotify(base string, args []string) {
	fs := flag.NewFlagSet("workspaces notify", flag.ExitOnError)
	title := fs.String("title", "", "通知标题")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	_ = fs.Parse(args)
	rest := fs.Args()
	wid := strings.TrimSpace(*widFlag)
	var msgArgs []string
	if wid != "" {
		msgArgs = rest
	} else {
		var ok bool
		wid, msgArgs, ok = resolveWorkspaceArg(rest, true)
		if !ok && len(rest) >= 2 {
			wid, msgArgs, ok = rest[0], rest[1:], true
		}
		if !ok {
			fatal(fmt.Errorf("notify 需要 [<wid>] <message>（或在 hivetty 终端内直接传 <message>）"))
		}
	}
	msg := strings.Join(msgArgs, " ")
	body, _ := json.Marshal(map[string]string{"title": *title, "body": msg})
	resp, err := http.Post(base+"/api/v1/workspaces/"+wid+"/notify", "application/json", bytes.NewReader(body))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已向 %s 发送通知\n", wid)
}

func ctlWorkspacesRead(base, wid string) {
	resp, err := http.Post(base+"/api/v1/workspaces/"+wid+"/read", "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已清除 %s 未读标记\n", wid)
}

func ctlWorkspacesTerm(base, wid string) {
	resp, err := http.Post(base+"/api/v1/workspaces/"+wid+"/terminals", "application/json", bytes.NewReader([]byte(`{"role":"shell"}`)))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var tm struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tm)
	fmt.Printf("✔ 已开终端 %s，attach: hivettyctl ws attach %s %s\n", tm.ID, wid, tm.ID)
}

func ctlWorkspacesDiff(base, wid string) {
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
	}
	getJSON(base+"/api/v1/workspaces/"+wid+"/diff", &d)
	fmt.Printf("%s 改动（%s）:\n", d.TaskID, d.Branch)
	if len(d.Files) == 0 {
		fmt.Println("（无改动）")
		return
	}
	for _, f := range d.Files {
		fmt.Printf("  %+5d  %-5d  %s\n", f.Add, f.Del, f.Path)
	}
	fmt.Printf("  合计 +%d -%d\n\n%s", d.Add, d.Del, d.Text)
}

func ctlWorkspacesMerge(base, wid string) {
	resp, err := http.Post(base+"/api/v1/workspaces/"+wid+"/merge", "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var m struct {
		Merged     string `json:"merged"`
		BaseBranch string `json:"base_branch"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	target := m.BaseBranch
	if target == "" {
		target = "main"
	}
	fmt.Printf("✔ %s 已合并回 %s\n", m.Merged, target)
}

func ctlWorkspacesArchive(base, wid string) {
	req, _ := http.NewRequest(http.MethodDelete, base+"/api/v1/workspaces/"+wid, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已归档 %s\n", wid)
}

// ctlWorkspacesAttach 把本地终端设为 raw 模式，通过 WS 透明转发到工作区指定 PTY。
// 脱离键 Ctrl-\ (0x1c) 断开连接但不杀进程。
func ctlWorkspacesAttach(base, wid, tid string) {
	if tid == "" {
		tid = "agent"
	}
	wsURL := strings.Replace(base, "http://", "ws://", 1) +
		"/api/v1/workspaces/" + wid + "/terminals/" + tid + "/ws"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		fatal(err)
	}
	defer c.Close(websocket.StatusNormalClosure, "bye")
	c.SetReadLimit(8 << 20)

	// 进入 raw 模式
	fd := int(os.Stdin.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		fatal(err)
	}
	defer term.Restore(fd, oldState)

	// 监听 SIGWINCH → resize
	chWin := make(chan os.Signal, 1)
	signal.Notify(chWin, syscall.SIGWINCH)
	go func() {
		for range chWin {
			cols, rows, _ := term.GetSize(fd)
			if cols > 0 && rows > 0 {
				c.Write(ctx, websocket.MessageText, mustJSONMsg(map[string]any{
					"type": "resize", "cols": cols, "rows": rows,
				}))
			}
		}
	}()

	// 初始 resize
	if cols, rows, err := term.GetSize(fd); err == nil && cols > 0 {
		c.Write(ctx, websocket.MessageText, mustJSONMsg(map[string]any{
			"type": "resize", "cols": cols, "rows": rows,
		}))
	}

	done := make(chan error, 2)

	// stdin → WS input 帧
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				data := buf[:n]
				// 脱离键 Ctrl-\ (0x1c)
				if len(data) == 1 && data[0] == 0x1c {
					fmt.Fprint(os.Stderr, "\r\n[已 detach，agent 继续运行]\r\n")
					done <- nil
					return
				}
				c.Write(ctx, websocket.MessageText, mustJSONMsg(map[string]any{
					"type": "input", "data": string(data),
				}))
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()

	// WS → stdout
	go func() {
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				done <- err
				return
			}
			if typ == websocket.MessageBinary {
				os.Stdout.Write(data)
			} else {
				var msg map[string]any
				if json.Unmarshal(data, &msg) == nil {
					switch msg["type"] {
					case "exit":
						fmt.Fprintf(os.Stderr, "\r\n[agent 退出 code=%v]\r\n", msg["code"])
						done <- nil
						return
					}
				}
			}
		}
	}()

	<-done
}

func mustJSONMsg(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
