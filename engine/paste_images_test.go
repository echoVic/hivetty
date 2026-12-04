package engine

import (
	"slices"
	"strings"
	"testing"
	"time"
)

type timedWrite struct {
	at   time.Time
	data string
}

type recordingWriter struct{ writes []timedWrite }

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, timedWrite{at: time.Now(), data: string(p)})
	return len(p), nil
}

func (w *recordingWriter) data() []string {
	out := make([]string, len(w.writes))
	for i, x := range w.writes {
		out[i] = x.data
	}
	return out
}

// agent 只在一次粘贴恰好是一条图片路径时才把它当成图片（Claude Code 转成 [Image #N]，Codex 附上图片）；
// 路径和正文混在一次粘贴里会原样留成文字。所以每张图单独粘贴，隔开一点，最后才是正文和回车。
func TestWritePastesSendsEachImageAlone(t *testing.T) {
	w := &recordingWriter{}
	if err := writePastes(w, []string{"/tmp/a.jpg", "/tmp/b.png"}, "看看这个报错", true); err != nil {
		t.Fatal(err)
	}
	want := []string{"\x1b[200~/tmp/a.jpg\x1b[201~", "\x1b[200~/tmp/b.png\x1b[201~", "\x1b[200~看看这个报错\x1b[201~", "\r"}
	if got := w.data(); !slices.Equal(got, want) {
		t.Fatalf("写入顺序不对:\n got %q\nwant %q", got, want)
	}
	for i := 1; i < 3; i++ {
		if gap := w.writes[i].at.Sub(w.writes[i-1].at); gap < imagePasteGap {
			t.Errorf("第 %d 次粘贴离上一张图只隔了 %v，agent 可能还没处理完", i+1, gap)
		}
	}
}

func TestWritePastesWithOnlyImagesOrOnlyText(t *testing.T) {
	w := &recordingWriter{}
	if err := writePastes(w, []string{"/tmp/a.jpg"}, "", true); err != nil {
		t.Fatal(err)
	}
	if got, want := w.data(), []string{"\x1b[200~/tmp/a.jpg\x1b[201~", "\r"}; !slices.Equal(got, want) {
		t.Fatalf("只有图片时应粘贴路径后回车: %q", got)
	}

	w = &recordingWriter{}
	start := time.Now()
	if err := writePastes(w, nil, "hi", false); err != nil {
		t.Fatal(err)
	}
	if got, want := w.data(), []string{"\x1b[200~hi\x1b[201~"}; !slices.Equal(got, want) {
		t.Fatalf("没有图片时和以前一样只粘贴正文: %q", got)
	}
	if took := time.Since(start); took >= imagePasteGap {
		t.Fatalf("没有图片时不应额外等待，用了 %v", took)
	}
}

// 从手机发消息和派任务都走这条路：终端里先后出现两张图的路径，最后是正文。
func TestInputAndCreatePasteImagesBeforeText(t *testing.T) {
	wm := newWorkspaceTestManager(t, newGitRepoForSessions(t), readyCatAgent)
	ws, err := wm.Create(CreateWorkspaceRequest{
		Agent: "readycat", Kind: WorkspaceKindLocal, Dir: t.TempDir(),
		Prompt: "task-body", PromptImages: []string{"/tmp/img-one.jpg", "/tmp/img-two.jpg"}, SubmitPrompt: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	screen := func() string {
		text, _ := wm.ScreenText(ws.ID, "", 100)
		return text
	}
	inOrder := func(text string, parts ...string) bool {
		at := 0
		for _, p := range parts {
			i := strings.Index(text[at:], p)
			if i < 0 {
				return false
			}
			at += i + len(p)
		}
		return true
	}
	waitFor(t, 15*time.Second, "派任务时图片路径先于任务描述出现并提交", func() bool {
		return inOrder(screen(), "/tmp/img-one.jpg", "/tmp/img-two.jpg", "task-body") && strings.Count(screen(), "task-body") >= 2
	})

	if err := wm.Input(ws.ID, "", InputRequest{Images: []string{"/tmp/img-three.png"}, Data: "msg-body", Paste: true, Submit: true}); err != nil {
		t.Fatalf("Input: %v", err)
	}
	waitFor(t, 5*time.Second, "发消息时图片路径先于正文出现并提交", func() bool {
		return inOrder(screen(), "/tmp/img-three.png", "msg-body") && strings.Count(screen(), "msg-body") >= 2
	})
}
