package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func call(t *testing.T, h *Handlers, method, params string) (any, *Error) {
	t.Helper()
	return h.Dispatch(context.Background(), method, json.RawMessage(params))
}

func TestHandlersRouteToBackend(t *testing.T) {
	fb := newFakeBackend()
	h := &Handlers{Backend: fb}
	cases := []struct{ method, params, want string }{
		{"workspaces.list", ``, "List"},
		{"workspace.detail", `{"wid":"ws-1"}`, "Detail ws-1"},
		{"workspace.create", `{"repo_id":"r1","agent":"claude","worktree":true,"prompt":"修一下登录"}`, "Create r1 claude true 修一下登录"},
		{"workspace.create", `{"dir":"/Users/me/notes","agent":"claude","prompt":"整理笔记"}`, "Create  claude false 整理笔记 dir=/Users/me/notes"},
		{"fs.list", ``, "ListFolders "},
		{"fs.list", `{"path":"/Users/me/Documents"}`, "ListFolders /Users/me/Documents"},
		{"workspace.send", `{"wid":"ws-1","text":"继续"}`, "SendText ws-1 继续"},
		{"workspace.key", `{"wid":"ws-1","key":"esc"}`, "SendKey ws-1 esc 0"},
		{"workspace.key", `{"wid":"ws-1","key":"3"}`, "SendKey ws-1 3 0"},
		{"workspace.key", `{"wid":"ws-1","key":"backspace"}`, "SendKey ws-1 backspace 0"},
		{"workspace.key", `{"wid":"ws-1","key":"ctrl-u"}`, "SendKey ws-1 ctrl-u 0"},
		{"workspace.key", `{"wid":"ws-1","key":"allow","permission_seq":4}`, "SendKey ws-1 allow 4"},
		{"workspace.diff", `{"wid":"ws-1"}`, "Diff ws-1"},
		{"workspace.commit", `{"wid":"ws-1","target":"target-1","message":" Fix login "}`, "Commit ws-1 target-1 Fix login"},
		{"workspace.pr", `{"wid":"ws-1","target":"target-1","title":" Fix login ","body":" details ","base":" main "}`, "PR ws-1 target-1 Fix login details main"},
		{"workspace.review", `{"wid":"ws-1","verdict":"approved"}`, "Review ws-1 approved "},
		{"workspace.review", `{"wid":"ws-1","verdict":"rejected","note":"变量名改一下"}`, "Review ws-1 rejected 变量名改一下"},
		{"options.get", ``, "Options"},
	}
	for _, tc := range cases {
		if _, perr := call(t, h, tc.method, tc.params); perr != nil {
			t.Fatalf("%s %s 不应报错: %v", tc.method, tc.params, perr)
		}
		if got := fb.lastCall(); got != tc.want {
			t.Fatalf("%s 应调用 %q，实际 %q", tc.method, tc.want, got)
		}
	}
}

func TestHandlersRejectBadInputWithoutCallingBackend(t *testing.T) {
	cases := []struct{ method, params, code string }{
		{"workspace.archive", `{"wid":"ws-1"}`, CodeUnknownMethod},
		{"workspace.detail", `{}`, CodeBadParams},
		{"workspace.detail", `not json`, CodeBadParams},
		{"workspace.send", `{"wid":"ws-1","text":"   "}`, CodeBadParams},
		{"workspace.send", `{"wid":"ws-1","text":"` + strings.Repeat("a", 33<<10) + `"}`, CodeTooLarge},
		{"workspace.key", `{"wid":"ws-1","key":"f5"}`, CodeBadParams},
		{"workspace.key", `{"wid":"ws-1","key":"allow"}`, CodeBadParams},
		{"workspace.key", `{"wid":"ws-1","key":"deny"}`, CodeBadParams},
		{"workspace.review", `{"wid":"ws-1","verdict":"merged"}`, CodeBadParams},
		{"workspace.review", `{"wid":"ws-1","verdict":"rejected","note":"  "}`, CodeBadParams},
		{"workspace.commit", `{"wid":"ws-1","message":"Fix login"}`, CodeBadParams},
		{"workspace.commit", `{"wid":"ws-1","target":"target-1","message":" "}`, CodeBadParams},
		{"workspace.commit", `{"wid":"ws-1","target":"target-1","message":"` + strings.Repeat("a", 9<<10) + `"}`, CodeTooLarge},
		{"workspace.pr", `{"wid":"ws-1","target":"target-1","title":" "}`, CodeBadParams},
		{"workspace.pr", `{"wid":"ws-1","target":"target-1","title":"Fix","base":"--head"}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","agent":"claude","prompt":""}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"","agent":"claude","prompt":"x"}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","agent":"","prompt":"x"}`, CodeBadParams},
		{"workspace.create", `{"agent":"claude","prompt":"x"}`, CodeBadParams},
		{"workspace.create", `{"repo_id":"r1","dir":"/Users/me/notes","agent":"claude","prompt":"x"}`, CodeBadParams},
		{"fs.list", `not json`, CodeBadParams},
	}
	for _, tc := range cases {
		fb := newFakeBackend()
		_, perr := call(t, &Handlers{Backend: fb}, tc.method, tc.params)
		if perr == nil || perr.Code != tc.code {
			t.Fatalf("%s %.60s 应返回 %s，实际 %v", tc.method, tc.params, tc.code, perr)
		}
		if fb.callCount() != 0 {
			t.Fatalf("%s 参数非法时不应调用后端，实际调用 %q", tc.method, fb.lastCall())
		}
	}
}

func TestHandlersMapBackendErrors(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{ErrNotFound, CodeNotFound},
		{ErrFolderNotFound, CodeNotFound},
		{ErrNoAccess, CodePermissionDenied},
		{ErrFolderTimeout, CodeTimeout},
		{fmt.Errorf("包了一层: %w", ErrTerminalExited), CodeTerminalExited},
		{ErrStale, CodeStale},
		{fmt.Errorf("%w: 未知 agent", ErrBadParams), CodeBadParams},
		{fmt.Errorf("磁盘坏了"), CodeInternal},
	}
	for _, tc := range cases {
		fb := newFakeBackend()
		fb.err = tc.err
		_, perr := call(t, &Handlers{Backend: fb}, "workspace.send", `{"wid":"ws-1","text":"hi"}`)
		if perr == nil || perr.Code != tc.code {
			t.Fatalf("后端错误 %v 应映射为 %s，实际 %v", tc.err, tc.code, perr)
		}
	}
}

func TestSummaryAndDetailJSONShape(t *testing.T) {
	b, err := json.Marshal(WorkspaceDetail{
		WorkspaceSummary: WorkspaceSummary{WID: "ws-1", Name: "n", State: "blocked", ReviewState: "none"},
		LastMessage:      "回复",
		Permission:       &PermissionView{Seq: 2, Tool: "Bash", Input: "ls", CanDecide: true},
		ScreenText:       "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"wid":"ws-1"`, `"state":"blocked"`, `"review_state":"none"`, `"last_message":"回复"`,
		`"permission":{"seq":2,"tool":"Bash","input":"ls","can_decide":true}`, `"screen_text":"s"`, `"diff_add":0`, `"alive":false`} {
		if !strings.Contains(got, want) {
			t.Fatalf("JSON 缺少 %s：%s", want, got)
		}
	}
}

// 文件夹的错误原样带上自己的说明，不能被换成「工作区不存在」。
func TestHandlersFolderErrorsKeepTheirMessage(t *testing.T) {
	for _, err := range []error{ErrFolderNotFound, ErrNoAccess, ErrFolderTimeout, errOutsideHome} {
		fb := newFakeBackend()
		fb.err = err
		_, perr := call(t, &Handlers{Backend: fb}, "fs.list", `{"path":"/x"}`)
		if perr == nil || perr.Message != err.Error() {
			t.Fatalf("%v 的消息应原样返回，实际 %v", err, perr)
		}
	}
}

func TestHandlersAdvertiseFoldersAndGit(t *testing.T) {
	for _, h := range []*Handlers{{Backend: newFakeBackend()}, {Backend: newFakeBackend(), Images: NewImageStore(t.TempDir())}} {
		for _, feature := range []string{FeatureFolders, FeatureGit} {
			if !slices.Contains(h.Features(), feature) {
				t.Fatalf("握手应声明 %q: %v", feature, h.Features())
			}
		}
	}
}
