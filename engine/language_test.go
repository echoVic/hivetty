package engine

import (
	"os/exec"
	"strings"
	"testing"
)

func useUILanguage(t *testing.T, lang string) {
	t.Helper()
	prev := UILanguage()
	SetUILanguage(lang)
	t.Cleanup(func() { SetUILanguage(prev) })
}

// daemon 自己写进终端的话跟着界面语言：Agent 退出后的提示、评审回传给 Agent 的说明。
func TestTerminalTextsFollowUILanguage(t *testing.T) {
	useUILanguage(t, "zh")
	if s := agentKeepShellScript(); !strings.Contains(s, "已回到交互式 Shell") || strings.Contains(s, "{{note}}") {
		t.Fatalf("中文界面下退出提示应为中文，脚本: %s", s)
	}
	comments := []SendBackComment{{File: "a.go", Line: 3, Side: "old", Body: "rename this"}}
	if s := FormatSendBack(comments, ""); !strings.HasPrefix(s, "[hivetty 评审回传]") || !strings.Contains(s, "a.go:3（旧版本）") {
		t.Fatalf("中文界面下的评审回传: %q", s)
	}

	useUILanguage(t, "en")
	s := agentKeepShellScript()
	if !strings.Contains(s, "exited (code=%d) · back in the interactive shell") || strings.Contains(s, "已退出") {
		t.Fatalf("英文界面下退出提示应为英文，脚本: %s", s)
	}
	if strings.Count(s, "'") != strings.Count(agentKeepShellTemplate, "'") {
		t.Fatalf("提示里不能有单引号，会打断 printf 的参数")
	}
	if s := FormatSendBack(comments, "see notes"); !strings.HasPrefix(s, "[hivetty review feedback]") || !strings.Contains(s, "a.go:3 (old version)") || strings.Contains(s, "评审") {
		t.Fatalf("英文界面下的评审回传: %q", s)
	}

	SetUILanguage("fr") // 不认识的值不改
	if UILanguage() != "en" {
		t.Fatalf("不认识的语言不应改掉当前设置，实际 %q", UILanguage())
	}
}

// 真跑一次脚本：Agent 退出后打出的提示带着 Agent 名和退出码。
func TestAgentExitNoteIsPrinted(t *testing.T) {
	for lang, want := range map[string]string{
		"zh": "[demo 已退出 (code=3) · 已回到交互式 Shell，输入 exit 可结束终端]",
		"en": "[demo exited (code=3) · back in the interactive shell; type exit to close the terminal]",
	} {
		useUILanguage(t, lang)
		cmd := exec.Command("/bin/sh", "-c", agentKeepShellScript(), "_", "/bin/sh", "demo", "/bin/sh", "-c", "exit 3")
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", lang, err, out)
		}
		if !strings.Contains(string(out), want) {
			t.Errorf("%s: 输出里没有 %q：%q", lang, want, out)
		}
	}
}
