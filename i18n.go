package main

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
)

// ── 界面语言 ──
//
// 代码里的界面文字以中文为原文，显示前经过 tr：当前语言是英文时换成 enMessages 里的译文，
// 否则原样返回。带参数的文字用 trf，中英文的格式动词必须一一对应（i18n_test.go 会检查，
// 也会检查每一处 tr / trf 的原文都有译文）。
// 语言由 MyGo 管：默认跟随系统，「设置」里可以改，选择由框架保存；
// 框架自带控件（对话框按钮、右键菜单等）的文字跟着同一个设置走。
// 终端里 Agent 的输出、daemon 的日志不翻译。

const (
	langZH = "zh"
	langEN = "en"
)

// appLanguages 是应用写成的语言，第一项是找不到合适语言时用的。
var appLanguages = []string{"zh-Hans", "en"}

var uiLang atomic.Value // langZH 或 langEN；没设置过时按中文（测试里就是这样）

func currentLang() string {
	if v, ok := uiLang.Load().(string); ok {
		return v
	}
	return langZH
}

// setUILang 按语言标签（如 "zh-Hans"、"en-US"）切换界面语言：中文的各种变体用中文，其余用英文。
func setUILang(tag string) {
	uiLang.Store(langForTag(tag))
}

func langForTag(tag string) string {
	t := strings.ToLower(strings.TrimSpace(tag))
	if t == "" || t == "zh" || strings.HasPrefix(t, "zh-") || strings.HasPrefix(t, "zh_") {
		return langZH
	}
	return langEN
}

// tr 把一条中文界面文字换成当前语言。没有译文的原样返回，所以人名、路径之类传进来也无妨。
func tr(s string) string {
	if currentLang() == langEN {
		if en, ok := enMessages[s]; ok {
			return en
		}
	}
	return s
}

// trf 是带参数的 tr：先翻译格式串，再代入参数。
func trf(format string, args ...any) string {
	return fmt.Sprintf(tr(format), args...)
}

var (
	zhByEnOnce sync.Once
	zhByEn     map[string]string
)

// untr 把界面上显示的文字还原成中文原文：下拉框选中的是显示出来的那个字符串，
// 代码里比较的是原文。不是译文的原样返回。
func untr(s string) string {
	zhByEnOnce.Do(func() {
		zhByEn = make(map[string]string, len(enMessages))
		for zh, en := range enMessages {
			zhByEn[en] = zh
		}
	})
	if zh, ok := zhByEn[s]; ok {
		return zh
	}
	return s
}

// languageIndex 是设置里语言选项的位置：0 跟随系统，1 中文，2 English。
func (a *app) languageIndex() int {
	switch a.langChoice {
	case langZH:
		return 1
	case langEN:
		return 2
	}
	return 0
}

// setLanguageIndex 应用设置里选的语言。选择交给 MyGo 保存，框架自带控件的文字也跟着换；
// 界面文字随后经 OnLocaleChanged 切换（见 main）。测试里没有应用实例，直接切。
func (a *app) setLanguageIndex(idx int) {
	choice, tag := "", ""
	switch idx {
	case 1:
		choice, tag = langZH, "zh-Hans"
	case 2:
		choice, tag = langEN, "en"
	}
	a.langChoice = choice
	if a.skipDial {
		if tag != "" {
			setUILang(tag)
		}
		return
	}
	mygo.App.SetLocale(tag)
}

// languageChoiceForTag 把保存下来的语言选择（MyGo 的 ChosenLocale）换成设置里的选项。
func languageChoiceForTag(tag string) string {
	if strings.TrimSpace(tag) == "" {
		return ""
	}
	return langForTag(tag)
}

// daemonPhrases 是 daemon 发来的固定状态说明（工作区卡片上「空闲 · 等待输入」的后半句）。
// daemon 不知道界面用什么语言，这些话由界面在显示时翻译；不在表里的原样显示。
var daemonPhrases = map[string]string{
	"等待输入":     "waiting for input",
	"命令执行中":    "command running",
	"终端持续输出中":  "terminal is producing output",
	"终端未初始化":   "terminal not initialized",
	"无活跃终端":    "no active terminal",
	"进程已退出":    "process exited",
	"等待按回车继续":  "waiting for Enter to continue",
	"等待权限确认":   "waiting for a permission decision",
	"等待是否确认":   "waiting for a yes / no answer",
	"等待授权确认":   "waiting for authorization",
	"等待信任目录确认": "waiting to trust the folder",
	"等待在选项中确认": "waiting for a choice",
}

// daemonPrefixes 是带可变内容的那几种：前缀翻译，后面的内容再按 daemonPhrases 查一次。
var daemonPrefixes = []struct{ zh, en string }{
	{"运行中: ", "running: "},
	{"疑似", "probably "},
	{"重命名为 ", "renamed to "},
}

// trDaemon 翻译 daemon 发来的一句状态说明。
func trDaemon(s string) string {
	if currentLang() != langEN || s == "" {
		return s
	}
	if en, ok := daemonPhrases[s]; ok {
		return en
	}
	for _, p := range daemonPrefixes {
		if rest, ok := strings.CutPrefix(s, p.zh); ok {
			return p.en + trDaemon(rest)
		}
	}
	return s
}
