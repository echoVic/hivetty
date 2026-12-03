package daemontext

import (
	"bytes"
	"encoding/json"
	"sort"
)

// PhoneScriptPath 是手机控制台用的那份表，相对仓库根目录。
const PhoneScriptPath = "remote/web/daemon_texts.js"

// PhoneScript 生成手机控制台用的表（remote/web/daemon_texts.js 的内容）：同一张 English，
// 页面里的 HVI18n.td 用它按同样的规则翻译。
func PhoneScript() []byte {
	keys := make([]string, 0, len(English))
	for k := range English {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteString("'use strict';\n")
	b.WriteString("// 由 go generate ./daemontext 从 daemontext/english.go 生成，不要手改。\n")
	b.WriteString("// daemon 发出的文字（错误、工作区状态说明）的英文；键是 daemon 代码里的格式串，规则见 i18n.js 的 daemonText。\n")
	b.WriteString("(function (root) {\n  root.HV_DAEMON_TEXTS = {\n")
	for _, k := range keys {
		kj, _ := json.Marshal(k)
		vj, _ := json.Marshal(English[k])
		b.WriteString("    ")
		b.Write(kj)
		b.WriteString(": ")
		b.Write(vj)
		b.WriteString(",\n")
	}
	b.WriteString("  };\n})(typeof globalThis !== 'undefined' ? globalThis : this);\n")
	return b.Bytes()
}
