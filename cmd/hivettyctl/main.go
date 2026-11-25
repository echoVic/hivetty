// hivettyctl — hivetty headless daemon 的命令行客户端。
//
//	hivettyctl agents                  列出已注册 agent
//	hivettyctl workspaces ...          管理终端工作区（短别名 ws）
//	hivettyctl notify [-title T] <msg> 向当前/指定工作区发通知
//	hivettyctl set-status [text]       更新工作区侧栏状态标签
//	hivettyctl hooks ...               配置 Claude Code / Codex Hook
//	hivettyctl hook ...                Agent Hook 回调入口
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/echoVic/hivetty/engine"
)

func defaultCTLAddr() string {
	a := strings.TrimSpace(os.Getenv("HIVETTY_ADDR"))
	a = strings.TrimPrefix(a, "http://")
	a = strings.TrimPrefix(a, "https://")
	a = strings.TrimSuffix(a, "/")
	if a == "" {
		return "127.0.0.1:18080"
	}
	return a
}

var addr = flag.String("addr", defaultDaemonAddrEnv(), "hivettyd 地址（默认 HIVETTY_ADDR 或 127.0.0.1:18080）")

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
		ctlWorkspacesNotify(base, args[1:])
	case "set-status":
		ctlTopSetStatus(base, args[1:])
	case "agents":
		cmdAgents(base)
	case "workspaces", "ws":
		cmdWorkspaces(base, args[1:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "hivettyctl: 未知命令 %q\n\n", args[0])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `用法:
  hivettyctl agents                          列出已注册 agent（含可用性）
  hivettyctl workspaces ...                  管理终端工作区（短别名 ws）
  hivettyctl notify [-title T] <msg>         向当前/指定工作区发通知
  hivettyctl set-status [text]               更新工作区侧栏状态标签
  hivettyctl hooks <status|install|uninstall>  配置 Claude Code / Codex Hook
  hivettyctl hook <claude|codex|report>        Agent Hook 回调入口

全局参数:
  -addr 127.0.0.1:18080   hivettyd 地址（默认读取 HIVETTY_ADDR）
`)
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
	getJSON(base+"/api/v1/agents", &agents)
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
	fmt.Fprintln(os.Stderr, "hivettyctl:", err)
	os.Exit(1)
}
