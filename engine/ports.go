package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type procInfo struct {
	PID  int
	PPID int
	Stat string
	Cmd  string
}

type processSnapshot struct {
	procs    map[int]procInfo
	children map[int][]int
}

type termRuntimeMetric struct {
	detectedAgent string
	activeCmd     string
	ports         []int // 这个终端里的进程监听的端口
}

// collectRuntimeMetrics 取一份 ps 快照，同时识别前台进程/Agent 与子孙进程监听的 TCP 端口。
func collectRuntimeMetrics(rootPIDs []int) (ports []int, detectedAgent, activeCmd string) {
	var roots []int
	for _, p := range rootPIDs {
		if p > 0 {
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 {
		return nil, "", ""
	}

	pids := roots
	if snap, ok := sharedProcesses.get(roots); ok {
		detectedAgent, activeCmd = detectActiveProcess(roots, snap)
		if desc := collectDescendantPIDs(roots, snap.children); len(desc) > 0 {
			pids = desc
		}
	}

	return collectPortsForPIDs(pids), detectedAgent, activeCmd
}

// collectWorkspaceRuntimeMetrics 取一份 ps 快照，同时得出每个终端窗格独立的
// detectedAgent / activeCmd 与整个工作区所有子孙进程监听的 TCP 端口。
func collectWorkspaceRuntimeMetrics(termPIDs map[string]int) (ports []int, perTerm map[string]termRuntimeMetric) {
	perTerm = make(map[string]termRuntimeMetric, len(termPIDs))
	if len(termPIDs) == 0 {
		return nil, perTerm
	}
	roots := make([]int, 0, len(termPIDs))
	for _, pid := range termPIDs {
		if pid > 0 {
			roots = append(roots, pid)
		}
	}
	if len(roots) == 0 {
		return nil, perTerm
	}

	pids := roots
	owners := make(map[string][]int, len(termPIDs))
	if snap, ok := sharedProcesses.get(roots); ok {
		for tid, pid := range termPIDs {
			if pid <= 0 {
				continue
			}
			ag, cmd := detectActiveProcess([]int{pid}, snap)
			perTerm[tid] = termRuntimeMetric{detectedAgent: ag, activeCmd: cmd}
			owners[tid] = collectDescendantPIDs([]int{pid}, snap.children)
		}
		if desc := collectDescendantPIDs(roots, snap.children); len(desc) > 0 {
			pids = desc
		}
	}
	out := listeningSockets(pids)
	byPID := parseLsofPortsByPID(out)
	for tid, owned := range owners {
		var ports []int
		for _, pid := range owned {
			ports = append(ports, byPID[pid]...)
		}
		sort.Ints(ports)
		metric := perTerm[tid]
		metric.ports = slices.Compact(ports)
		perTerm[tid] = metric
	}
	return parseLsofListeningPorts(out), perTerm
}

func collectPortsForPIDs(pids []int) []int {
	return parseLsofListeningPorts(listeningSockets(pids))
}

// listeningSockets 返回 lsof 列出的、这些进程正在监听的 TCP 端口。
func listeningSockets(pids []int) string {
	if len(pids) == 0 {
		return ""
	}
	pidArgs := make([]string, 0, len(pids))
	for _, p := range pids {
		pidArgs = append(pidArgs, strconv.Itoa(p))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "lsof", "-nP", "-a", "-p", strings.Join(pidArgs, ","), "-iTCP", "-sTCP:LISTEN", "-Fpn")
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return string(out)
}

// collectListeningPorts 查找 rootPIDs 及其全部子孙进程正在监听的 TCP 端口（升序去重）。
func collectListeningPorts(rootPIDs []int) []int {
	ports, _, _ := collectRuntimeMetrics(rootPIDs)
	return ports
}

// processSnapshotTTL 是一份 ps 快照能共用多久。要短于各工作区自己的刷新间隔（2.5 秒起），
// 这样每一轮刷新看到的都是新的。
const processSnapshotTTL = time.Second

// sharedProcesses 是所有工作区共用的 ps 快照。
var sharedProcesses = &processSnapshotCache{take: snapshotProcesses}

// processSnapshotCache 让差不多同时来的刷新共用一份 ps 快照：ps 每次都要扫描全机进程，
// 而各工作区拿到的内容一样。快照取好后只读，可以同时交给多个 goroutine。
type processSnapshotCache struct {
	take func() (processSnapshot, bool)

	mu   sync.Mutex // 取快照期间一直持有，后来的等它取完直接用
	snap processSnapshot
	ok   bool
	at   time.Time // 开始取的时刻
}

// get 返回一份含有 pids 的快照。快照过期，或里面没有某个 pid（终端是取完以后才开的）时重新取。
// 取失败也在有效期内共用，免得排队的调用方挨个等到超时。
func (c *processSnapshotCache) get(pids []int) (processSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < processSnapshotTTL && (!c.ok || c.snap.hasAll(pids)) {
		return c.snap, c.ok
	}
	c.at = time.Now()
	c.snap, c.ok = c.take()
	return c.snap, c.ok
}

func (s processSnapshot) hasAll(pids []int) bool {
	for _, pid := range pids {
		if _, ok := s.procs[pid]; !ok {
			return false
		}
	}
	return true
}

func snapshotProcesses() (processSnapshot, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,stat=,args=").Output()
	if err != nil && len(out) == 0 {
		return processSnapshot{}, false
	}
	return parseProcessSnapshot(string(out)), true
}

func parseProcessSnapshot(raw string) processSnapshot {
	snap := processSnapshot{
		procs:    make(map[int]procInfo),
		children: make(map[int][]int),
	}
	for _, line := range strings.Split(raw, "\n") {
		fields := splitLeadingFields(line, 3)
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		info := procInfo{
			PID:  pid,
			PPID: ppid,
			Stat: fields[2],
			Cmd:  fields[3],
		}
		snap.procs[pid] = info
		snap.children[ppid] = append(snap.children[ppid], pid)
	}
	return snap
}

// splitLeadingFields 按空白切出前 n 个字段，并将剩余部分整体保留作为第 n+1 个元素。
func splitLeadingFields(line string, n int) []string {
	s := strings.TrimSpace(line)
	if s == "" {
		return nil
	}
	out := make([]string, 0, n+1)
	i := 0
	for len(out) < n {
		for i < len(s) && unicode.IsSpace(rune(s[i])) {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		for i < len(s) && !unicode.IsSpace(rune(s[i])) {
			i++
		}
		out = append(out, s[start:i])
	}
	for i < len(s) && unicode.IsSpace(rune(s[i])) {
		i++
	}
	if i < len(s) {
		out = append(out, s[i:])
	}
	return out
}

func collectDescendantPIDs(roots []int, children map[int][]int) []int {
	seen := make(map[int]struct{})
	var queue []int
	for _, r := range roots {
		if r > 0 {
			if _, ok := seen[r]; !ok {
				seen[r] = struct{}{}
				queue = append(queue, r)
			}
		}
	}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for _, ch := range children[cur] {
			if ch > 0 {
				if _, ok := seen[ch]; !ok {
					seen[ch] = struct{}{}
					queue = append(queue, ch)
				}
			}
		}
	}
	sort.Ints(queue)
	return queue
}

var (
	knownAgents = map[string]string{
		"claude":       "claude",
		"claude-code":  "claude",
		"codex":        "codex",
		"gemini":       "gemini",
		"opencode":     "opencode",
		"copilot":      "copilot",
		"pi":           "pi",
		"kimi":         "kimi",
		"qwen":         "qwen",
		"aider":        "aider",
		"amp":          "amp",
		"grok":         "grok",
		"agy":          "agy",
		"goose":        "goose",
		"hermes":       "hermes",
		"openclaw":     "openclaw",
		"cursor-agent": "cursor-agent",
		"cline":        "cline",
	}
	shellBins = map[string]bool{
		"zsh": true, "bash": true, "sh": true, "fish": true, "dash": true,
		"tcsh": true, "csh": true, "ksh": true, "login": true,
	}
	ignoredHelperBins = map[string]bool{
		"ps": true, "lsof": true, "hivetty": true, "hivettyctl": true, "hivettyd": true, "sleep": true,
		"cat": true, "grep": true, "awk": true, "sed": true, "starship": true,
		"direnv": true, "zoxide": true, "fzf": true, "tty": true, "tput": true,
		"dirname": true, "basename": true, "uname": true, "wc": true, "head": true,
		"tail": true, "tr": true, "cut": true, "sort": true, "uniq": true,
		"env": true, "powerlevel10k": true, "oh-my-posh": true,
	}
	runtimeRunners = map[string]bool{
		"node": true, "nodejs": true, "bun": true, "deno": true,
		"python": true, "python3": true, "npx": true, "uvx": true,
		"pnpm": true, "yarn": true,
	}
)

func splitCommandWords(cmdLine string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	inWord := false

	for _, r := range cmdLine {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inWord = true
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case unicode.IsSpace(r):
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

func matchKnownAgentToken(tok string) string {
	low := strings.ToLower(strings.TrimSpace(tok))
	if low == "" {
		return ""
	}
	low = strings.TrimPrefix(low, "-")
	base := filepath.Base(low)
	for _, ext := range []string{".js", ".mjs", ".cjs", ".ts"} {
		base = strings.TrimSuffix(base, ext)
	}
	if ag, ok := knownAgents[base]; ok {
		return ag
	}
	for _, needle := range []string{
		"@anthropic-ai/claude-code",
		"@openai/codex",
		"/claude-code/",
		"/claude/",
		"/codex/",
		"/opencode/",
	} {
		if strings.Contains(low, needle) {
			switch {
			case strings.Contains(needle, "claude"):
				return "claude"
			case strings.Contains(needle, "codex"):
				return "codex"
			case strings.Contains(needle, "opencode"):
				return "opencode"
			}
		}
	}
	return ""
}

func shortenCmdLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 1 || s == "" {
		return s
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes-1]) + "…"
}

func classifyProcessCmd(cmdLine string) (agentName, displayCmd string, isShell, isIgnored bool) {
	words := splitCommandWords(cmdLine)
	if len(words) == 0 {
		return "", "", false, true
	}
	bin := strings.ToLower(filepath.Base(strings.TrimPrefix(words[0], "-")))
	if bin == "" || bin == "." {
		return "", "", false, true
	}
	if ag := matchKnownAgentToken(words[0]); ag != "" {
		return ag, ag, false, false
	}
	if shellBins[bin] {
		// 处理 `sh -c ... claude ...` 这类 KeepShell 包装命令：若内部不是显式交互 shell，仅标记 shell。
		if len(words) >= 3 && words[1] == "-c" {
			for _, part := range splitCommandWords(words[2]) {
				if ag := matchKnownAgentToken(part); ag != "" {
					return ag, ag, true, false
				}
			}
		}
		return "", "", true, false
	}
	if ignoredHelperBins[bin] || strings.HasPrefix(bin, "gitstatusd") {
		return "", "", false, true
	}
	if runtimeRunners[bin] {
		for _, arg := range words[1:] {
			if strings.HasPrefix(arg, "-") {
				continue
			}
			if arg == "dlx" || arg == "exec" {
				continue
			}
			if ag := matchKnownAgentToken(arg); ag != "" {
				return ag, ag, false, false
			}
			break
		}
	}

	parts := []string{bin}
	for _, arg := range words[1:] {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		tok := filepath.Base(arg)
		if tok == "" || tok == "." || tok == "/" {
			continue
		}
		parts = append(parts, tok)
		if (bin == "npm" || bin == "pnpm" || bin == "yarn" || bin == "bun") && tok == "run" && len(parts) < 3 {
			continue
		}
		if len(parts) >= 2 && !(len(parts) == 2 && (bin == "npm" || bin == "pnpm" || bin == "yarn" || bin == "bun") && parts[1] == "run") {
			break
		}
		if len(parts) >= 3 {
			break
		}
	}
	return "", shortenCmdLabel(strings.Join(parts, " "), 24), false, false
}

func detectActiveProcess(rootPIDs []int, snap processSnapshot) (detectedAgent, activeCmd string) {
	if len(rootPIDs) == 0 || len(snap.procs) == 0 {
		return "", ""
	}
	type bfsItem struct {
		pid   int
		depth int
	}
	seen := make(map[int]bool)
	var order []bfsItem
	for _, r := range rootPIDs {
		if r > 0 && !seen[r] {
			seen[r] = true
			order = append(order, bfsItem{pid: r, depth: 0})
		}
	}
	for head := 0; head < len(order); head++ {
		cur := order[head]
		for _, ch := range snap.children[cur.pid] {
			if ch > 0 && !seen[ch] {
				seen[ch] = true
				order = append(order, bfsItem{pid: ch, depth: cur.depth + 1})
			}
		}
	}

	bestFgCmd := ""
	bestFgDepth := -1
	bestFgAgent := ""
	bestFgAgentDepth := -1
	anyAgent := ""
	anyAgentDepth := -1

	for _, it := range order {
		info, ok := snap.procs[it.pid]
		if !ok {
			continue
		}
		ag, cmdLabel, isShell, isIgnored := classifyProcessCmd(info.Cmd)
		fg := strings.Contains(info.Stat, "+")
		if ag != "" {
			if fg && it.depth >= bestFgAgentDepth {
				bestFgAgent = ag
				bestFgAgentDepth = it.depth
			}
			if it.depth >= anyAgentDepth {
				anyAgent = ag
				anyAgentDepth = it.depth
			}
		}
		if fg && !isShell && !isIgnored && cmdLabel != "" && it.depth >= bestFgDepth {
			bestFgCmd = cmdLabel
			bestFgDepth = it.depth
		}
	}

	detectedAgent = bestFgAgent
	if detectedAgent == "" {
		detectedAgent = anyAgent
	}
	activeCmd = bestFgCmd
	if activeCmd == "" && bestFgAgent != "" {
		activeCmd = bestFgAgent
	}
	return detectedAgent, activeCmd
}

func parseLsofListeningPorts(out string) []int {
	var ports []int
	for _, owned := range parseLsofPortsByPID(out) {
		ports = append(ports, owned...)
	}
	sort.Ints(ports)
	return slices.Compact(ports)
}

// parseLsofPortsByPID 把 lsof -Fpn 的输出按进程分开：p 行是进程号，跟着的 n 行是它的地址。
func parseLsofPortsByPID(out string) map[int][]int {
	ports := map[int][]int{}
	pid := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "p"); ok {
			pid, _ = strconv.Atoi(rest)
			continue
		}
		addr, ok := strings.CutPrefix(line, "n")
		colon := strings.LastIndexByte(addr, ':')
		if !ok || colon < 0 {
			continue
		}
		if port, err := strconv.Atoi(addr[colon+1:]); err == nil && port > 0 && port <= 65535 {
			ports[pid] = append(ports[pid], port)
		}
	}
	return ports
}
