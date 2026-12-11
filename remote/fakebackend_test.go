package remote

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// fakeBackend 记录调用并返回预设结果，供 handler 与网关测试使用。
type fakeBackend struct {
	mu     sync.Mutex
	calls  []string
	err    error
	events chan Event
	notes  chan Notification
	list   []WorkspaceSummary
	// diffText 非空时作为 Diff 返回的文本，用来测试大消息。
	diffText string
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		events: make(chan Event, 16),
		notes:  make(chan Notification, 16),
		list:   []WorkspaceSummary{{WID: "ws-1", Name: "修复登录", State: "working", ReviewState: "none", Alive: true}},
	}
}

func (f *fakeBackend) record(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeBackend) lastCall() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeBackend) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeBackend) List() []WorkspaceSummary { _ = f.record("List"); return f.list }

func (f *fakeBackend) Detail(wid string) (WorkspaceDetail, error) {
	err := f.record("Detail %s", wid)
	return WorkspaceDetail{WorkspaceSummary: WorkspaceSummary{WID: wid}, ScreenText: "屏幕"}, err
}

// withImages 在调用记录末尾附上图片路径；没有图片时记录与以前相同。
func withImages(call string, images []string) string {
	if len(images) == 0 {
		return call
	}
	return call + " images=" + strings.Join(images, ",")
}

func (f *fakeBackend) Create(req CreateRequest, images []string) (WorkspaceSummary, error) {
	call := fmt.Sprintf("Create %s %s %v %s", req.RepoID, req.Agent, req.Worktree, req.Prompt)
	if req.Dir != "" {
		call += " dir=" + req.Dir
	}
	err := f.record("%s", withImages(call, images))
	return WorkspaceSummary{WID: "ws-new", Name: req.Prompt}, err
}

func (f *fakeBackend) ListFolders(path string) (FolderList, error) {
	err := f.record("ListFolders %s", path)
	return FolderList{Path: path, Display: "~", Entries: []FolderEntry{}}, err
}

func (f *fakeBackend) SendText(wid, text string, images []string) error {
	return f.record("%s", withImages(fmt.Sprintf("SendText %s %s", wid, text), images))
}

func (f *fakeBackend) SendKey(wid, key string, seq uint64) error {
	return f.record("SendKey %s %s %d", wid, key, seq)
}

func (f *fakeBackend) Diff(wid string) (DiffView, error) {
	err := f.record("Diff %s", wid)
	if f.diffText != "" {
		return DiffView{Files: []DiffFileView{{Path: "big.go", Add: 1, Text: f.diffText}}, Add: 1}, err
	}
	return DiffView{Files: []DiffFileView{{Path: "a.go", Add: 1, Text: "+x"}}, Add: 1}, err
}

func (f *fakeBackend) Review(wid, verdict, note string) error {
	return f.record("Review %s %s %s", wid, verdict, note)
}

func (f *fakeBackend) Commit(_ context.Context, wid, target, message string) (CommitResult, error) {
	return CommitResult{Hash: "abcd123"}, f.record("Commit %s %s %s", wid, target, message)
}

func (f *fakeBackend) PullRequest(_ context.Context, wid, target, title, body, base string) (PullRequestResult, error) {
	return PullRequestResult{URL: "https://github.com/example/repo/pull/1"}, f.record("PR %s %s %s %s %s", wid, target, title, body, base)
}

func (f *fakeBackend) Options() Options {
	_ = f.record("Options")
	return Options{Agents: []AgentOption{{Name: "claude", Label: "Claude Code"}}, Repos: []RepoOption{{ID: "r1", Name: "hivetty", Git: true}}}
}

func (f *fakeBackend) Subscribe() (<-chan Event, func()) { return f.events, func() {} }

func (f *fakeBackend) Notifications() (<-chan Notification, func()) { return f.notes, func() {} }
