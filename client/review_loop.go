package client

import (
	"net/http"
	"time"
)

// 审查循环走到了哪一步、结果如何，和 engine 里的同名常量一致。
const (
	LoopReviewing = "reviewing"
	LoopConfirm   = "confirm"
	LoopFixing    = "fixing"
	LoopPaused    = "paused"
	LoopDone      = "done"

	LoopPassed     = "passed"
	LoopUnresolved = "unresolved"
	LoopDisagreed  = "disagreed"
	LoopStopped    = "stopped"

	SeverityMust    = "must"
	SeveritySuggest = "suggest"
)

// ReviewFinding 是审查方提的一条意见。Line 是改动后文件里的行号，0 表示说的不是某一行。
type ReviewFinding struct {
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Body     string `json:"body"`
}

// ReviewRound 是一轮审查的结果。
type ReviewRound struct {
	N        int             `json:"n"`
	Findings []ReviewFinding `json:"findings"`
	At       time.Time       `json:"at"`
}

// ReviewLoop 是一个工作区的审查循环。
type ReviewLoop struct {
	ID          string        `json:"id"`
	Author      string        `json:"author"`
	Reviewer    string        `json:"reviewer"`
	ReviewerTID string        `json:"reviewer_tid"`
	Round       int           `json:"round"`
	MaxRounds   int           `json:"max_rounds"`
	Focus       string        `json:"focus,omitempty"`
	Confirm     bool          `json:"confirm,omitempty"`
	Phase       string        `json:"phase"`
	Result      string        `json:"result,omitempty"`
	Detail      string        `json:"detail,omitempty"`
	Rounds      []ReviewRound `json:"rounds,omitempty"`
	StartedAt   time.Time     `json:"started_at"`
	EndedAt     time.Time     `json:"ended_at,omitzero"`
}

// Active 报告循环还没结束（进行中或暂停）。
func (l *ReviewLoop) Active() bool { return l != nil && l.Phase != LoopDone }

// Running 报告循环是不是正在自己往下走（不含暂停和结束）。
func (l *ReviewLoop) Running() bool { return l.Active() && l.Phase != LoopPaused }

// ReviewLoopRequest 是开始审查的参数。Reviewer 为空时选和作者不同的那个。
type ReviewLoopRequest struct {
	Reviewer  string `json:"reviewer,omitempty"`
	MaxRounds int    `json:"max_rounds,omitempty"`
	Focus     string `json:"focus,omitempty"`
	Confirm   bool   `json:"confirm,omitempty"`
}

func (c *Client) reviewLoop(method, wid, sub string, body any) (*ReviewLoop, error) {
	var out struct {
		Loop *ReviewLoop `json:"loop"`
	}
	err := c.doJSON(method, "/api/v1/workspaces/"+wid+"/review-loop"+sub, body, &out)
	return out.Loop, err
}

// ReviewLoop 查工作区的审查循环，还没有过则为 nil。
func (c *Client) ReviewLoop(wid string) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodGet, wid, "", nil)
}

// StartReviewLoop 打开一个只读的审查方，开始第一轮。
func (c *Client) StartReviewLoop(wid string, req ReviewLoopRequest) (*ReviewLoop, error) {
	// 启动 Codex 审查方之前要先跑六条检查命令，每条最多 10 秒，还要先导出 patch。
	return c.withTimeout(2*time.Minute).reviewLoop(http.MethodPost, wid, "", req)
}

// ContinueReviewLoop 让暂停的循环接着走，或把看过的意见发给作者；findings 为 nil 表示照原样发。
func (c *Client) ContinueReviewLoop(wid string, findings []ReviewFinding) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodPost, wid, "/continue", map[string]any{"findings": findings})
}

// StopReviewLoop 停止循环。
func (c *Client) StopReviewLoop(wid string) (*ReviewLoop, error) {
	return c.reviewLoop(http.MethodDelete, wid, "", nil)
}
