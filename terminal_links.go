package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// isExternalLink 判断链接是否为外部 URL（http / https / ftp / mailto）。
func isExternalLink(link string) bool {
	low := strings.ToLower(strings.TrimSpace(link))
	return strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "ftp://") ||
		strings.HasPrefix(low, "mailto:")
}

func isHTTPOrHTTPS(link string) bool {
	low := strings.ToLower(strings.TrimSpace(link))
	return strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://")
}

// sanitizeTerminalURL 清理终端里识别或 OSC 8 传入的 URL：
// 在第一个非 ASCII 字符（如中文全角标点 `（`，`、`、`→`）、控制字符、反引号 “ ` “、引号或尖括号处截断，
// 并剥除尾部句末标点与未在 URL 内成对出现的右括号 `)` / `]` / `}`。
func sanitizeTerminalURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !isExternalLink(s) {
		return s
	}

	for i, r := range s {
		if r <= 0x20 || r >= 0x7f || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>' || r == '\\' {
			s = s[:i]
			break
		}
	}

	s = trimTrailingURLPunct(s)
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "mailto:"):
		if strings.TrimSpace(s[len("mailto:"):]) == "" {
			return ""
		}
	default:
		idx := strings.Index(s, "://")
		if idx < 0 || strings.TrimSpace(s[idx+3:]) == "" {
			return ""
		}
	}
	return s
}

func trimTrailingURLPunct(u string) string {
	for len(u) > 0 {
		switch last := u[len(u)-1]; last {
		case '.', ',', ';', ':', '!', '?':
			u = u[:len(u)-1]
			continue
		case ')', ']', '}':
			var open string
			switch last {
			case ')':
				open = "("
			case ']':
				open = "["
			case '}':
				open = "{"
			}
			if strings.Count(u, open) < strings.Count(u, string(last)) {
				u = u[:len(u)-1]
				continue
			}
		}
		return u
	}
	return u
}

// ── 流式 OSC 8 超链接清洗器 ────────────────────────────────────────────────
//
// 修复 Claude Code 等 TUI 对 `https://.../merge_requests/1711（!1711，`branch`）`
// 生成的脏 OSC 8 超链接：在字节流喂给 Ghostty VT 之前清洗 URI，并在可见文本包含
// 脏后缀时把 OSC 8 闭合标签精确提前到 clean URL 末尾，同时保持显示文字与列宽零变化。

type osc8State uint8

const (
	oscStateNormal osc8State = iota
	oscStateESC
	oscStateOSCBracket
	oscStateOSC8
	oscStateHeader
	oscStateHeaderESC
	oscStateDirtyBody
	oscStateDirtyESC
	oscStateDirtyCSI
	oscStateDirtyOSC
	oscStateDirtyOSC8
	oscStateCloseHeader
	oscStateCloseHeaderESC
)

const osc8MaxBuffer = 4096

type osc8Sanitizer struct {
	state       osc8State
	headerBuf   []byte
	dirtyParams string
	dirtyURI    string
	dirtyClean  string
	dirtyOpenST string
	dirtyBody   []byte
	csiBuf      []byte
	closeBuf    []byte
}

func (s *osc8Sanitizer) reset() {
	s.state = oscStateNormal
	s.headerBuf = s.headerBuf[:0]
	s.resetDirty()
	s.csiBuf = s.csiBuf[:0]
	s.closeBuf = s.closeBuf[:0]
}

func (s *osc8Sanitizer) resetDirty() {
	s.state = oscStateNormal
	s.dirtyParams = ""
	s.dirtyURI = ""
	s.dirtyClean = ""
	s.dirtyOpenST = ""
	s.dirtyBody = s.dirtyBody[:0]
}

// Process 处理一段终端输出字节流，返回清洗后的字节流。
// 对干净的文本和干净的 OSC 8 链接保持完全原样透传。
func (s *osc8Sanitizer) Process(chunk []byte) []byte {
	if len(chunk) == 0 {
		return nil
	}
	// 快路径：正常状态且整块都不含 ESC，零拷贝返回
	if s.state == oscStateNormal && bytes.IndexByte(chunk, 0x1b) < 0 {
		return chunk
	}

	var out bytes.Buffer
	out.Grow(len(chunk))

	for _, b := range chunk {
		s.step(b, &out)
	}
	return out.Bytes()
}

func (s *osc8Sanitizer) step(b byte, out *bytes.Buffer) {
	switch s.state {
	case oscStateNormal:
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateESC:
		if b == ']' {
			s.state = oscStateOSCBracket
			return
		}
		out.WriteByte(0x1b)
		s.state = oscStateNormal
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateOSCBracket:
		if b == '8' {
			s.state = oscStateOSC8
			return
		}
		out.WriteString("\x1b]")
		s.state = oscStateNormal
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateOSC8:
		if b == ';' {
			s.headerBuf = s.headerBuf[:0]
			s.state = oscStateHeader
			return
		}
		out.WriteString("\x1b]8")
		s.state = oscStateNormal
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateHeader:
		switch {
		case b == 0x07:
			s.finishOpenHeader("\x07", out)
		case b == 0x1b:
			s.state = oscStateHeaderESC
		case b == '\r' || b == '\n' || len(s.headerBuf) >= osc8MaxBuffer:
			out.WriteString("\x1b]8;")
			out.Write(s.headerBuf)
			out.WriteByte(b)
			s.headerBuf = s.headerBuf[:0]
			s.state = oscStateNormal
		default:
			s.headerBuf = append(s.headerBuf, b)
		}

	case oscStateHeaderESC:
		if b == '\\' {
			s.finishOpenHeader("\x1b\\", out)
			return
		}
		out.WriteString("\x1b]8;")
		out.Write(s.headerBuf)
		out.WriteByte(0x1b)
		s.headerBuf = s.headerBuf[:0]
		s.state = oscStateNormal
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateDirtyBody:
		switch {
		case b == 0x1b:
			s.state = oscStateDirtyESC
		case b == '\r' || b == '\n' || len(s.dirtyBody) >= osc8MaxBuffer:
			s.flushDirtySafety(out)
			out.WriteByte(b)
		default:
			s.dirtyBody = append(s.dirtyBody, b)
		}

	case oscStateDirtyESC:
		switch b {
		case ']':
			s.state = oscStateDirtyOSC
		case '[':
			s.csiBuf = s.csiBuf[:0]
			s.state = oscStateDirtyCSI
		default:
			s.flushDirtySafety(out)
			out.WriteByte(0x1b)
			if b == 0x1b {
				s.state = oscStateESC
				return
			}
			out.WriteByte(b)
		}

	case oscStateDirtyCSI:
		if b >= 0x40 && b <= 0x7e {
			if b == 'm' && len(s.dirtyBody)+2+len(s.csiBuf)+1 <= osc8MaxBuffer {
				s.dirtyBody = append(s.dirtyBody, 0x1b, '[')
				s.dirtyBody = append(s.dirtyBody, s.csiBuf...)
				s.dirtyBody = append(s.dirtyBody, 'm')
				s.csiBuf = s.csiBuf[:0]
				s.state = oscStateDirtyBody
				return
			}
			s.flushDirtySafety(out)
			out.WriteString("\x1b[")
			out.Write(s.csiBuf)
			out.WriteByte(b)
			s.csiBuf = s.csiBuf[:0]
			return
		}
		if b == '\r' || b == '\n' || len(s.csiBuf) >= 128 {
			s.flushDirtySafety(out)
			out.WriteString("\x1b[")
			out.Write(s.csiBuf)
			out.WriteByte(b)
			s.csiBuf = s.csiBuf[:0]
			return
		}
		s.csiBuf = append(s.csiBuf, b)

	case oscStateDirtyOSC:
		if b == '8' {
			s.state = oscStateDirtyOSC8
			return
		}
		s.flushDirtySafety(out)
		out.WriteString("\x1b]")
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateDirtyOSC8:
		if b == ';' {
			s.closeBuf = s.closeBuf[:0]
			s.state = oscStateCloseHeader
			return
		}
		s.flushDirtySafety(out)
		out.WriteString("\x1b]8")
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)

	case oscStateCloseHeader:
		switch {
		case b == 0x07:
			s.finishCloseHeader("\x07", out)
		case b == 0x1b:
			s.state = oscStateCloseHeaderESC
		case b == '\r' || b == '\n' || len(s.closeBuf) >= osc8MaxBuffer:
			s.flushDirtySafety(out)
			out.WriteString("\x1b]8;")
			out.Write(s.closeBuf)
			out.WriteByte(b)
			s.closeBuf = s.closeBuf[:0]
		default:
			s.closeBuf = append(s.closeBuf, b)
		}

	case oscStateCloseHeaderESC:
		if b == '\\' {
			s.finishCloseHeader("\x1b\\", out)
			return
		}
		s.flushDirtySafety(out)
		out.WriteString("\x1b]8;")
		out.Write(s.closeBuf)
		out.WriteByte(0x1b)
		s.closeBuf = s.closeBuf[:0]
		if b == 0x1b {
			s.state = oscStateESC
			return
		}
		out.WriteByte(b)
	}
}

func (s *osc8Sanitizer) finishOpenHeader(st string, out *bytes.Buffer) {
	raw := string(s.headerBuf)
	s.headerBuf = s.headerBuf[:0]

	semi := strings.IndexByte(raw, ';')
	if semi < 0 {
		out.WriteString("\x1b]8;")
		out.WriteString(raw)
		out.WriteString(st)
		s.state = oscStateNormal
		return
	}
	params := raw[:semi]
	uri := raw[semi+1:]
	if uri == "" || !isHTTPOrHTTPS(uri) {
		out.WriteString("\x1b]8;")
		out.WriteString(raw)
		out.WriteString(st)
		s.state = oscStateNormal
		return
	}
	clean := sanitizeTerminalURL(uri)
	if clean == "" || clean == uri {
		out.WriteString("\x1b]8;")
		out.WriteString(raw)
		out.WriteString(st)
		s.state = oscStateNormal
		return
	}

	s.dirtyParams = params
	s.dirtyURI = uri
	s.dirtyClean = clean
	s.dirtyOpenST = st
	s.dirtyBody = s.dirtyBody[:0]
	s.state = oscStateDirtyBody
}

func (s *osc8Sanitizer) flushDirtySafety(out *bytes.Buffer) {
	s.emitResolvedDirty(";", s.dirtyOpenST, false, out)
	s.resetDirty()
}

func (s *osc8Sanitizer) finishCloseHeader(closeST string, out *bytes.Buffer) {
	nextRaw := string(s.closeBuf)
	s.closeBuf = s.closeBuf[:0]

	semi := strings.IndexByte(nextRaw, ';')
	nextURI := ""
	if semi >= 0 {
		nextURI = nextRaw[semi+1:]
	}

	if nextURI == "" {
		s.emitResolvedDirty(nextRaw, closeST, true, out)
		s.reset()
		return
	}

	// 未闭合前一个 OSC 8 就直接开启下一个：先闭合当前清洗后的段，再处理新头
	s.emitResolvedDirty(";", s.dirtyOpenST, true, out)
	s.headerBuf = append(s.headerBuf[:0], nextRaw...)
	s.dirtyParams = ""
	s.dirtyURI = ""
	s.dirtyClean = ""
	s.dirtyOpenST = ""
	s.dirtyBody = s.dirtyBody[:0]
	s.finishOpenHeader(closeST, out)
}

func (s *osc8Sanitizer) emitResolvedDirty(closeHeader, closeST string, writeClose bool, out *bytes.Buffer) {
	if closeHeader == "" {
		closeHeader = ";"
	}
	openSeq := "\x1b]8;" + s.dirtyParams + ";" + s.dirtyClean + s.dirtyOpenST
	closeSeq := "\x1b]8;" + closeHeader + closeST

	visible, visToRaw := stripSGRWithMap(s.dirtyBody)
	pos := strings.Index(s.dirtyURI, string(visible))
	if pos >= 0 && len(visible) > 0 {
		cleanLen := len(s.dirtyClean)
		switch {
		case pos >= cleanLen:
			// 整段位于截断后的垃圾后缀内（例如软折行的第二行）：剥离超链接与 SGR 下划线，仅输出纯文本
			out.Write(stripUnderlineSGR(s.dirtyBody))
			return
		case pos+len(visible) <= cleanLen:
			// 整段均在清洗后 URL 范围内
			out.WriteString(openSeq)
			out.Write(s.dirtyBody)
			if writeClose {
				out.WriteString(closeSeq)
			}
			return
		default:
			// 恰好跨越 clean URL 末尾（典型单行自链接，或跨行末尾部分）
			splitVis := cleanLen - pos
			splitRaw := visToRaw[splitVis-1] + 1
			head := s.dirtyBody[:splitRaw]
			tail := s.dirtyBody[splitRaw:]
			out.WriteString(openSeq)
			out.Write(head)
			out.WriteString(closeSeq)
			if hasUnderlineOn(head) {
				out.WriteString("\x1b[24m")
			}
			out.Write(tail)
			return
		}
	}

	// 自定义显示文本（如 "查看 MR"）：仅修复目标 URI
	out.WriteString(openSeq)
	out.Write(s.dirtyBody)
	if writeClose {
		out.WriteString(closeSeq)
	}
}

// stripSGRWithMap 提取去掉 CSI SGR (\x1b[...m) 之后的可见字节及每个可见字节在 raw 中的偏移。
func stripSGRWithMap(raw []byte) (visible []byte, visToRaw []int) {
	visible = make([]byte, 0, len(raw))
	visToRaw = make([]int, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == '[' {
			j := i + 2
			for j < len(raw) && raw[j] >= 0x20 && raw[j] <= 0x3f {
				j++
			}
			if j < len(raw) && raw[j] == 'm' {
				i = j + 1
				continue
			}
		}
		visible = append(visible, raw[i])
		visToRaw = append(visToRaw, i)
		i++
	}
	return visible, visToRaw
}

func hasUnderlineOn(raw []byte) bool {
	on := false
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == '[' {
			j := i + 2
			for j < len(raw) && raw[j] >= 0x20 && raw[j] <= 0x3f {
				j++
			}
			if j < len(raw) && raw[j] == 'm' {
				params := string(raw[i+2 : j])
				if params == "" {
					on = false
				} else {
					for _, part := range strings.Split(params, ";") {
						switch {
						case part == "" || part == "0" || part == "24" || part == "4:0":
							on = false
						case part == "4" || strings.HasPrefix(part, "4:"):
							on = true
						}
					}
				}
				i = j + 1
				continue
			}
		}
		i++
	}
	return on
}

func stripUnderlineSGR(raw []byte) []byte {
	if bytes.Index(raw, []byte("\x1b[")) < 0 {
		return raw
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b && i+1 < len(raw) && raw[i+1] == '[' {
			j := i + 2
			for j < len(raw) && raw[j] >= 0x20 && raw[j] <= 0x3f {
				j++
			}
			if j < len(raw) && raw[j] == 'm' {
				params := string(raw[i+2 : j])
				if params != "" {
					parts := strings.Split(params, ";")
					var kept []string
					removed := false
					for _, part := range parts {
						if part == "4" || (strings.HasPrefix(part, "4:") && part != "4:0") {
							removed = true
							continue
						}
						kept = append(kept, part)
					}
					if removed {
						if len(kept) > 0 {
							out.WriteString("\x1b[")
							out.WriteString(strings.Join(kept, ";"))
							out.WriteByte('m')
						}
						i = j + 1
						continue
					}
				}
			}
		}
		out.WriteByte(raw[i])
		i++
	}
	return out.Bytes()
}

// ── MR / PR 链接识别与流式扫描 ─────────────────────────────────────────────

type reviewLink struct {
	Kind   string // "MR" 或 "PR"
	Number int
	Repo   string
	URL    string
	Title  string
	State  string
}

func (r reviewLink) ShortLabel() string {
	if r.Kind == "MR" {
		return fmt.Sprintf("MR !%d", r.Number)
	}
	return fmt.Sprintf("PR #%d", r.Number)
}

var (
	mrLinkRe       = regexp.MustCompile(`^(https?://[^/]+/(.+?)(?:/-)?/merge_requests/(\d+))(?:[/?#].*)?$`)
	prLinkRe       = regexp.MustCompile(`^(https?://[^/]+/(.+?)/(?:pull|pulls|pull-requests)/(\d+))(?:[/?#].*)?$`)
	rawHTTPURLScan = regexp.MustCompile(`https?://[^\s"'<>` + "`" + `\x00-\x1f\x7f-\x{10ffff}]+`)
)

func isMergeRequestURL(u string) bool {
	return mrLinkRe.MatchString(sanitizeTerminalURL(u))
}

func formatReviewLabel(u string, num int) string {
	if isMergeRequestURL(u) {
		return fmt.Sprintf("MR !%d", num)
	}
	return fmt.Sprintf("PR #%d", num)
}

// parseReviewLink 解析 GitLab / code.byted.org MR 与 GitHub / Gitee / Bitbucket PR 链接。
func parseReviewLink(rawURL string) (reviewLink, bool) {
	clean := sanitizeTerminalURL(rawURL)
	if clean == "" {
		return reviewLink{}, false
	}
	if m := mrLinkRe.FindStringSubmatch(clean); len(m) == 4 {
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			return reviewLink{}, false
		}
		repo := strings.TrimSuffix(strings.Trim(m[2], "/"), "/-")
		return reviewLink{
			Kind:   "MR",
			Number: num,
			Repo:   repo,
			URL:    m[1],
		}, true
	}
	if m := prLinkRe.FindStringSubmatch(clean); len(m) == 4 {
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			return reviewLink{}, false
		}
		return reviewLink{
			Kind:   "PR",
			Number: num,
			Repo:   strings.Trim(m[2], "/"),
			URL:    m[1],
		}, true
	}
	return reviewLink{}, false
}

// reviewLinkScanner 在终端二进制输出流中增量识别 MR / PR URL（跨分片、抗 ANSI 控制序列）。
type reviewLinkScanner struct {
	tail    string
	emitted map[string]bool
	lastURL string
	onFound func(reviewLink)
}

func newReviewLinkScanner(onFound func(reviewLink)) *reviewLinkScanner {
	return &reviewLinkScanner{
		emitted: map[string]bool{},
		onFound: onFound,
	}
}

func (s *reviewLinkScanner) Feed(chunk []byte) {
	if s == nil || s.onFound == nil || len(chunk) == 0 {
		return
	}
	text := s.tail + stripANSIForURLScan(chunk)
	s.tail = ""

	matches := rawHTTPURLScan.FindAllStringIndex(text, -1)
	for idx, m := range matches {
		// 若最后一个匹配紧贴 chunk 末尾，先暂存尾部等待后续字节确认边界（避免把 !1711 提前拆成 !17）
		if idx == len(matches)-1 && m[1] == len(text) && m[1]-m[0] < 512 {
			s.tail = text[m[0]:m[1]]
			break
		}
		if ref, ok := parseReviewLink(text[m[0]:m[1]]); ok {
			if !s.emitted[ref.URL] || s.lastURL != ref.URL {
				s.emitted[ref.URL] = true
				s.lastURL = ref.URL
				s.onFound(ref)
			}
		}
	}

	// 若未命中完整 http:// 前缀但结尾正好停在部分协议前（如 "https:/"），也保留极短尾巴以防跨包切割
	if s.tail == "" && len(text) > 0 {
		const maxProto = len("https://")
		tailStart := max(0, len(text)-maxProto)
		suffix := text[tailStart:]
		if idx := strings.LastIndexByte(suffix, 'h'); idx >= 0 {
			cand := suffix[idx:]
			if strings.HasPrefix("https://", cand) || strings.HasPrefix("http://", cand) {
				s.tail = cand
			}
		}
	}
}

func stripANSIForURLScan(chunk []byte) string {
	var b strings.Builder
	b.Grow(len(chunk))
	for i := 0; i < len(chunk); {
		if chunk[i] == 0x1b && i+1 < len(chunk) {
			switch chunk[i+1] {
			case '[':
				j := i + 2
				for j < len(chunk) && chunk[j] >= 0x20 && chunk[j] <= 0x3f {
					j++
				}
				if j < len(chunk) && chunk[j] >= 0x40 && chunk[j] <= 0x7e {
					// SGR 样式保留无缝连接；光标移动类控制符插入空格隔离邻接列文本
					if chunk[j] != 'm' {
						b.WriteByte(' ')
					}
					i = j + 1
					continue
				}
			case ']':
				j := i + 2
				terminated := false
				for j < len(chunk) {
					if chunk[j] == 0x07 {
						j++
						terminated = true
						break
					}
					if chunk[j] == 0x1b && j+1 < len(chunk) && chunk[j+1] == '\\' {
						j += 2
						terminated = true
						break
					}
					j++
				}
				if terminated {
					b.WriteByte(' ')
					i = j
					continue
				}
			}
		}
		if chunk[i] < 0x20 {
			b.WriteByte(' ')
			i++
			continue
		}
		r, sz := utf8.DecodeRune(chunk[i:])
		if r == utf8.RuneError && sz == 1 {
			b.WriteByte(' ')
			i++
			continue
		}
		b.WriteRune(r)
		i += sz
	}
	return b.String()
}

// ── 工作区 MR / PR 状态聚合与交互组件 ───────────────────────────────────────

func (a *app) recordDetectedReviewLink(sid string, ref reviewLink) {
	if sid == "" || ref.URL == "" {
		return
	}
	if a.detectedMRs == nil {
		a.detectedMRs = map[string][]reviewLink{}
	}
	list := a.detectedMRs[sid]
	if len(list) > 0 && list[0].URL == ref.URL {
		return
	}
	filtered := make([]reviewLink, 0, len(list)+1)
	filtered = append(filtered, ref)
	for _, item := range list {
		if item.URL == ref.URL {
			continue
		}
		filtered = append(filtered, item)
		if len(filtered) >= 12 {
			break
		}
	}
	a.detectedMRs[sid] = filtered
}

func (a *app) workspaceReviewLinks(wid string) []reviewLink {
	var out []reviewLink
	seen := map[string]bool{}

	if pr := a.prMap[wid]; pr != nil && pr.URL != "" {
		if ref, ok := parseReviewLink(pr.URL); ok {
			ref.Title = pr.Title
			ref.State = pr.State
			out = append(out, ref)
			seen[ref.URL] = true
		} else if pr.Number > 0 {
			u := sanitizeTerminalURL(pr.URL)
			if u != "" {
				kind := "PR"
				if isMergeRequestURL(u) {
					kind = "MR"
				}
				out = append(out, reviewLink{
					Kind:   kind,
					Number: pr.Number,
					URL:    u,
					Title:  pr.Title,
					State:  pr.State,
				})
				seen[u] = true
			}
		}
	}

	for _, ref := range a.detectedMRs[wid] {
		if seen[ref.URL] {
			continue
		}
		seen[ref.URL] = true
		out = append(out, ref)
	}
	return out
}

func (a *app) workspacePrimaryPR(wid string) *client.PRStatus {
	if pr := a.prMap[wid]; pr != nil && (pr.Number > 0 || pr.URL != "") {
		return pr
	}
	list := a.detectedMRs[wid]
	if len(list) == 0 {
		return nil
	}
	first := list[0]
	return &client.PRStatus{
		Number: first.Number,
		URL:    first.URL,
		State:  "OPEN",
		Title:  first.Title,
	}
}

func (a *app) openReviewMenu(m *ui.Menu, c *ui.Context, links []reviewLink) {
	if len(links) == 0 {
		return
	}
	primary := links[0]
	lbl := primary.ShortLabel()
	if m.Item("在浏览器打开 "+lbl).Chosen() && !a.skipDial {
		_ = mygo.Shell.OpenExternal(primary.URL)
	}
	if m.Item("复制 " + lbl + " 链接").Chosen() {
		a.copyReviewURL(c, primary.URL)
	}
	if m.Item("在 Web Tab 打开").Chosen() {
		a.openWebPreview(primary.URL)
	}
	if len(links) > 1 {
		m.Separator()
		for _, item := range links {
			itemLbl := item.ShortLabel()
			if item.Repo != "" {
				itemLbl += " · " + item.Repo
			}
			u := item.URL
			if m.Item("打开 "+itemLbl).Chosen() && !a.skipDial {
				_ = mygo.Shell.OpenExternal(u)
			}
		}
	}
}

func (a *app) copyReviewURL(c *ui.Context, rawURL string) {
	u := sanitizeTerminalURL(rawURL)
	if u == "" {
		return
	}
	c.WriteClipboardThen(u, func(err error) {
		a.update(func() {
			if err != nil {
				a.notifyErr("复制链接失败", err)
			} else {
				a.notify("已复制链接: " + u)
			}
		})
	})
}

func (a *app) paneReviewPill(c *ui.Context, t *ui.Theme, wid string, links []reviewLink) {
	if len(links) == 0 {
		return
	}
	pal := a.palette()
	primary := links[0]
	label := primary.ShortLabel()
	if len(links) > 1 {
		label = fmt.Sprintf("%s ·%d", label, len(links))
	}
	tip := primary.URL + " · 点击在浏览器打开"
	if primary.Title != "" {
		tip = primary.Title + " · " + tip
	}

	sb := ui.SplitButton(c.Key("pane-mr-"+wid), label)
	sb.Group.Height(24).Radius(radiusSm).Background(ui.Hex(pal.Accent).Alpha(0.14))
	sb.Button.FontSize(11).FontWeight(uiWeightMedium).TextColor(ui.Hex(pal.Accent)).
		Padding(0, 7, 0, 7).Tooltip(tip)
	sb.Arrow.Label("MR/PR 链接操作").Padding(0, 4, 0, 4).TextColor(ui.Hex(pal.Accent)).
		Tooltip("打开、复制或在 WebView 预览")
	sb.Arrow.PopoverMenuButton(func(m *ui.Menu) {
		a.openReviewMenu(m, c, links)
	}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
	if sb.Button.Clicked() && !a.skipDial {
		_ = mygo.Shell.OpenExternal(primary.URL)
	}
}

func (a *app) renderHoveredLinkPreview(c *ui.Context, t *ui.Theme, wsDir, rawLink string, isPath bool, at, viewBounds ui.Rect) {
	pal := a.palette()
	var badge, displayText, actionHint string

	if isPath {
		p, line := parseLinkPathAndLine(rawLink)
		if p == "" {
			p = strings.TrimSpace(rawLink)
		}
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		} else if !filepath.IsAbs(p) && wsDir != "" {
			p = filepath.Join(wsDir, p)
		}
		displayText = a.shortHomePath(p)
		if line > 0 {
			displayText = fmt.Sprintf("%s:%d", displayText, line)
		}
		if isPreviewableFile(p) {
			actionHint = "⌘点击 预览"
		} else {
			actionHint = "⌘点击 打开"
		}
	} else {
		clean := sanitizeTerminalURL(rawLink)
		if clean == "" {
			clean = strings.TrimSpace(rawLink)
		}
		displayText = clean
		if ref, ok := parseReviewLink(clean); ok {
			badge = ref.ShortLabel()
			actionHint = "⌘点击 打开"
		} else {
			actionHint = "⌘点击 浏览器打开"
		}
	}

	if displayText == "" {
		return
	}

	pill := ui.Row(c.Key("term-link-preview")).
		Absolute().Bottom(8).
		PassThrough().ZIndex(20).MaxWidth(540).
		Padding(5, 10, 5, 10).Gap(7).AlignItems(ui.Center).
		Radius(radiusMd).
		Background(ui.Hex(pal.Surface).Alpha(0.95)).
		Border(1, ui.Hex(pal.BorderStrong))

	// 若当前悬停链接正位于终端左下角底部区域，自动翻到右下角避让
	if viewBounds.H > 0 && at.Y+at.H > viewBounds.H-56 && at.X < viewBounds.W*0.65 {
		pill.Right(10)
	} else {
		pill.Left(10)
	}

	pill.Children(func() {
		if badge != "" {
			ui.Row(c).Padding(1, 6, 1, 6).Radius(radiusXs).
				Background(ui.Hex(pal.Accent).Alpha(0.16)).AlignItems(ui.Center).Children(func() {
				ui.Text(c, badge).FontSize(10).FontWeight(uiWeightSemibold).
					Font(uiMonoFontFamily).TextColor(ui.Hex(pal.Accent)).SingleLine()
			})
		} else if isPath {
			renderUIIcon(c, iconDocText, 12, ui.Hex(pal.Accent))
		} else {
			renderUIIcon(c, iconGlobe, 12, ui.Hex(pal.Port))
		}

		ui.Text(c, displayText).FontSize(11).Font(uiMonoFontFamily).
			TextColor(ui.Hex(pal.Text)).SingleLine().Shrink(1)
		ui.Text(c, actionHint).FontSize(10).TextColor(t.TextMuted).SingleLine().Shrink(0)
	})
}
