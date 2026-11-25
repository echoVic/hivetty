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

// cmdSessions 处理 `agentorctl sessions ...` 子命令。
func cmdSessions(base string, args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: agentorctl sessions new|list|attach|term|diff|merge|archive|rename|status|notify|read")
		os.Exit(2)
	}
	switch args[0] {
	case "new":
		ctlSessionsNew(base, args[1:])
	case "list":
		ctlSessionsList(base)
	case "attach":
		if len(args) < 2 {
			fatal(fmt.Errorf("attach 需要 <sid> [tid]"))
		}
		tid := "agent"
		if len(args) >= 3 {
			tid = args[2]
		}
		ctlSessionsAttach(base, args[1], tid)
	case "term":
		if len(args) < 2 {
			fatal(fmt.Errorf("term 需要 <sid>"))
		}
		ctlSessionsTerm(base, args[1])
	case "diff":
		if len(args) < 2 {
			fatal(fmt.Errorf("diff 需要 <sid>"))
		}
		ctlSessionsDiff(base, args[1])
	case "merge":
		if len(args) < 2 {
			fatal(fmt.Errorf("merge 需要 <sid>"))
		}
		ctlSessionsMerge(base, args[1])
	case "archive":
		if len(args) < 2 {
			fatal(fmt.Errorf("archive 需要 <sid>"))
		}
		ctlSessionsArchive(base, args[1])
	case "rename":
		sid, rest, ok := resolveSessionArg(args[1:], true)
		if !ok || len(rest) == 0 {
			fatal(fmt.Errorf("rename 需要 [<sid>] <name>（在 agentor 终端内可省略 <sid>）"))
		}
		ctlSessionsPatch(base, sid, map[string]string{"name": strings.Join(rest, " ")})
	case "status":
		sid, rest, ok := resolveSessionArg(args[1:], false)
		if !ok {
			fatal(fmt.Errorf("status 需要 [<sid>] [text]（在 agentor 终端内可省略 <sid>）"))
		}
		ctlSessionsPatch(base, sid, map[string]string{"status_text": strings.Join(rest, " ")})
	case "notify":
		ctlSessionsNotify(base, args[1:])
	case "read":
		sid, _, ok := resolveSessionArg(args[1:], false)
		if !ok {
			fatal(fmt.Errorf("read 需要 [<sid>]（在 agentor 终端内可省略 <sid>）"))
		}
		ctlSessionsRead(base, sid)
	default:
		fmt.Fprintf(os.Stderr, "未知 sessions 子命令 %q\n", args[0])
		os.Exit(2)
	}
}

type sessionView struct {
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

func ctlSessionsList(base string) {
	var ss []sessionView
	getJSON(base+"/api/v1/sessions", &ss)
	if len(ss) == 0 {
		fmt.Println("（无 v3 会话）")
		return
	}
	fmt.Printf("%-10s %-14s %-9s %-16s %-8s %-8s %-6s %-12s %s\n", "ID", "名称", "类型", "分支", "agent", "状态", "终端", "端口", "未读/状态")
	for _, s := range ss {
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

func ctlSessionsNew(base string, args []string) {
	fs := flag.NewFlagSet("sessions new", flag.ExitOnError)
	var (
		name   = fs.String("name", "", "会话名")
		agent  = fs.String("agent", "shell", "agent 名（shell / claude / codex / demo …）")
		kind   = fs.String("kind", "", "会话类型：local | worktree（空则自动）")
		dir    = fs.String("dir", "", "工作目录（仅 local 会话）")
		branch = fs.String("branch", "", "分支（空则自动）")
		prompt = fs.String("prompt", "", "初始 prompt（bracketed paste 预填，不自动回车）")
	)
	_ = fs.Parse(args)
	body, _ := json.Marshal(map[string]string{
		"name": *name, "agent": *agent, "kind": *kind, "dir": *dir, "branch": *branch, "prompt": *prompt,
	})
	resp, err := http.Post(base+"/api/v1/sessions", "application/json", strings.NewReader(string(body)))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var s sessionView
	_ = json.NewDecoder(resp.Body).Decode(&s)
	fmt.Printf("✔ 会话 %s（kind=%s，agent=%s，branch=%s，dir=%s）\n", s.ID, s.Kind, s.Agent, s.Branch, s.Dir)
	fmt.Printf("  attach: agentorctl sessions attach %s\n", s.ID)
}

func ctlSessionsPatch(base, sid string, payload map[string]string) {
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPatch, base+"/api/v1/sessions/"+sid, bytes.NewReader(body))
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
	var s sessionView
	_ = json.NewDecoder(resp.Body).Decode(&s)
	fmt.Printf("✔ %s（name=%q, status=%q）\n", s.ID, s.Name, s.StatusText)
}

func resolveSessionArg(args []string, needText bool) (sid string, rest []string, ok bool) {
	if len(args) > 0 && strings.HasPrefix(args[0], "s-") {
		return args[0], args[1:], true
	}
	if envSID := strings.TrimSpace(os.Getenv("AGENTOR_SESSION_ID")); envSID != "" {
		if needText && len(args) == 0 {
			return "", nil, false
		}
		return envSID, args, true
	}
	if len(args) > 0 && !needText {
		return args[0], args[1:], true
	}
	return "", nil, false
}

func ctlTopSetStatus(base string, args []string) {
	fs := flag.NewFlagSet("set-status", flag.ExitOnError)
	sidFlag := fs.String("sid", "", "工作区 ID（默认 AGENTOR_SESSION_ID）")
	_ = fs.Parse(args)
	rest := fs.Args()
	sid := strings.TrimSpace(*sidFlag)
	if sid == "" {
		sid = strings.TrimSpace(os.Getenv("AGENTOR_SESSION_ID"))
	}
	if sid == "" {
		fatal(fmt.Errorf("set-status 需要 -sid <sid> 或处于 agentor 终端内"))
	}
	ctlSessionsPatch(base, sid, map[string]string{"status_text": strings.Join(rest, " ")})
}

func ctlSessionsNotify(base string, args []string) {
	fs := flag.NewFlagSet("sessions notify", flag.ExitOnError)
	title := fs.String("title", "", "通知标题")
	sidFlag := fs.String("sid", "", "工作区 ID（默认 AGENTOR_SESSION_ID）")
	_ = fs.Parse(args)
	rest := fs.Args()
	sid := strings.TrimSpace(*sidFlag)
	var msgArgs []string
	if sid != "" {
		msgArgs = rest
	} else {
		var ok bool
		sid, msgArgs, ok = resolveSessionArg(rest, true)
		if !ok && len(rest) >= 2 {
			sid, msgArgs, ok = rest[0], rest[1:], true
		}
		if !ok {
			fatal(fmt.Errorf("notify 需要 [<sid>] <message>（或在 agentor 终端内直接传 <message>）"))
		}
	}
	msg := strings.Join(msgArgs, " ")
	body, _ := json.Marshal(map[string]string{"title": *title, "body": msg})
	resp, err := http.Post(base+"/api/v1/sessions/"+sid+"/notify", "application/json", bytes.NewReader(body))
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已向 %s 发送通知\n", sid)
}

func ctlSessionsRead(base, sid string) {
	resp, err := http.Post(base+"/api/v1/sessions/"+sid+"/read", "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已清除 %s 未读标记\n", sid)
}

func ctlSessionsTerm(base, sid string) {
	resp, err := http.Post(base+"/api/v1/sessions/"+sid+"/terminals", "application/json", bytes.NewReader([]byte(`{"role":"shell"}`)))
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
	fmt.Printf("✔ 已开终端 %s，attach: agentorctl sessions attach %s %s\n", tm.ID, sid, tm.ID)
}

func ctlSessionsDiff(base, sid string) {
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
	getJSON(base+"/api/v1/sessions/"+sid+"/diff", &d)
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

func ctlSessionsMerge(base, sid string) {
	resp, err := http.Post(base+"/api/v1/sessions/"+sid+"/merge", "application/json", nil)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	var m struct {
		Merged string `json:"merged"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&m)
	fmt.Printf("✔ %s 已合并回 main\n", m.Merged)
}

func ctlSessionsArchive(base, sid string) {
	req, _ := http.NewRequest(http.MethodDelete, base+"/api/v1/sessions/"+sid, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fatal(fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b))))
	}
	fmt.Printf("✔ 已归档 %s\n", sid)
}

// ctlSessionsAttach 把本地终端设为 raw 模式，通过 WS 透明转发到会话指定 PTY。
// 脱离键 Ctrl-\ (0x1c) 断开连接但不杀进程。
func ctlSessionsAttach(base, sid, tid string) {
	if tid == "" {
		tid = "agent"
	}
	wsURL := strings.Replace(base, "http://", "ws://", 1) +
		"/api/v1/sessions/" + sid + "/terminals/" + tid + "/ws"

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
