package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/coder/websocket"
	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/ctl"
	"golang.org/x/term"
)

// cmdWorkspaces 处理 `hivettyctl workspaces|ws ...` 子命令。
func cmdWorkspaces(base string, args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: hivettyctl workspaces new|list|attach|term|split|run|output|input|wait|resume|diff|merge|archive|rename|status|notify|read")
		os.Exit(2)
	}
	switch args[0] {
	case "new":
		ctlWorkspacesNew(base, args[1:])
	case "list":
		os.Exit(ctl.Run(base, append([]string{"ls"}, args[1:]...), os.Stdout, os.Stderr))
	case "split":
		os.Exit(ctl.Run(base, append([]string{"split"}, args[1:]...), os.Stdout, os.Stderr))
	case "run":
		os.Exit(ctl.Run(base, append([]string{"run"}, args[1:]...), os.Stdout, os.Stderr))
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
	case "output":
		ctlWorkspacesOutput(base, args[1:])
	case "input":
		ctlWorkspacesInput(base, args[1:])
	case "wait":
		ctlWorkspacesWait(base, args[1:])
	case "resume":
		ctlWorkspacesResume(base, args[1:])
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
		fs := flag.NewFlagSet("workspaces archive", flag.ExitOnError)
		deleteBranch := fs.Bool("delete-branch", false, "同时删除工作区的分支（分支没合并就不归档）")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fatal(fmt.Errorf("archive 需要 [-delete-branch] <wid>"))
		}
		ctlWorkspacesArchive(base, fs.Arg(0), *deleteBranch)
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

func ctlWorkspacesArchive(base, wid string, deleteBranch bool) {
	if deleteBranch {
		res, err := client.New(base).ArchiveMergedWorkspace(wid)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("✔ 已归档 %s\n", wid)
		if res.BranchError != "" {
			fatal(fmt.Errorf("分支没有删掉: %s", res.BranchError))
		}
		fmt.Printf("✔ 已删除分支 %s\n", res.DeletedBranch)
		return
	}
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

func ctlEvents(base string, args []string) {
	fs := flag.NewFlagSet("events", flag.ExitOnError)
	wid := fs.String("wid", "", "只订阅指定工作区 ID")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cli := client.New(base)
	ch, err := cli.SubscribeEvents(ctx, *wid)
	if err != nil {
		fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	for ev := range ch {
		if err := enc.Encode(ev); err != nil {
			fatal(err)
		}
	}
}

func ctlWorkspacesOutput(base string, args []string) {
	fs := flag.NewFlagSet("workspaces output", flag.ExitOnError)
	tid := fs.String("tid", "agent", "终端 ID")
	lines := fs.Int("lines", 100, "返回末尾行数")
	raw := fs.Bool("raw", false, "保留 ANSI 控制序列")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	_ = fs.Parse(args)
	rest := fs.Args()
	wid := envWorkspaceID()
	if len(rest) > 0 {
		wid = rest[0]
	}
	if wid == "" {
		fatal(fmt.Errorf("output 需要 <wid>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）"))
	}
	out, err := client.New(base).TerminalOutput(wid, *tid, *lines, *raw)
	if err != nil {
		fatal(err)
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(out)
		return
	}
	fmt.Print(out.Text)
	if out.Text != "" && !strings.HasSuffix(out.Text, "\n") {
		fmt.Println()
	}
}

func ctlWorkspacesInput(base string, args []string) {
	fs := flag.NewFlagSet("workspaces input", flag.ExitOnError)
	tid := fs.String("tid", "agent", "终端 ID")
	paste := fs.Bool("paste", false, "以 bracketed paste 注入")
	submit := fs.Bool("submit", false, "写入后自动回车")
	interrupt := fs.Bool("interrupt", false, "先发送 Ctrl-C")
	whenReady := fs.Bool("when-ready", false, "目标在等人确认时，等它处理完再发")
	timeoutSec := fs.Float64("timeout", 600, "-when-ready 最多等多少秒")
	force := fs.Bool("force", false, "目标在等人确认时也照发，用来回答那个确认")
	_ = fs.Parse(args)
	wid, rest, ok := resolveWorkspaceArg(fs.Args(), false)
	if !ok {
		fatal(fmt.Errorf("input 需要 [<wid>] <text>（或在 hivetty 终端内直接传文本）"))
	}
	data := strings.Join(rest, " ")
	if err := client.New(base).SendInput(wid, *tid, client.InputRequest{
		Data:      data,
		Paste:     *paste,
		Submit:    *submit,
		Interrupt: *interrupt,
		Force:     *force,
		WhenReady: *whenReady,
		TimeoutMs: int(*timeoutSec * 1000),
	}); err != nil {
		var busy *client.TerminalBusyError
		if errors.As(err, &busy) && !*whenReady {
			err = fmt.Errorf("%w\n加 -when-ready 等它处理完再发；确实要回答这个确认，就加 -force", err)
		}
		fatal(err)
	}
	fmt.Printf("✔ 已向 %s/%s 发送输入\n", wid, *tid)
}

func ctlWorkspacesWait(base string, args []string) {
	fs := flag.NewFlagSet("workspaces wait", flag.ExitOnError)
	tid := fs.String("tid", "agent", "终端 ID")
	states := fs.String("states", "blocked,done,idle,exited", "逗号分隔目标状态")
	pattern := fs.String("pattern", "", "可选正则匹配")
	timeoutSec := fs.Float64("timeout", 60, "超时秒数")
	tailLines := fs.Int("lines", 40, "返回的尾部输出行数")
	_ = fs.Parse(args)
	rest := fs.Args()
	wid := envWorkspaceID()
	if len(rest) > 0 {
		wid = rest[0]
	}
	if wid == "" {
		fatal(fmt.Errorf("wait 需要 <wid>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）"))
	}
	var stList []string
	for _, s := range strings.Split(*states, ",") {
		if tr := strings.TrimSpace(s); tr != "" {
			stList = append(stList, tr)
		}
	}
	res, err := client.New(base).WaitTerminal(context.Background(), wid, *tid, client.WaitRequest{
		States:         stList,
		Pattern:        *pattern,
		TimeoutSeconds: *timeoutSec,
		TailLines:      *tailLines,
	})
	if err != nil {
		fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	if res.TimedOut {
		os.Exit(124)
	}
}

func ctlWorkspacesResume(base string, args []string) {
	fs := flag.NewFlagSet("workspaces resume", flag.ExitOnError)
	sid := fs.String("session", "", "可选显式原生 session_id")
	fresh := fs.Bool("fresh", false, "忽略原生 session_id 全新重启")
	_ = fs.Parse(args)
	rest := fs.Args()
	wid := envWorkspaceID()
	if len(rest) > 0 {
		wid = rest[0]
	}
	if wid == "" {
		fatal(fmt.Errorf("resume 需要 <wid>"))
	}
	ws, err := client.New(base).RestartWorkspaceOptions(wid, !*fresh, *sid)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("✔ 已重启 %s（epoch=%d, resumed=%v, session=%q）\n", ws.ID, ws.Epoch, ws.Resumed, ws.AgentSessionID)
}
