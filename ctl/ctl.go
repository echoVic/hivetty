// Package ctl 实现可在 `hivetty <cmd>` 与 `hivettyctl <cmd>` 中共用的控制面 CLI 命令：
// ls / split / run / capture / send / wait / review，支持环境变量上下文自感知与统一 --json 输出。
package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/echoVic/hivetty/client"
)

// DefaultAddr 返回环境变量 HIVETTY_ADDR（去除 scheme 与尾部斜杠）或默认 127.0.0.1:18080。
func DefaultAddr() string {
	a := strings.TrimSpace(os.Getenv("HIVETTY_ADDR"))
	a = strings.TrimPrefix(a, "http://")
	a = strings.TrimPrefix(a, "https://")
	a = strings.TrimSuffix(a, "/")
	if a == "" {
		return "127.0.0.1:18080"
	}
	return a
}

// IsSubcommand 判断参数是否为由 ctl 接管的顶层控制面子命令。
func IsSubcommand(arg string) bool {
	switch arg {
	case "ls", "split", "run", "capture", "send", "wait", "review":
		return true
	default:
		return false
	}
}

// Run 执行 ctl 子命令并返回进程退出码（不直接调用 os.Exit，便于单元测试）。
func Run(addr string, args []string, stdout, stderr io.Writer) int {
	if strings.TrimSpace(addr) == "" {
		addr = DefaultAddr()
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "hivetty: 缺少子命令（可选 ls / split / run / capture / send / wait / review）")
		return 2
	}
	switch args[0] {
	case "ls":
		return runList(addr, args[1:], stdout, stderr)
	case "split":
		return runSplit(addr, args[1:], stdout, stderr)
	case "run":
		return runExec(addr, args[1:], stdout, stderr)
	case "capture":
		return runCapture(addr, args[1:], stdout, stderr)
	case "send":
		return runSend(addr, args[1:], stdout, stderr)
	case "wait":
		return runWait(addr, args[1:], stdout, stderr)
	case "review":
		return runReview(addr, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "hivetty: 未知子命令 %q\n", args[0])
		return 2
	}
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func envWID() string { return strings.TrimSpace(os.Getenv("HIVETTY_WORKSPACE_ID")) }
func envTID() string { return strings.TrimSpace(os.Getenv("HIVETTY_TERMINAL_ID")) }

func resolveTargetWID(flagWID string, args []string) (wid string, rest []string, ok bool) {
	if w := strings.TrimSpace(flagWID); w != "" {
		return w, args, true
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "ws-") {
		return args[0], args[1:], true
	}
	if w := envWID(); w != "" {
		return w, args, true
	}
	return "", args, false
}

func resolveTargetTID(flagTID, targetWID string) string {
	if t := strings.TrimSpace(flagTID); t != "" {
		return t
	}
	if cur := envWID(); cur != "" && cur == targetWID {
		if t := envTID(); t != "" {
			return t
		}
	}
	return "agent"
}

func writeJSONIndented(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return 0
}

func runList(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("ls", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wsList, err := client.New(*addr).ListWorkspaces()
	if err != nil {
		fmt.Fprintln(stderr, "hivetty ls:", err)
		return 1
	}
	if *jsonOut {
		return writeJSONIndented(stdout, wsList)
	}
	if len(wsList) == 0 {
		fmt.Fprintln(stdout, "（无工作区）")
		return 0
	}
	curWID := envWID()
	fmt.Fprintf(stdout, "  %-10s %-14s %-16s %-14s %-6s %s\n", "ID", "名称", "分支", "状态", "终端", "详情/端口")
	for _, s := range wsList {
		mark := " "
		if curWID != "" && s.ID == curWID {
			mark = "*"
		}
		st := s.AgentState
		if st == "" {
			st = "-"
		}
		if s.StatusKind != "" {
			st += "(" + s.StatusKind + ")"
		}
		if s.StatusProgress != nil {
			st += fmt.Sprintf(" %d%%", *s.StatusProgress)
		}
		var extras []string
		if len(s.SubTasks) > 0 {
			extras = append(extras, fmt.Sprintf("%d子任务", len(s.SubTasks)))
		}
		for _, p := range s.Ports {
			extras = append(extras, fmt.Sprintf(":%d", p))
		}
		if d := strings.TrimSpace(s.StateReason.Detail); d != "" {
			extras = append(extras, d)
		}
		fmt.Fprintf(stdout, "%s %-10s %-14s %-16s %-14s %-6d %s\n",
			mark, s.ID, s.Name, s.Branch, st, len(s.Terminals), strings.Join(extras, " · "))
	}
	return 0
}

func runSplit(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("split", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	dirFlag := fs.String("dir", "", "工作目录")
	titleFlag := fs.String("title", "", "窗格标题")
	roleFlag := fs.String("role", "shell", "终端角色：shell | agent")
	vShort := fs.Bool("v", false, "上下分屏")
	vLong := fs.Bool("vertical", false, "上下分屏")
	hShort := fs.Bool("h", false, "左右分屏（默认）")
	hLong := fs.Bool("horizontal", false, "左右分屏（默认）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wid, rest, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty split: 需要 -wid <ws-xxx>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）")
		return 2
	}
	split := "horizontal"
	if (*vShort || *vLong) && !(*hShort || *hLong) {
		split = "vertical"
	}
	tm, err := client.New(*addr).AddTerminalWithOptions(wid, client.AddTerminalRequest{
		Role:    *roleFlag,
		Title:   *titleFlag,
		Dir:     *dirFlag,
		Split:   split,
		Command: rest,
	})
	if err != nil {
		fmt.Fprintln(stderr, "hivetty split:", err)
		return 1
	}
	if *jsonOut {
		return writeJSONIndented(stdout, tm)
	}
	fmt.Fprintf(stdout, "✔ 已分屏新建终端 %s/%s（split=%s，title=%s）\n", wid, tm.ID, split, tm.Title)
	return 0
}

func runExec(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("run", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	dirFlag := fs.String("dir", "", "工作目录")
	titleFlag := fs.String("title", "", "窗格标签标题")
	splitFlag := fs.String("split", "", "分屏方向：h|horizontal / v|vertical")
	waitFlag := fs.Bool("wait", false, "等待命令完成并返回退出码与输出")
	timeoutSec := fs.Float64("timeout", 300, "等待超时秒数（wait=true 时生效）")
	tailLines := fs.Int("lines", 100, "返回的尾部输出行数")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wid, rest, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty run: 需要 -wid <ws-xxx>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）")
		return 2
	}
	if len(rest) == 0 {
		fmt.Fprintln(stderr, "hivetty run: 请提供要执行的命令，例如 hivetty run -wait -- go test ./...")
		return 2
	}
	req := client.RunRequest{
		Title:          *titleFlag,
		Dir:            *dirFlag,
		Split:          *splitFlag,
		Wait:           *waitFlag,
		TimeoutSeconds: *timeoutSec,
		TailLines:      *tailLines,
	}
	if len(rest) == 1 {
		req.ShellCmd = rest[0]
	} else {
		req.Command = rest
	}
	res, err := client.New(*addr).RunCommand(context.Background(), wid, req)
	if err != nil {
		fmt.Fprintln(stderr, "hivetty run:", err)
		return 1
	}
	if *jsonOut {
		writeJSONIndented(stdout, res)
	} else if !*waitFlag {
		fmt.Fprintf(stdout, "✔ 已启动 %s/%s（title=%s）\n", res.WorkspaceID, res.TerminalID, res.Title)
	} else {
		if res.Output != "" {
			fmt.Fprint(stdout, res.Output)
			if !strings.HasSuffix(res.Output, "\n") {
				fmt.Fprintln(stdout)
			}
		}
	}
	if res.TimedOut {
		return 124
	}
	if *waitFlag && res.Exited && res.ExitCode != 0 {
		return res.ExitCode
	}
	return 0
}

func runCapture(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("capture", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	tidFlag := fs.String("tid", "", "终端 ID（默认 HIVETTY_TERMINAL_ID 或 agent）")
	lines := fs.Int("lines", 100, "返回末尾行数")
	raw := fs.Bool("raw", false, "保留 ANSI 控制序列")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wid, _, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty capture: 需要 <wid>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）")
		return 2
	}
	tid := resolveTargetTID(*tidFlag, wid)
	out, err := client.New(*addr).TerminalOutput(wid, tid, *lines, *raw)
	if err != nil {
		fmt.Fprintln(stderr, "hivetty capture:", err)
		return 1
	}
	if *jsonOut {
		return writeJSONIndented(stdout, out)
	}
	fmt.Fprint(stdout, out.Text)
	if out.Text != "" && !strings.HasSuffix(out.Text, "\n") {
		fmt.Fprintln(stdout)
	}
	return 0
}

func runSend(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("send", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	tidFlag := fs.String("tid", "", "终端 ID（默认 HIVETTY_TERMINAL_ID 或 agent）")
	paste := fs.Bool("paste", false, "以 bracketed paste 注入")
	submit := fs.Bool("submit", false, "写入后自动回车")
	interrupt := fs.Bool("interrupt", false, "先发送 Ctrl-C")
	whenReady := fs.Bool("when-ready", false, "目标在等人确认时，等它处理完再发")
	timeoutSec := fs.Float64("timeout", 600, "-when-ready 最多等多少秒")
	force := fs.Bool("force", false, "目标在等人确认时也照发，用来回答那个确认")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wid, rest, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty send: 需要 [<wid>] <text>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）")
		return 2
	}
	tid := resolveTargetTID(*tidFlag, wid)
	data := strings.Join(rest, " ")
	if data == "" && !*submit && !*interrupt {
		fmt.Fprintln(stderr, "hivetty send: 请提供要发送的文本，或指定 -submit / -interrupt")
		return 2
	}
	if err := client.New(*addr).SendInput(wid, tid, client.InputRequest{
		Data:      data,
		Paste:     *paste,
		Submit:    *submit,
		Interrupt: *interrupt,
		Force:     *force,
		WhenReady: *whenReady,
		TimeoutMs: int(*timeoutSec * 1000),
	}); err != nil {
		fmt.Fprintln(stderr, "hivetty send:", err)
		var busy *client.TerminalBusyError
		if errors.As(err, &busy) && !*whenReady {
			fmt.Fprintln(stderr, "加 -when-ready 等它处理完再发；确实要回答这个确认，就加 -force")
		}
		return 1
	}
	if *jsonOut {
		return writeJSONIndented(stdout, map[string]any{"ok": true, "workspace_id": wid, "terminal_id": tid})
	}
	fmt.Fprintf(stdout, "✔ 已向 %s/%s 发送输入\n", wid, tid)
	return 0
}

func runWait(base string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("wait", stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	tidFlag := fs.String("tid", "", "终端 ID（默认 HIVETTY_TERMINAL_ID 或 agent）")
	states := fs.String("states", "blocked,error,done,idle,exited", "逗号分隔目标状态")
	pattern := fs.String("pattern", "", "可选正则匹配")
	timeoutSec := fs.Float64("timeout", 60, "超时秒数")
	tailLines := fs.Int("lines", 40, "返回的尾部输出行数")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wid, _, ok := resolveTargetWID(*widFlag, fs.Args())
	if !ok {
		fmt.Fprintln(stderr, "hivetty wait: 需要 <wid>（或在 hivetty 终端内自动读取 HIVETTY_WORKSPACE_ID）")
		return 2
	}
	tid := resolveTargetTID(*tidFlag, wid)
	var stList []string
	for _, s := range strings.Split(*states, ",") {
		if tr := strings.TrimSpace(s); tr != "" {
			stList = append(stList, tr)
		}
	}
	res, err := client.New(*addr).WaitTerminal(context.Background(), wid, tid, client.WaitRequest{
		States:         stList,
		Pattern:        *pattern,
		TimeoutSeconds: *timeoutSec,
		TailLines:      *tailLines,
	})
	if err != nil {
		fmt.Fprintln(stderr, "hivetty wait:", err)
		return 1
	}
	if *jsonOut || true {
		writeJSONIndented(stdout, res)
	}
	if res.TimedOut {
		return 124
	}
	return 0
}
