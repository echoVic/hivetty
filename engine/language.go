package engine

import "sync/atomic"

// ── 界面语言 ──
//
// daemon 自己写进终端的几句话（Agent 退出后的提示、评审回传给 Agent 的说明）跟着界面语言走。
// 界面每次请求都带上 UILanguageHeader，daemon 记住最近一次的；没收到过时用中文。
// 接口返回的错误、状态说明不在这里翻译，由界面在显示时翻译（见 daemontext 包）。

// UILanguageHeader 是界面告诉 daemon 当前界面语言的请求头，值为 "zh" 或 "en"。
const UILanguageHeader = "X-Hivetty-Lang"

var uiLanguage atomic.Value

// SetUILanguage 记下界面当前的语言；不认识的值忽略。
func SetUILanguage(lang string) {
	if lang == "zh" || lang == "en" {
		uiLanguage.Store(lang)
	}
}

// UILanguage 是最近一次收到的界面语言（"zh" 或 "en"），没收到过时是 "zh"。
func UILanguage() string {
	if v, _ := uiLanguage.Load().(string); v != "" {
		return v
	}
	return "zh"
}

func englishUI() bool { return UILanguage() == "en" }

// bilingual 按界面语言选一句。写进终端的话界面翻译不到，只能写的时候就选好。
func bilingual(zh, en string) string {
	if englishUI() {
		return en
	}
	return zh
}
