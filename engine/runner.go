package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Runner 管理一组 agent 任务的进程生命周期、输出捕获与状态流转。
// 它是 headless daemon 的核心：GUI、CLI、CI 都通过它驱动同一套任务。
// Runner 本身不依赖任何 UI 代码。
type Runner struct {
	mu      sync.Mutex
	states  map[string]*TaskState
	reviews map[string]Review
}

// Verdict 是评审结论。
type Verdict string

const (
	VerdictNone     Verdict = "none"     // 尚未评审
	VerdictApproved Verdict = "approved" // 通过
	VerdictRejected Verdict = "rejected" // 打回
)

// Review 记录一次人工评审结论（纯数据，可安全复制）。
type Review struct {
	Verdict Verdict   `json:"verdict"`
	Note    string    `json:"note"`
	At      time.Time `json:"at"`
}

// ParseVerdict 把用户输入归一化为 Verdict，非法值返回错误。
func ParseVerdict(s string) (Verdict, error) {
	switch Verdict(strings.ToLower(strings.TrimSpace(s))) {
	case VerdictApproved, "approve", "ok", "pass", "yes":
		return VerdictApproved, nil
	case VerdictRejected, "reject", "no", "nok", "fail":
		return VerdictRejected, nil
	case VerdictNone, "":
		return VerdictNone, nil
	}
	return "", fmt.Errorf("engine: 未知评审结论 %q（可选 approve / reject）", s)
}

// TaskState 是任务的内部运行时状态（含锁，不可复制）。
type TaskState struct {
	Task
	Status   Status
	ExitCode int // -1 表示尚未退出
	output   *ringBuf
	cancel   context.CancelFunc
	cmd      *exec.Cmd

	subMu sync.Mutex // 保护 subs 与 output 的并发访问（进程输出 goroutine vs API 读）
	subs  map[chan []byte]struct{}
}

// TaskInfo 是任务的对外只读视图（API/UI 使用，纯数据，可安全复制）。
type TaskInfo struct {
	Task
	Status   Status
	ExitCode int
}

// NewRunner 创建一个空 Runner。
func NewRunner() *Runner {
	return &Runner{states: make(map[string]*TaskState), reviews: make(map[string]Review)}
}

// Review 返回任务当前的评审结论（未评审时为 VerdictNone）。
func (r *Runner) Review(id string) (Review, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.states[id]; !ok {
		return Review{}, fmt.Errorf("engine: 未知任务 %s", id)
	}
	rv, ok := r.reviews[id]
	if !ok {
		rv.Verdict = VerdictNone
	}
	return rv, nil
}

// SetReview 记录一次评审结论；note 为空串时清空备注。
func (r *Runner) SetReview(id string, v Verdict, note string) (Review, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.states[id]; !ok {
		return Review{}, fmt.Errorf("engine: 未知任务 %s", id)
	}
	rv := Review{Verdict: v, Note: note, At: time.Now()}
	r.reviews[id] = rv
	return rv, nil
}

// Add 登记一个任务（不启动进程）。
func (r *Runner) Add(tk Task) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.states[tk.ID]; ok {
		return fmt.Errorf("engine: 任务 %s 已存在", tk.ID)
	}
	r.states[tk.ID] = &TaskState{
		Task:     tk,
		Status:   StatusPending,
		ExitCode: -1,
		output:   newRingBuf(64 << 10), // 保留最近 64KB 输出
		subs:     make(map[chan []byte]struct{}),
	}
	return nil
}

// Start 启动任务的 agent 进程（或进程内 RunFunc），异步读取输出并广播给订阅者。
func (r *Runner) Start(id string) error {
	r.mu.Lock()
	st, ok := r.states[id]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("engine: 未知任务 %s", id)
	}
	if st.Status == StatusRunning {
		r.mu.Unlock()
		return fmt.Errorf("engine: 任务 %s 已在运行", id)
	}
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel
	st.Status = StatusRunning
	st.ExitCode = -1
	// 重跑（done/failed 后再 Start）：清空旧输出（订阅者由退出时的清理逻辑保证不残留）
	st.output = newRingBuf(64 << 10)
	// 输出统一走一个线程安全 writer：既进环形缓冲，也广播给订阅者
	w := &fanoutWriter{st: st}

	// 进程内任务（API agent）：不需要外部二进制，直接 goroutine 执行 RunFunc。
	if st.RunFunc != nil {
		runFunc := st.RunFunc
		r.mu.Unlock()
		go func() {
			err := runFunc(ctx, w)
			r.mu.Lock()
			r.finalize(st, ctx.Err() != nil, err)
			r.mu.Unlock()
		}()
		return nil
	}

	cmd := exec.CommandContext(ctx, st.Command[0], st.Command[1:]...)
	cmd.Dir = st.Dir
	// 非交互运行：禁用 git pager，避免命令在管道里挂起；
	// st.Env 先于环境继承，真实 agent 用它直连自定义端点（base URL + API key）。
	cmd.Env = append(os.Environ(), st.Env...)
	cmd.Env = append(cmd.Env, "GIT_PAGER=cat")
	st.cmd = cmd
	cmd.Stdout = w
	cmd.Stderr = w
	r.mu.Unlock()

	if err := cmd.Start(); err != nil {
		r.mu.Lock()
		st.Status = StatusFailed
		st.ExitCode = -1
		r.mu.Unlock()
		return fmt.Errorf("engine: 启动任务 %s: %w", id, err)
	}
	go func() {
		err := cmd.Wait()
		r.mu.Lock()
		r.finalize(st, ctx.Err() != nil, err)
		r.mu.Unlock()
	}()
	return nil
}

// finalize 设置任务终态并关闭所有订阅流。调用方必须持有 r.mu。
// ctxCanceled 表示任务被 Stop（ctx 取消）终止。
func (r *Runner) finalize(st *TaskState, ctxCanceled bool, runErr error) {
	if ctxCanceled {
		st.Status = StatusFailed // 被 Stop 终止
	} else if runErr == nil {
		st.Status = StatusDone
	} else {
		st.Status = StatusFailed
	}
	if ee, ok := runErr.(*exec.ExitError); ok {
		st.ExitCode = ee.ExitCode()
	} else if runErr == nil {
		st.ExitCode = 0
	} else {
		st.ExitCode = -1
	}
	// 任务结束：关闭所有订阅流（subMu 与 fanoutWriter 同一把锁，保证 close 与发送串行）
	st.subMu.Lock()
	for ch := range st.subs {
		close(ch)
		delete(st.subs, ch)
	}
	st.subMu.Unlock()
}

// Stop 终止任务进程（SIGTERM，由 CommandContext 保证）。
func (r *Runner) Stop(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	if !ok {
		return fmt.Errorf("engine: 未知任务 %s", id)
	}
	if st.cancel != nil {
		st.cancel()
	}
	return nil
}

// Snapshot 返回所有任务的对外视图（复制，避免并发读写）。
func (r *Runner) Snapshot() []TaskInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]TaskInfo, 0, len(r.states))
	for _, st := range r.states {
		out = append(out, TaskInfo{Task: st.Task, Status: st.Status, ExitCode: st.ExitCode})
	}
	return out
}

// State 返回单个任务的对外视图。
func (r *Runner) State(id string) (TaskInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	if !ok {
		return TaskInfo{}, fmt.Errorf("engine: 未知任务 %s", id)
	}
	return TaskInfo{Task: st.Task, Status: st.Status, ExitCode: st.ExitCode}, nil
}

// Output 返回任务当前累积的输出（从 0 到最新）。
func (r *Runner) Output(id string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	if !ok {
		return nil
	}
	return st.output.Bytes()
}

// Subscribe 订阅任务的实时输出流。返回的 channel 推送输出块，
// 任务退出或 Stop 时关闭。首次订阅会立即收到当前已累积的全部输出。
// 若任务已经结束（done/failed），投递历史输出后立即关闭 channel。
func (r *Runner) Subscribe(id string) (<-chan []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	if !ok {
		return nil, fmt.Errorf("engine: 未知任务 %s", id)
	}
	ch := make(chan []byte, 64)
	st.subMu.Lock()
	defer st.subMu.Unlock()
	// 先投递历史输出
	if b := st.output.Bytes(); len(b) > 0 {
		ch <- b
	}
	if st.Status == StatusDone || st.Status == StatusFailed {
		close(ch)
		return ch, nil
	}
	st.subs[ch] = struct{}{}
	return ch, nil
}

// fanoutWriter 把进程输出同时写入环形缓冲并广播给所有订阅者。
type fanoutWriter struct {
	st *TaskState
}

func (w *fanoutWriter) Write(p []byte) (int, error) {
	n, _ := w.st.output.Write(p)
	w.st.subMu.Lock()
	for ch := range w.st.subs {
		select {
		case ch <- p:
		default: // 订阅者慢：丢弃，避免阻塞 agent
		}
	}
	w.st.subMu.Unlock()
	return n, nil
}
