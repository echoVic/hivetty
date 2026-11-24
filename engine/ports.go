package engine

import (
	"context"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// collectListeningPorts 查找 rootPIDs 及其全部子孙进程正在监听的 TCP 端口（升序去重）。
// 仅在受限的进程列表上执行 ps + lsof，超时 800ms，失败时静默返回 nil。
func collectListeningPorts(rootPIDs []int) []int {
	var roots []int
	for _, p := range rootPIDs {
		if p > 0 {
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 {
		return nil
	}

	pids := roots
	if tree, ok := snapshotProcessTree(); ok {
		if desc := collectDescendantPIDs(roots, tree); len(desc) > 0 {
			pids = desc
		}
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
		return nil
	}
	return parseLsofListeningPorts(string(out))
}

func snapshotProcessTree() (map[int][]int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=").Output()
	if err != nil {
		return nil, false
	}
	children := make(map[int][]int)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	return children, true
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

func parseLsofListeningPorts(out string) []int {
	seen := make(map[int]struct{})
	var ports []int
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "n") {
			continue
		}
		addr := strings.TrimPrefix(line, "n")
		colon := strings.LastIndexByte(addr, ':')
		if colon < 0 || colon+1 >= len(addr) {
			continue
		}
		portStr := addr[colon+1:]
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			continue
		}
		if _, ok := seen[port]; !ok {
			seen[port] = struct{}{}
			ports = append(ports, port)
		}
	}
	sort.Ints(ports)
	return ports
}
