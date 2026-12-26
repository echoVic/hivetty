package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// 几个工作区同时刷新时只启动一次 ps，各自仍然认得出自己终端里的 Agent。
func TestWorkspacesShareOneProcessSnapshot(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "runs")
	// 在真实进程表前面加三个终端；进程号超出系统范围，不会和真实进程相撞。
	script := "#!/bin/sh\necho run >> '" + log + "'\n"
	for i := range 3 {
		root := 9000001 + i*10
		script += fmt.Sprintf("echo '%d 1 Ss /bin/zsh -l'\necho '%d %d S+ claude'\n", root, root+1, root)
	}
	script += "exec /bin/ps \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// 清掉之前的测试留下的快照。
	sharedProcesses.mu.Lock()
	sharedProcesses.at = time.Time{}
	sharedProcesses.mu.Unlock()

	var wg sync.WaitGroup
	agents := make([]string, 3)
	for i := range agents {
		wg.Go(func() {
			_, perTerm := collectWorkspaceRuntimeMetrics(map[string]int{"t": 9000001 + i*10})
			agents[i] = perTerm["t"].detectedAgent
		})
	}
	wg.Wait()

	for i, ag := range agents {
		if ag != "claude" {
			t.Errorf("工作区 %d 应识别出 claude，实际 %q", i, ag)
		}
	}
	out, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "run"); n != 1 {
		t.Errorf("三个工作区同时刷新应只启动 1 次 ps，实际 %d 次", n)
	}
}

func TestProcessSnapshotCache(t *testing.T) {
	// 每次取到的快照里都有进程 1 到 upTo；ok 决定这次取成功还是失败。
	type fake struct {
		cache *processSnapshotCache
		runs  int
		upTo  int
		ok    bool
	}
	newFake := func() *fake {
		f := &fake{upTo: 2, ok: true}
		f.cache = &processSnapshotCache{take: func() (processSnapshot, bool) {
			f.runs++
			if !f.ok {
				return processSnapshot{}, false
			}
			var raw strings.Builder
			for pid := 1; pid <= f.upTo; pid++ {
				fmt.Fprintf(&raw, "%d 0 S cmd\n", pid)
			}
			return parseProcessSnapshot(raw.String()), true
		}}
		return f
	}
	get := func(t *testing.T, f *fake, pid int, wantOK bool, wantRuns int) {
		t.Helper()
		snap, ok := f.cache.get([]int{pid})
		if ok != wantOK || (ok && !snap.hasAll([]int{pid})) {
			t.Errorf("get(%d) ok = %v，应为 %v，进程数 %d", pid, ok, wantOK, len(snap.procs))
		}
		if f.runs != wantRuns {
			t.Errorf("get(%d) 后共取了 %d 次，应为 %d 次", pid, f.runs, wantRuns)
		}
	}

	t.Run("有效期内共用，过期重新取", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake()
			get(t, f, 1, true, 1)
			time.Sleep(processSnapshotTTL - time.Millisecond)
			get(t, f, 2, true, 1)
			time.Sleep(time.Millisecond)
			get(t, f, 1, true, 2)
		})
	})

	t.Run("刚开的终端不在快照里就重新取", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake()
			get(t, f, 1, true, 1)
			f.upTo = 3
			get(t, f, 3, true, 2)
			get(t, f, 1, true, 2)
		})
	})

	t.Run("失败也共用，过期后再试", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake()
			f.ok = false
			get(t, f, 1, false, 1)
			get(t, f, 2, false, 1)
			f.ok = true
			time.Sleep(processSnapshotTTL)
			get(t, f, 1, true, 2)
		})
	})
}
