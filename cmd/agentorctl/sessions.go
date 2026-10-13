package main

import (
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
		fmt.Fprintln(os.Stderr, "用法: agentorctl sessions new|list|attach")
		os.Exit(2)
	}
	switch args[0] {
	case "new":
		ctlSessionsNew(base, args[1:])
	case "list":
		ctlSessionsList(base)
	case "attach":
		if len(args) < 2 {
			fatal(fmt.Errorf("attach 需要 <sid>"))
		}
		ctlSessionsAttach(base, args[1])
	default:
		fmt.Fprintf(os.Stderr, "未知 sessions 子命令 %q\n", args[0])
		os.Exit(2)
	}
}

type sessionView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Branch string `json:"branch"`
	Dir    string `json:"dir"`
	Agent  string `json:"agent"`
}

func ctlSessionsList(base string) {
	var ss []sessionView
	getJSON(base+"/api/v1/sessions", &ss)
	if len(ss) == 0 {
		fmt.Println("（无 v3 会话）")
		return
	}
	fmt.Printf("%-10s %-16s %-18s %-10s %s\n", "ID", "名称", "分支", "agent", "worktree")
	for _, s := range ss {
		fmt.Printf("%-10s %-16s %-18s %-10s %s\n", s.ID, s.Name, s.Branch, s.Agent, s.Dir)
	}
}

func ctlSessionsNew(base string, args []string) {
	fs := flag.NewFlagSet("sessions new", flag.ExitOnError)
	var (
		name   = fs.String("name", "", "会话名")
		agent  = fs.String("agent", "demo", "agent 名（demo / claude …）")
		branch = fs.String("branch", "", "分支（空则自动）")
		prompt = fs.String("prompt", "", "初始 prompt（bracketed paste 预填，不自动回车）")
	)
	_ = fs.Parse(args)
	body, _ := json.Marshal(map[string]string{
		"name": *name, "agent": *agent, "branch": *branch, "prompt": *prompt,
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
	fmt.Printf("✔ 会话 %s（agent=%s，branch=%s）\n", s.ID, s.Agent, s.Branch)
	fmt.Printf("  attach: agentorctl sessions attach %s\n", s.ID)
}

// ctlSessionsAttach 把本地终端设为 raw 模式，通过 WS 透明转发到会话 PTY。
// 脱离键 Ctrl-\ (0x1c) 断开连接但不杀 agent 进程。
func ctlSessionsAttach(base, sid string) {
	wsURL := strings.Replace(base, "http://", "ws://", 1) +
		"/api/v1/sessions/" + sid + "/terminals/agent/ws"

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
