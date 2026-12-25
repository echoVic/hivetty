package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/daemontext"
	"github.com/echoVic/hivetty/engine"
	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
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

// englishText 是一条中文界面文字的英文，不看当前界面语言；没有译文的原样返回。
func englishText(s string) string {
	if en, ok := enMessages[s]; ok {
		return en
	}
	return s
}

// trf 是带参数的 tr：先翻译格式串，再代入参数。
func trf(format string, args ...any) string {
	return formatText(tr(format), args...)
}

var pluralForms = regexp.MustCompile(`(\d+) \{([^{}|]+)\|([^{}|]+)\}`)

// formatText 把参数代入已经翻译好的格式串。英文译文里 "%d {file|files}" 按前面的数字选单数或复数。
func formatText(format string, args ...any) string {
	s := fmt.Sprintf(format, args...)
	if !strings.Contains(format, "d {") {
		return s
	}
	return pluralForms.ReplaceAllStringFunc(s, func(m string) string {
		p := pluralForms.FindStringSubmatch(m)
		if p[1] == "1" {
			return p[1] + " " + p[2]
		}
		return p[1] + " " + p[3]
	})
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
			a.syncUILocale(tag)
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

// trDaemon 翻译 daemon 发来的一句话（工作区状态说明、通知、错误）。daemon 不知道界面用什么语言，
// 由界面在显示时翻译；译文表在 daemontext 包里，和手机控制台共用。不在表里的原样显示。
func trDaemon(s string) string {
	if currentLang() != langEN {
		return s
	}
	return daemontext.ToEnglish(s)
}

// trErr 是显示给人看的错误文字：daemon 返回的错误按当前语言翻译。
// 判断错误种类时仍用 err 本身，不要拿这里的文字比较。
func trErr(err error) string {
	if err == nil {
		return ""
	}
	return trDaemon(err.Error())
}

// newGUIClient 是界面连接 daemon 用的客户端：每个请求都带上当前界面语言，
// daemon 自己写进终端的提示（Agent 退出、评审回传）据此选语言。
func newGUIClient(addr string) *client.Client {
	c := client.New(addr)
	c.HTTP.Transport = uiLangTransport{base: http.DefaultTransport}
	return c
}

type uiLangTransport struct{ base http.RoundTripper }

func (t uiLangTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(engine.UILanguageHeader, currentLang())
	return t.base.RoundTrip(r)
}

func (a *app) syncUILocale(tag string) {
	a.ensureSignals()
	setUILang(tag)
	a.uiLocale.Set(langForTag(tag))
}

func (a *app) localeText(text string) func() string {
	a.ensureSignals()
	return func() string {
		if a.uiLocale.Get() == langEN {
			return englishText(text)
		}
		return text
	}
}
