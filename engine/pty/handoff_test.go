package pty

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 一个不停数数的 shell：输出里只要有丢失或重复，行号就接不上。
const counterScript = `i=0; while :; do echo "line $i"; i=$((i+1)); sleep 0.002; done`

var counterLineRE = regexp.MustCompile(`(?m)^line (\d+)\r?$`)

// counterLines 取出输出里完整的行号。
func counterLines(raw []byte) []int {
	var out []int
	for _, m := range counterLineRE.FindAllStringSubmatch(string(raw), -1) {
		n, _ := strconv.Atoi(m[1])
		out = append(out, n)
	}
	return out
}

// checkContiguous 要求行号从头到尾逐一递增。
func checkContiguous(nums []int) error {
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			return fmt.Errorf("行号在 %d 之后接的是 %d", nums[i-1], nums[i])
		}
	}
	return nil
}

func waitLines(t *testing.T, s *Session, atLeast int) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		nums := counterLines(s.Scrollback())
		if len(nums) >= atLeast {
			return nums
		}
		if time.Now().After(deadline) {
			t.Fatalf("10 秒内只等到 %d 行，要 %d 行", len(nums), atLeast)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func spawnCounter(t *testing.T) *Session {
	t.Helper()
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"/bin/sh", "-c", counterScript})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFreezeStopsReadingAndThawResumesWithoutLoss(t *testing.T) {
	s := spawnCounter(t)
	defer s.Close()
	waitLines(t, s, 30)

	h, err := s.Freeze()
	if err != nil {
		t.Fatal(err)
	}
	if h.FD < 0 || h.PID != s.Pid() || h.Cols != 80 || h.Rows != 24 {
		t.Fatalf("交接内容不对: fd=%d pid=%d（会话 pid %d）%dx%d", h.FD, h.PID, s.Pid(), h.Cols, h.Rows)
	}
	frozenLen := len(s.Scrollback())
	if len(h.Scrollback) != frozenLen {
		t.Fatalf("交接里的 scrollback 是 %d 字节，会话里是 %d", len(h.Scrollback), frozenLen)
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(s.Scrollback()); got != frozenLen {
		t.Fatalf("冻结后还在读：scrollback 从 %d 涨到 %d 字节", frozenLen, got)
	}
	if _, err := s.Freeze(); err == nil {
		t.Fatalf("重复冻结应报错")
	}

	before := counterLines(h.Scrollback)
	s.Thaw()
	nums := waitLines(t, s, len(before)+50)
	if err := checkContiguous(nums); err != nil {
		t.Fatalf("解冻后输出不连续: %v", err)
	}
}

func TestFreezeRejectsExitedSession(t *testing.T) {
	s, err := Spawn(t.TempDir(), nil, 80, 24, []string{"/bin/sh", "-c", "exit 3"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("进程没退出")
	}
	if _, err := s.Freeze(); err != ErrExited {
		t.Fatalf("已退出的会话 Freeze 应返回 ErrExited，实际 %v", err)
	}
}

func TestAdoptRejectsBadHandoff(t *testing.T) {
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	regular, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	for name, h := range map[string]Handoff{
		"没有 fd":   {FD: -1, PID: os.Getpid(), Cols: 80, Rows: 24},
		"没有 pid":  {FD: int(devnull.Fd()), PID: 0, Cols: 80, Rows: 24},
		"没有尺寸":    {FD: int(devnull.Fd()), PID: os.Getpid()},
		"fd 已关闭":  {FD: 987654, PID: os.Getpid(), Cols: 80, Rows: 24},
		"fd 不是终端": {FD: int(regular.Fd()), PID: os.Getpid(), Cols: 80, Rows: 24},
	} {
		if s, err := Adopt(h); err == nil {
			s.Close()
			t.Errorf("%s：应拒绝接管", name)
		}
	}
}

const handoffHelperEnv = "HIVETTY_PTY_HANDOFF_HELPER"

// 真的走一遍 exec：辅助进程起一个数数的 shell，冻结后 exec 成自己，再把会话接回来。
func TestHandoffAcrossExec(t *testing.T) {
	file := t.TempDir() + "/handoff.json"
	cmd := exec.Command(os.Args[0], "-test.run=^TestHandoffHelperProcess$", "-test.v")
	cmd.Env = append(os.Environ(), handoffHelperEnv+"=spawn", "HIVETTY_PTY_HANDOFF_FILE="+file)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "HANDOFF-OK") {
		t.Fatalf("交接没成功: %v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}

type helperHandoff struct {
	Handoff   Handoff `json:"handoff"`
	ParentPID int     `json:"parent_pid"`
	LinesSeen int     `json:"lines_seen"`
}

func TestHandoffHelperProcess(t *testing.T) {
	mode := os.Getenv(handoffHelperEnv)
	if mode == "" {
		t.Skip("只作为 TestHandoffAcrossExec 的辅助进程运行")
	}
	file := os.Getenv("HIVETTY_PTY_HANDOFF_FILE")
	fail := func(format string, args ...any) {
		fmt.Printf("HANDOFF-FAIL "+format+"\n", args...)
		os.Exit(1)
	}
	if mode == "spawn" {
		s, err := Spawn(os.TempDir(), nil, 80, 24, []string{"/bin/sh", "-c", counterScript})
		if err != nil {
			fail("spawn: %v", err)
		}
		seen := len(waitLines(t, s, 40))
		h, err := s.Freeze()
		if err != nil {
			fail("freeze: %v", err)
		}
		if err := s.KeepOnExec(true); err != nil {
			fail("KeepOnExec: %v", err)
		}
		raw, _ := json.Marshal(helperHandoff{Handoff: *h, ParentPID: os.Getpid(), LinesSeen: seen})
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			fail("write: %v", err)
		}
		// 改掉原来的值而不是再追加一个：同名变量出现两次时取到的是前一个。
		os.Setenv(handoffHelperEnv, "adopt")
		err = syscall.Exec(os.Args[0], os.Args, os.Environ())
		fail("exec: %v", err)
	}

	raw, err := os.ReadFile(file)
	if err != nil {
		fail("read: %v", err)
	}
	var hh helperHandoff
	if err := json.Unmarshal(raw, &hh); err != nil {
		fail("json: %v", err)
	}
	if hh.ParentPID != os.Getpid() {
		fail("exec 之后进程号变了：%d → %d", hh.ParentPID, os.Getpid())
	}
	s, err := Adopt(hh.Handoff)
	if err != nil {
		fail("adopt: %v", err)
	}
	if s.Pid() != hh.Handoff.PID {
		fail("接回来的 pid 是 %d，应为 %d", s.Pid(), hh.Handoff.PID)
	}
	// 接回来之后接着出新行，而且和交接前的行号一路连续。
	deadline := time.Now().Add(10 * time.Second)
	var nums []int
	for {
		nums = counterLines(s.Scrollback())
		if len(nums) >= hh.LinesSeen+100 {
			break
		}
		if time.Now().After(deadline) {
			fail("接回来后 10 秒只有 %d 行（交接前 %d 行）", len(nums), hh.LinesSeen)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := checkContiguous(nums); err != nil {
		fail("跨交接输出不连续: %v", err)
	}
	if err := s.Resize(100, 30); err != nil {
		fail("resize: %v", err)
	}
	_ = s.StopGraceful(300 * time.Millisecond)
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		fail("接回来的子进程结束后没有等到退出")
	}
	exited, code := s.Exited()
	fmt.Printf("HANDOFF-OK pid=%d child=%d lines=%d (before handoff %d) exited=%v code=%d\n", os.Getpid(), s.Pid(), len(nums), hh.LinesSeen, exited, code)
	os.Exit(0)
}
