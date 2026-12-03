// Package daemontext 把 daemon 发出的文字翻译成英文：接口返回的错误、工作区状态说明、通知标题。
//
// daemon 不知道看的人用什么语言，这些话在显示的地方翻译：桌面界面直接调用 ToEnglish，
// 手机控制台用生成出来的 remote/web/daemon_texts.js（同一张表，go generate ./daemontext 重新生成）。
// 表的键是 daemon 代码里写的格式串，%s %d %q %v %w 处可以是任意内容；
// %s %v %w 处的内容（通常是下层错误）会再翻译一次。不在表里的原样返回。
// daemontext_test.go 会扫描 daemon 那边的代码，确保每一句都在表里。
package daemontext

//go:generate go run ./gen

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// verbRE 匹配一个格式动词：%% 或 %[标志][宽度][.精度]动词。
var verbRE = regexp.MustCompile(`%(?:%|[-+# 0]*\d*(?:\.\d+)?[a-zA-Z])`)

// Verbs 返回格式串里的动词（不含 %%），按出现顺序。
func Verbs(format string) []string {
	var out []string
	for _, v := range verbRE.FindAllString(format, -1) {
		if v != "%%" {
			out = append(out, v)
		}
	}
	return out
}

// HasHan 判断文字里有没有汉字。
func HasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

type pattern struct {
	re     *regexp.Regexp
	en     string // 译文，动词都换成 %s
	nested []bool // 第 i 个参数要不要再翻译一次
	weight int    // 固定文字的长度：越长越具体，先试
	key    string
}

var (
	patternsOnce sync.Once
	patterns     []pattern
)

func compiled() []pattern {
	patternsOnce.Do(func() {
		for zh, en := range English {
			locs := verbRE.FindAllStringIndex(zh, -1)
			var b strings.Builder
			b.WriteString(`(?s)^`)
			var nested []bool
			last, weight := 0, 0
			for _, l := range locs {
				b.WriteString(regexp.QuoteMeta(zh[last:l[0]]))
				weight += utf8.RuneCountInString(zh[last:l[0]])
				if v := zh[l[0]:l[1]]; v == "%%" {
					b.WriteString("%")
					weight++
				} else {
					b.WriteString("(.*?)")
					nested = append(nested, strings.ContainsAny(v[len(v)-1:], "svw"))
				}
				last = l[1]
			}
			if len(nested) == 0 {
				continue // 没有参数的直接查表
			}
			b.WriteString(regexp.QuoteMeta(zh[last:]))
			b.WriteString("$")
			weight += utf8.RuneCountInString(zh[last:])
			enFmt := verbRE.ReplaceAllStringFunc(en, func(v string) string {
				if v == "%%" {
					return v
				}
				return "%s"
			})
			patterns = append(patterns, pattern{re: regexp.MustCompile(b.String()), en: enFmt, nested: nested, weight: weight, key: zh})
		}
		sort.Slice(patterns, func(i, j int) bool {
			if patterns[i].weight != patterns[j].weight {
				return patterns[i].weight > patterns[j].weight
			}
			return patterns[i].key < patterns[j].key
		})
	})
	return patterns
}

// 翻译结果的缓存：状态说明每帧都要显示，同一句话不必每次都匹配一遍。
var (
	cache     sync.Map
	cacheSize atomic.Int64
)

const cacheLimit = 4096

// ToEnglish 把 daemon 发出的一句话翻译成英文；不认识的原样返回。
func ToEnglish(s string) string {
	if !HasHan(s) {
		return s
	}
	if v, ok := cache.Load(s); ok {
		return v.(string)
	}
	out := translate(s, 0)
	if cacheSize.Add(1) > cacheLimit {
		cache.Clear()
		cacheSize.Store(0)
	}
	cache.Store(s, out)
	return out
}

func translate(s string, depth int) string {
	if depth > 8 || !HasHan(s) {
		return s
	}
	if en, ok := English[s]; ok {
		return en
	}
	for _, p := range compiled() {
		m := p.re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		args := make([]any, len(p.nested))
		for i, again := range p.nested {
			g := m[i+1]
			if again {
				g = translate(g, depth+1)
			}
			args[i] = g
		}
		return fmt.Sprintf(p.en, args...)
	}
	// 外面又包了一层（如 "HTTP 500: …"、界面自己加的前缀）：翻译冒号后面的部分。
	for _, sep := range []string{": ", "："} {
		if i := strings.Index(s, sep); i >= 0 {
			rest := s[i+len(sep):]
			if tail := translate(rest, depth+1); tail != rest {
				return s[:i] + ": " + tail
			}
		}
	}
	return s
}
