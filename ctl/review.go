package ctl

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/echoVic/hivetty/client"
)

const reviewUsage = "用法: hivetty review <start|status|continue|stop> [工作区 ID] [选项]"

// reviewPoll 是 -wait 时多久查一次。
var reviewPoll = time.Second

// runReview 让另一个 Agent 审查工作区里的改动：开始、查看、继续、停止。
func runReview(base string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, reviewUsage)
		return 2
	}
	action := args[0]
	fs := newFlagSet("review "+action, stderr)
	addr := fs.String("addr", base, "hivettyd 地址")
	widFlag := fs.String("wid", "", "工作区 ID（默认 HIVETTY_WORKSPACE_ID）")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	var by, focus *string
	var rounds *int
	var confirm, wait *bool
	switch action {
	case "start":
		by = fs.String("by", "", "谁来审：claude | codex（默认和作者不同的那个）")
		rounds = fs.Int("rounds", 0, "最多几轮，1 到 5（默认 3）")
		focus = fs.String("focus", "", "重点看什么")
		confirm = fs.Bool("confirm", false, "每轮意见先给我看，用 hivetty review continue 发给作者")
		wait = fs.Bool("wait", false, "等到审查停下来，通过时退出码为 0")
	case "status", "continue", "stop":
	default:
		fmt.Fprintln(stderr, reviewUsage)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	// flag 遇到第一个不是选项的参数就停了：工作区 ID 写在前面时，后面的选项要接着解析，不然 -wait 会被悄悄丢掉。
	var pos []string
	if rest := fs.Args(); len(rest) > 0 && strings.HasPrefix(rest[0], "ws-") {
		pos = rest[:1]
		if err := fs.Parse(rest[1:]); err != nil {
			return 2
		}
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "hivetty review: 多余的参数 %q\n%s\n", fs.Arg(0), reviewUsage)
		return 2
	}
	wid, _, ok := resolveTargetWID(*widFlag, pos)
	if !ok {
		fmt.Fprintln(stderr, "hivetty review: 缺少工作区 ID（可用 -wid 或在 hivetty 终端内运行）")
		return 2
	}
	cli := client.New(*addr)
	var l *client.ReviewLoop
	var err error
	switch action {
	case "start":
		l, err = cli.StartReviewLoop(wid, client.ReviewLoopRequest{Reviewer: *by, MaxRounds: *rounds, Focus: *focus, Confirm: *confirm})
		for err == nil && *wait && l != nil && l.Phase != client.LoopDone && l.Phase != client.LoopPaused && l.Phase != client.LoopConfirm {
			time.Sleep(reviewPoll)
			l, err = cli.ReviewLoop(wid)
		}
	case "status":
		l, err = cli.ReviewLoop(wid)
	case "continue":
		l, err = cli.ContinueReviewLoop(wid, nil)
	case "stop":
		l, err = cli.StopReviewLoop(wid)
	}
	if err != nil {
		fmt.Fprintln(stderr, "hivetty review:", err)
		return 1
	}
	if *jsonOut {
		writeJSONIndented(stdout, l)
	} else {
		printReview(stdout, l)
	}
	if wait != nil && *wait && (l == nil || l.Result != client.LoopPassed) {
		return 1
	}
	return 0
}

func printReview(w io.Writer, l *client.ReviewLoop) {
	if l == nil {
		fmt.Fprintln(w, "（还没有审查过）")
		return
	}
	state := l.Detail
	switch l.Phase {
	case client.LoopReviewing:
		state = l.Reviewer + " 正在审"
	case client.LoopFixing:
		state = l.Author + " 正在改"
	case client.LoopPaused:
		state = "已暂停：" + l.Detail
	}
	fmt.Fprintf(w, "第 %d/%d 轮 · %s\n", l.Round, l.MaxRounds, state)
	if len(l.Rounds) == 0 {
		return
	}
	last := l.Rounds[len(l.Rounds)-1]
	for _, f := range last.Findings {
		kind := "建议"
		if f.Severity == client.SeverityMust {
			kind = "必须改"
		}
		where := f.File
		if f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		if where == "" {
			where = "整体"
		}
		fmt.Fprintf(w, "\n[%s] %s\n  %s\n", kind, where, strings.ReplaceAll(f.Body, "\n", "\n  "))
	}
}
