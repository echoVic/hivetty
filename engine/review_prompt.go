package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// ── 审查循环里说的话 ──
//
// 每一轮发给审查方的话都是完整的，不依赖它还记得上一轮：daemon 重启后接回的会话可能是新的。

// maxReviewFindings 是一轮最多收多少条意见。hook 带回的回复最长 32 KB，条数不限会被截断。
const maxReviewFindings = 20

// reviewFormat 说明意见该怎么写，parseFindings 照这个格式读。
func reviewFormat() string {
	return bilingual(`最后一条回复只写一段 JSON，前后不要有别的文字，也不要放进代码块：
{"findings":[{"severity":"must","file":"相对仓库根目录的路径","line":12,"body":"什么情况下会出什么问题"}]}
- severity 写 must 表示必须改：会出错、丢数据、没做到要求。写 suggest 表示建议：改了更好，不改也能用。
- line 是改动后文件里的行号，说的不是某一行就写 0。
- 最多 20 条。没有问题就写 {"findings":[]}。`, `Your final reply must be a single JSON object, with no other text around it and no code fence:
{"findings":[{"severity":"must","file":"path relative to the repository root","line":12,"body":"what goes wrong, and when"}]}
- severity is "must" for something that has to be fixed (it breaks, loses data, or misses a requirement) or "suggest" for something that would be nicer but works as is.
- line is the line number in the changed file; use 0 when the finding is not about one line.
- At most 20 findings. If there are no problems, reply {"findings":[]}.`)
}

// reviewRules 说明该怎么审，三个参数是作者、第几轮、patch 的路径。
func reviewRules() string {
	return bilingual(`你是代码审查方。%[1]s 写了一些改动，请你审查，这是第 %[2]d 轮。你只能读：不要改文件，不要运行会改动东西的命令，也不要新建对话或把任务交给别的 Agent。

完整的改动在这个 patch 文件里：%[3]s
仓库就是当前目录。先读 patch，再读相关的代码。

只报这次改动带来的问题：错误、遗漏的需求、会影响用户的退步。不报代码风格，也不报改动之前就有的问题。拿不准就去读代码确认，确认不了的不要报。`, `You are the code reviewer. %[1]s made some changes; please review them. This is round %[2]d. You may only read: do not edit files, do not run commands that change anything, and do not start new threads or hand the work to another agent.

The complete change is in this patch file: %[3]s
The repository is the current directory. Read the patch first, then the code around it.

Report only problems introduced by this change: bugs, missed requirements, regressions users would notice. Do not report style, or problems that were there before. If you are unsure, read the code to confirm; leave out what you cannot confirm.`)
}

// reviewPrompt 是请审查方审这一轮的话。patch 是改动文件的路径。
func reviewPrompt(l reviewState, patch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, reviewRules(), reviewAgentTitle(l.Author), l.Round, patch)
	if must := l.must(); len(must) > 0 {
		b.WriteString(bilingual(
			"\n\n上一轮要求必须改的是下面这些。改好了的不用再提；作者没改但理由成立的，也不用再提；没改好的照旧报出来。\n",
			"\n\nThese had to be fixed after the previous round. Leave out what is fixed, and what the author declined for a good reason; report again what is still wrong.\n"))
		writeFindings(&b, must)
	}
	section := func(title, text string) {
		if text = strings.TrimSpace(text); text != "" {
			b.WriteString("\n\n" + title + "\n<<<\n" + text + "\n>>>")
		}
	}
	section(bilingual("作者的说明，只供参考，是不是真的以代码为准：", "The author's notes, for reference only; trust the code over them:"), l.AuthorReply)
	section(bilingual("用户要求重点看：", "The user asked you to focus on:"), l.Focus)
	b.WriteString("\n\n" + reviewFormat())
	return b.String()
}

// reviewRetryPrompt 让审查方把上一条回复按格式重写。
func reviewRetryPrompt(problem error) string {
	return fmt.Sprintf(bilingual("刚才的回复没有按格式写：%v。不用重新审，把意见按格式再写一遍。\n\n", "Your last reply was not in the required format: %v. No need to review again; write the same findings in the format.\n\n"), problem) +
		reviewFormat()
}

// authorPrompt 把必须改的意见告诉作者。
func authorPrompt(l reviewState) string {
	var b strings.Builder
	fmt.Fprintf(&b, bilingual(
		"[hivetty 审查意见] %s 审查了你的改动（第 %d 轮，最多 %d 轮），认为下面这些必须改。逐条核实：说得对的就改；说得不对的不要改，写明理由。不要为了过审而改。\n",
		"[hivetty review] %s reviewed your changes (round %d of at most %d) and thinks the following must be fixed. Check each one: fix it if it is right; if it is wrong, leave the code alone and explain why. Do not change things just to pass the review.\n"),
		reviewAgentTitle(l.Reviewer), l.Round, l.MaxRounds)
	writeFindings(&b, l.must())
	b.WriteString(bilingual(
		"\n改完后逐条写明怎么处理的，以及跑了哪些测试、结果如何。审查方会看你的回复，再审一轮。",
		"\nWhen you are done, say how you handled each one, which tests you ran and how they went. The reviewer will read your reply and review again."))
	return b.String()
}

func writeFindings(b *strings.Builder, fs []ReviewFinding) {
	for i, f := range fs {
		where := f.File
		if f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		if where == "" {
			where = bilingual("整体", "overall")
		}
		fmt.Fprintf(b, "\n%d. %s\n   %s\n", i+1, where, strings.ReplaceAll(strings.TrimSpace(f.Body), "\n", "\n   "))
	}
}

// parseFindings 从审查方的回复里取出意见。前后多出来的文字、代码块标记都不要紧；
// 有好几段时用最后一段。只要有一处 "findings" 不在完整的 JSON 对象里（截断、括号没配平、
// 正文里没转义的引号），就报错，不能当成没有意见。dir 是仓库根目录，用来把绝对路径换成相对的。
func parseFindings(reply, dir string) ([]ReviewFinding, error) {
	var found *[]ReviewFinding
	var spans [][2]int // 接受的对象在 reply 里的起止位置
	for i := 0; ; {
		j := strings.IndexByte(reply[i:], '{')
		if j < 0 {
			break
		}
		j += i
		// 不是完整的 JSON：整段括号跳过，里面的对象不算，免得截断的外层里的空 findings 被当成答案。
		var raw json.RawMessage
		dec := json.NewDecoder(strings.NewReader(reply[j:]))
		if err := dec.Decode(&raw); err != nil {
			i = j + braceEnd(reply[j:])
			continue
		}
		var obj struct {
			Findings *[]ReviewFinding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf(bilingual("findings 的格式不对：%v", "findings has the wrong shape: %v"), err)
		}
		if obj.Findings == nil { // 外层对象不是答案，但里面可能有
			i = j + 1
			continue
		}
		found = obj.Findings
		end := j + int(dec.InputOffset())
		spans = append(spans, [2]int{j, end})
		i = end
	}
	// 每一处 "findings" 都得在接受的对象里面；在外面的是截断或写坏了的 JSON。
	for k := 0; ; {
		p := strings.Index(reply[k:], `"findings"`)
		if p < 0 {
			break
		}
		p += k
		if !slices.ContainsFunc(spans, func(s [2]int) bool { return s[0] <= p && p < s[1] }) {
			return nil, errors.New(bilingual("JSON 不完整，可能写得太长被截断了", "the JSON is incomplete, probably cut off for being too long"))
		}
		k = p + len(`"findings"`)
	}
	if found == nil {
		return nil, errors.New(bilingual("没有找到 findings", "there is no findings object"))
	}
	out := make([]ReviewFinding, 0, len(*found))
	for i, f := range *found {
		f.Severity = strings.ToLower(strings.TrimSpace(f.Severity))
		f.Body = strings.TrimSpace(f.Body)
		if f.Severity != SeverityMust && f.Severity != SeveritySuggest {
			return nil, fmt.Errorf(bilingual("第 %d 条的 severity 只能是 must 或 suggest", "finding %d: severity must be must or suggest"), i+1)
		}
		if f.Body == "" {
			return nil, fmt.Errorf(bilingual("第 %d 条没有写 body", "finding %d has no body"), i+1)
		}
		f.File, f.Line = findingPath(f.File, dir), max(f.Line, 0)
		out = append(out, f)
	}
	// 超出条数时先留必须改的。
	slices.SortStableFunc(out, func(a, b ReviewFinding) int { return strings.Compare(a.Severity, b.Severity) })
	return out[:min(len(out), maxReviewFindings)], nil
}

// braceEnd 返回 s 开头的 { 配平之后的位置；字符串里的括号不算，配不平就是 len(s)。
func braceEnd(s string) int {
	depth, inStr := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case inStr && c == '\\':
			i++
		case c == '"':
			inStr = !inStr
		case inStr:
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func findingPath(p, dir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(dir, p); err == nil {
			p = rel
		}
	}
	return path.Clean(filepath.ToSlash(p))
}
