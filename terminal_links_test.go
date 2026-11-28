package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestSanitizeTerminalURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "claude_code_dirty_mr_url",
			in:   "https://code.byted.org/test_infra/cli/merge_requests/1711（!1711，`feat/desktop-libra-upstream-align`",
			want: "https://code.byted.org/test_infra/cli/merge_requests/1711",
		},
		{
			name: "percent_encoded_dirty_mr_url",
			in:   "https://code.byted.org/test_infra/cli/merge_requests/1711（!1711",
			want: "https://code.byted.org/test_infra/cli/merge_requests/1711",
		},
		{
			name: "cjk_prose_without_space",
			in:   "https://example.com/a的说明",
			want: "https://example.com/a",
		},
		{
			name: "fullwidth_comma",
			in:   "https://example.com/a，然后继续",
			want: "https://example.com/a",
		},
		{
			name: "fullwidth_paren",
			in:   "https://example.com/a）",
			want: "https://example.com/a",
		},
		{
			name: "percent_encoded_ascii_preserved",
			in:   "https://example.com/%E4%B8%AD%E6%96%87?q=1",
			want: "https://example.com/%E4%B8%AD%E6%96%87?q=1",
		},
		{
			name: "balanced_parens_preserved",
			in:   "https://en.wikipedia.org/wiki/Go_(programming_language)",
			want: "https://en.wikipedia.org/wiki/Go_(programming_language)",
		},
		{
			name: "unbalanced_trailing_paren_and_period",
			in:   "https://example.com/a).",
			want: "https://example.com/a",
		},
		{
			name: "backtick_and_quotes_stopped",
			in:   "https://github.com/echoVic/hivetty`next",
			want: "https://github.com/echoVic/hivetty",
		},
		{
			name: "bare_scheme_rejected",
			in:   "https://",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeTerminalURL(tc.in); got != tc.want {
				t.Fatalf("sanitizeTerminalURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOSC8Sanitizer(t *testing.T) {
	dirty := "https://code.byted.org/test_infra/cli/merge_requests/1711（!1711，`feat/desktop-libra-upstream-align`"
	clean := "https://code.byted.org/test_infra/cli/merge_requests/1711"
	suffix := "（!1711，`feat/desktop-libra-upstream-align`"

	t.Run("claude_code_autolink_st", func(t *testing.T) {
		in := "\x1b[1m\x1b]8;;" + dirty + "\x1b\\" + dirty + "\x1b]8;;\x1b\\\x1b[22m → release/desktop-1125）\n"
		want := "\x1b[1m\x1b]8;;" + clean + "\x1b\\" + clean + "\x1b]8;;\x1b\\" + suffix + "\x1b[22m → release/desktop-1125）\n"

		var s osc8Sanitizer
		got := string(s.Process([]byte(in)))
		if got != want {
			t.Fatalf("Process mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("bel_terminator_and_interleaved_sgr", func(t *testing.T) {
		in := "\x1b]8;id=1;" + dirty + "\x07\x1b[36m" + clean + "\x1b[39m" + suffix + "\x1b]8;;\x07\n"
		want := "\x1b]8;id=1;" + clean + "\x07\x1b[36m" + clean + "\x1b]8;;\x07\x1b[39m" + suffix + "\n"

		var s osc8Sanitizer
		got := string(s.Process([]byte(in)))
		if got != want {
			t.Fatalf("Process mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("soft_wrapped_dirty_osc8_lines", func(t *testing.T) {
		p1 := "https://code.byted.org/test_infra/"
		p2 := "cli/merge_requests/1711（!1711，"
		p3 := "`feat/desktop-libra-upstream-align`"
		in := "\x1b]8;;" + dirty + "\x1b\\" + p1 + "\x1b]8;;\x1b\\\r\n" +
			"\x1b]8;;" + dirty + "\x1b\\" + p2 + "\x1b]8;;\x1b\\\r\n" +
			"\x1b]8;;" + dirty + "\x1b\\" + p3 + "\x1b]8;;\x1b\\\r\n"
		want := "\x1b]8;;" + clean + "\x1b\\" + p1 + "\x1b]8;;\x1b\\\r\n" +
			"\x1b]8;;" + clean + "\x1b\\" + "cli/merge_requests/1711" + "\x1b]8;;\x1b\\（!1711，\r\n" +
			p3 + "\r\n"

		var s osc8Sanitizer
		got := string(s.Process([]byte(in)))
		if got != want {
			t.Fatalf("wrapped Process mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("streaming_arbitrary_chunk_sizes", func(t *testing.T) {
		in := "before \x1b]8;;" + dirty + "\x1b\\" + dirty + "\x1b]8;;\x1b\\ after\n"
		want := "before \x1b]8;;" + clean + "\x1b\\" + clean + "\x1b]8;;\x1b\\" + suffix + " after\n"
		for _, step := range []int{1, 2, 3, 7, 19} {
			var s osc8Sanitizer
			var b strings.Builder
			for i := 0; i < len(in); i += step {
				end := min(len(in), i+step)
				b.Write(s.Process([]byte(in[i:end])))
			}
			if got := b.String(); got != want {
				t.Fatalf("chunk size %d mismatch:\ngot:  %q\nwant: %q", step, got, want)
			}
		}
	})

	t.Run("clean_and_file_osc8_untouched", func(t *testing.T) {
		in := "\x1b]8;;https://github.com/echoVic/hivetty\x1b\\hivetty\x1b]8;;\x1b\\ \x1b]8;;file:///tmp/a.go\x1b\\a.go\x1b]8;;\x1b\\\n"
		var s osc8Sanitizer
		if got := string(s.Process([]byte(in))); got != in {
			t.Fatalf("clean OSC 8 altered:\ngot:  %q\nwant: %q", got, in)
		}
	})

	t.Run("custom_label_with_dirty_uri", func(t *testing.T) {
		in := "\x1b]8;;" + dirty + "\x1b\\查看 MR\x1b]8;;\x1b\\\n"
		want := "\x1b]8;;" + clean + "\x1b\\查看 MR\x1b]8;;\x1b\\\n"
		var s osc8Sanitizer
		if got := string(s.Process([]byte(in))); got != want {
			t.Fatalf("custom label mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	liveDirty := "https://code.byted.org/stone/devclaw_skills_center/merge_requests/742（!742，`feat/desktop-libra-handoff`"
	liveClean := "https://code.byted.org/stone/devclaw_skills_center/merge_requests/742"
	liveSuffix := "（!742，`feat/desktop-libra-handoff`"

	t.Run("claude_code_sgr_underline_4m_24m", func(t *testing.T) {
		in := "\x1b]8;id=zh4max;" + liveDirty + "\x07\x1b[4m" + liveDirty + "\x1b[24m\x1b]8;;\x07"
		want := "\x1b]8;id=zh4max;" + liveClean + "\x07\x1b[4m" + liveClean + "\x1b]8;;\x07\x1b[24m" + liveSuffix + "\x1b[24m"
		var s osc8Sanitizer
		if got := string(s.Process([]byte(in))); got != want {
			t.Fatalf("underline mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("claude_code_csi_127G_before_osc8_close", func(t *testing.T) {
		in := "\x1b]8;id=zh4max;" + liveDirty + "\x07" + liveDirty + "\x1b[127G\x1b]8;;\x07→\n"
		want := "\x1b]8;id=zh4max;" + liveClean + "\x07" + liveClean + "\x1b]8;;\x07" + liveSuffix + "\x1b[127G\x1b]8;;\x07→\n"
		var s osc8Sanitizer
		if got := string(s.Process([]byte(in))); got != want {
			t.Fatalf("csi 127G mismatch:\ngot:  %q\nwant: %q", got, want)
		}
	})
}

func TestParseAndScanReviewLinks(t *testing.T) {
	if ref, ok := parseReviewLink("https://code.byted.org/test_infra/cli/merge_requests/1711（!1711，`feat/x`"); !ok ||
		ref.Kind != "MR" || ref.Number != 1711 || ref.Repo != "test_infra/cli" ||
		ref.URL != "https://code.byted.org/test_infra/cli/merge_requests/1711" ||
		ref.ShortLabel() != "MR !1711" {
		t.Fatalf("parseReviewLink code.byted.org unexpected: ok=%v ref=%+v", ok, ref)
	}

	if ref, ok := parseReviewLink("https://gitlab.example.com/group/sub/repo/-/merge_requests/42/diffs#123"); !ok ||
		ref.Kind != "MR" || ref.Number != 42 || ref.Repo != "group/sub/repo" ||
		ref.URL != "https://gitlab.example.com/group/sub/repo/-/merge_requests/42" {
		t.Fatalf("parseReviewLink gitlab unexpected: ok=%v ref=%+v", ok, ref)
	}

	if ref, ok := parseReviewLink("https://github.com/echoVic/hivetty/pull/99/files"); !ok ||
		ref.Kind != "PR" || ref.Number != 99 || ref.ShortLabel() != "PR #99" {
		t.Fatalf("parseReviewLink github unexpected: ok=%v ref=%+v", ok, ref)
	}

	var got []reviewLink
	scanner := newReviewLinkScanner(func(ref reviewLink) {
		got = append(got, ref)
	})
	stream := "\x1b[32m• 新 MR：https://code.byted.org/test_infra/cli/merge_requests/1711（!1711，`feat/a`\x1b[0m\r\n" +
		"后续又提了一个 PR: https://github.com/echoVic/hivetty/pull/18 \r\n"
	for i := 0; i < len(stream); i += 5 {
		end := min(len(stream), i+5)
		scanner.Feed([]byte(stream[i:end]))
	}
	if len(got) != 2 {
		t.Fatalf("期望识别出 2 个链接，实际 %d: %+v", len(got), got)
	}
	if got[0].ShortLabel() != "MR !1711" || got[1].ShortLabel() != "PR #18" {
		t.Fatalf("识别序列异常: %+v", got)
	}
}

func TestHandleTerminalLinkSanitizesExternalURL(t *testing.T) {
	a := newTestWorkbench()
	dirty := "https://code.byted.org/test_infra/cli/merge_requests/1711（!1711，`feat/desktop-libra-upstream-align`"
	if !a.handleTerminalLink(dirty, "/tmp") {
		t.Fatalf("handleTerminalLink 应接管并处理外部 URL，避免回退给 MyGo 原生打开脏链接")
	}
	if a.handleTerminalLink("https://", "/tmp") {
		t.Fatalf("空 scheme 不应视为有效外部链接")
	}
}

func TestPaneReviewPillAndSidebarMRBadge(t *testing.T) {
	a := newTestWorkbench()
	a.detectedMRs = map[string][]reviewLink{}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")

	ref, ok := parseReviewLink("https://code.byted.org/test_infra/cli/merge_requests/1711（!1711")
	if !ok {
		t.Fatalf("parseReviewLink failed")
	}
	a.recordDetectedReviewLink("s-1", ref)

	tt := ui.NewTester(a.view, 1280, 760)
	if !tt.HasText("MR !1711") {
		t.Fatalf("侧栏和窗格顶栏应展示 MR !1711 徽标，当前文本: %q", tt.Texts())
	}
	var count int
	for _, s := range tt.Texts() {
		if strings.Contains(s, "MR !1711") {
			count++
		}
	}
	if count < 2 {
		t.Fatalf("期望侧栏卡片与终端顶栏均展示 MR !1711（>=2），实际 %d: %q", count, tt.Texts())
	}

	// 验证 diff Tab 模式切换不 panic
	a.openDiffTab("s-1")
	tt.Frame()
	if !tt.HasText(fmt.Sprintf("MR !%d", 1711)) {
		t.Fatalf("展开 Diff 抽屉后应仍展示 MR !1711，当前文本: %q", tt.Texts())
	}
}
