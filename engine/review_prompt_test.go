package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode"
)

func TestParseFindings(t *testing.T) {
	one := `{"findings":[{"severity":"must","file":"a.go","line":3,"body":"会崩溃"}]}`
	for name, reply := range map[string]string{
		"只有 JSON":   one,
		"前后有话":      "我看完了，结论如下 {供参考}：\n" + one + "\n以上。",
		"放在代码块里":    "```json\n" + one + "\n```",
		"多出的字段":     `{"verdict":"no","findings":[{"severity":"MUST","file":"./a.go","line":3,"body":" 会崩溃 ","id":7}]}`,
		"绝对路径":      `{"findings":[{"severity":"must","file":"/repo/a.go","line":3,"body":"会崩溃"}]}`,
		"先写了例子":     `格式是 {"findings":[]}，我的意见：` + one,
		"前面引用了半句代码": "`if err != nil {` 这一行没处理。\n" + one,
		"嵌在外层对象里":   `{"review":{"findings":[{"severity":"must","file":"a.go","line":3,"body":"会崩溃"}]}}`,
	} {
		got, err := parseFindings(reply, "/repo")
		if err != nil || !reflect.DeepEqual(got, []ReviewFinding{must1}) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if got, err := parseFindings(`{"findings":[]}`, "/repo"); err != nil || len(got) != 0 {
		t.Errorf("空列表就是没有意见: %+v, %v", got, err)
	}
	for name, reply := range map[string]string{
		"没有 JSON":            "没有问题，可以合并。",
		"空回复":                "",
		"截断":                 strings.TrimSuffix(one, `"}]}`) + "…",
		"例子之后截断":             `格式是 {"findings":[]}，我的意见：` + strings.TrimSuffix(one, `"}]}`) + "…",
		"没有 findings":        `{"ok":true}`,
		"不认识的轻重":             `{"findings":[{"severity":"critical","file":"a.go","line":3,"body":"x"}]}`,
		"没写内容":               `{"findings":[{"severity":"must","file":"a.go","line":3}]}`,
		"外层截断，后面有空 findings": `{"findings":[{"severity":"must","file":"a.go","line":3,"body":"会崩溃"}],"meta":{"findings":[]}`,
		"外层截断，嵌套的 findings":  `{"review":{"findings":[]},"items":[{"severity":"must","file":"a.go","line":3,"body":"会崩溃"}`,
		"正文里有没转义的引号":         `{"findings":[{"severity":"must","file":"a.go","line":3,"body":"收到 {"findings":[]} 时会崩溃"}]}`,
	} {
		if got, err := parseFindings(reply, "/repo"); err == nil {
			t.Errorf("%s: 应该报错，得到 %+v", name, got)
		}
	}
}

func TestParseFindingsKeepsMustWhenTooMany(t *testing.T) {
	var items []string
	for i := range 25 {
		sev := SeveritySuggest
		if i >= 20 {
			sev = SeverityMust
		}
		items = append(items, fmt.Sprintf(`{"severity":%q,"file":"a.go","line":-1,"body":"第 %d 条"}`, sev, i))
	}
	got, err := parseFindings(`{"findings":[`+strings.Join(items, ",")+`]}`, "/repo")
	if err != nil || len(got) != maxReviewFindings || len(mustFix(got)) != 5 || got[0].Body != "第 20 条" || got[0].Line != 0 {
		t.Fatalf("应留 20 条，必须改的排在前面: %d 条 %+v, %v", len(got), got[:1], err)
	}
}

func TestReviewPrompts(t *testing.T) {
	defer SetUILanguage(UILanguage())
	l := newLoop(3, false)
	l.AuthorReply, l.Focus = "加了导出功能", "并发安全"
	for lang, rules := range map[string]string{"zh": "你是代码审查方", "en": "You are the code reviewer"} {
		SetUILanguage(lang)
		first := reviewPrompt(l, "/cache/round-1.patch")
		for _, want := range []string{"Claude Code", "/cache/round-1.patch", "加了导出功能", "并发安全", rules, reviewFormat()} {
			if !strings.Contains(first, want) {
				t.Errorf("%s: 第一轮的提示词里没有 %q", lang, want)
			}
		}
		l2 := l.next(reviewEvent{kind: reviewSent}).next(reviewEvent{kind: reviewAnswered, findings: []ReviewFinding{must1, suggest1}})
		author := authorPrompt(l2)
		if !strings.Contains(author, "1. a.go:3\n   会崩溃") || !strings.Contains(author, "Codex") || strings.Contains(author, "可以更短") {
			t.Errorf("%s: 只把必须改的发给作者:\n%s", lang, author)
		}
		again := reviewPrompt(l2.next(reviewEvent{kind: reviewAuthorDone, reply: "改好了", changed: true}), "/cache/round-2.patch")
		for _, want := range []string{"1. a.go:3\n   会崩溃", "改好了", "/cache/round-2.patch", reviewFormat()} {
			if !strings.Contains(again, want) {
				t.Errorf("%s: 复审的提示词里没有 %q", lang, want)
			}
		}
		if strings.Contains(first+author+again, "%!") {
			t.Errorf("%s: 格式串的参数对不上", lang)
		}
	}
	SetUILanguage("en")
	if s := reviewRetryPrompt(errors.New("no findings")); strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) }) || !strings.Contains(s, "no findings") {
		t.Errorf("英文界面的提示词里还有中文: %s", s)
	}
}
