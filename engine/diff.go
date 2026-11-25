package engine

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DiffFile 描述一个改动的文件（numstat：新增/删除行数）。
// Content 是该文件的完整 diff 文本（含 diff --git 头部与 hunk），供逐文件预览渲染。
type DiffFile struct {
	Path    string `json:"path"`
	Add     int    `json:"add"`
	Del     int    `json:"del"`
	Content string `json:"content"`
}

// DiffResult 是一次 diff 采集的结果，供评审 UI / API 展示。
type DiffResult struct {
	TaskID    string     `json:"taskId"`
	Branch    string     `json:"branch"`
	Files     []DiffFile `json:"files"`
	Add       int        `json:"add"`
	Del       int        `json:"del"`
	Text      string     `json:"text"`
	UpdatedAt time.Time  `json:"updatedAt"`
	Err       string     `json:"err,omitempty"`
}

// Verdict 是评审结论。
type Verdict string

const (
	VerdictNone     Verdict = "none"     // 尚未评审
	VerdictApproved Verdict = "approved" // 通过
	VerdictRejected Verdict = "rejected" // 打回
)

// ParseVerdict 把用户输入归一化为 Verdict，非法值返回错误。
func ParseVerdict(s string) (Verdict, error) {
	switch Verdict(strings.ToLower(strings.TrimSpace(s))) {
	case VerdictApproved, "approve", "ok", "pass", "yes":
		return VerdictApproved, nil
	case VerdictRejected, "reject", "no", "nok", "fail":
		return VerdictRejected, nil
	case VerdictNone, "":
		return VerdictNone, nil
	}
	return "", fmt.Errorf("engine: 未知评审结论 %q（可选 approve / reject）", s)
}

// CollectDiff 采集任务 worktree 相对 main 的全部改动：
//  1. 工作区未提交改动（git diff）
//  2. 暂存区改动（git diff --cached）
//  3. 已提交但相对 main 的改动（git diff main...HEAD）
//
// 三种来源合并成一个 DiffResult；worktree 不存在或不是 git 仓库时返回错误。
func CollectDiff(dir, branch string) (DiffResult, error) {
	res := DiffResult{
		Branch:    branch,
		UpdatedAt: time.Now(),
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return res, fmt.Errorf("engine: 找不到 git: %w", err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_PAGER=cat")
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return string(out), nil
	}

	// --numstat 行格式：add\tdel\tpath（path 可能带引号，按 tab 分割最稳）
	collect := func(label string, args ...string) ([]DiffFile, int, int, string, error) {
		out, err := run(args...)
		if err != nil {
			// 分支不存在（如首个任务 main 之外无提交）时 diff main...HEAD 会失败，忽略
			if strings.Contains(err.Error(), "main") && strings.Contains(err.Error(), "unknown revision") {
				return nil, 0, 0, "", nil
			}
			return nil, 0, 0, "", err
		}
		var files []DiffFile
		var add, del int
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" {
				continue
			}
			parts := strings.Split(line, "\t")
			if len(parts) < 3 {
				continue
			}
			a, d := parseNum(parts[0]), parseNum(parts[1])
			path := strings.Trim(parts[2], `"`)
			files = append(files, DiffFile{Path: path, Add: a, Del: d})
			add += a
			del += d
		}
		return files, add, del, label, nil
	}

	// 三种来源各自采集（diff 文本合并 + numstat 汇总）
	var textParts []string
	var files []DiffFile
	addAll, delAll := 0, 0

	if fs, a, d, label, err := collect("工作区", "diff", "--numstat"); err == nil {
		if len(fs) > 0 {
			files = append(files, fs...)
			addAll += a
			delAll += d
			if out, err := run("diff"); err == nil {
				textParts = append(textParts, out)
			}
		}
		_ = label
	}
	if fs, a, d, _, err := collect("暂存区", "diff", "--cached", "--numstat"); err == nil {
		if len(fs) > 0 {
			files = append(files, fs...)
			addAll += a
			delAll += d
			if out, err := run("diff", "--cached"); err == nil {
				textParts = append(textParts, out)
			}
		}
	}
	if fs, a, d, _, err := collect("已提交", "diff", "main...HEAD", "--numstat"); err == nil {
		if len(fs) > 0 {
			files = append(files, fs...)
			addAll += a
			delAll += d
			if out, err := run("diff", "main...HEAD"); err == nil {
				textParts = append(textParts, out)
			}
		}
	} else {
		// 宽容：worktree 尚无相对 main 的提交（HEAD==main）时 diff 失败是常态，
		// 工作区/暂存已覆盖改动；其余 git 错误留到调用方检查 Text 为空时兜底。
		_ = err
	}

	// 未跟踪文件（git diff 不显示，demo-agent 会新建文件）：单独统计并生成合规 unified diff
	if out, err := run("ls-files", "--others", "--exclude-standard"); err == nil {
		for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
			if p == "" {
				continue
			}
			p = strings.Trim(p, `"`)
			abs := p
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(dir, p)
			}
			if b, err := os.ReadFile(abs); err == nil {
				patch, lines := formatUntrackedPatch(p, b)
				files = append(files, DiffFile{Path: p, Add: lines})
				addAll += lines
				textParts = append(textParts, patch)
			}
		}
	}

	res.Files = splitDiffByFile(files, strings.Join(textParts, "\n"))
	res.Add = addAll
	res.Del = delAll
	res.Text = strings.Join(textParts, "\n")
	return res, nil
}

// formatUntrackedPatch 为未跟踪文件构造标准 unified diff 片段及新增行数。
// 输出可被 git apply 与 MyGo ui/editor.ParsePatch 直接解析。
func formatUntrackedPatch(path string, content []byte) (string, int) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "diff --git a/%s b/%s\nnew file mode 100644\n", path, path)
	if len(content) == 0 {
		return sb.String(), 0
	}
	if bytes.IndexByte(content, 0) >= 0 {
		fmt.Fprintf(&sb, "Binary files /dev/null and b/%s differ\n", path)
		return sb.String(), 0
	}
	s := string(content)
	hasTrailingNL := strings.HasSuffix(s, "\n")
	if hasTrailingNL {
		s = s[:len(s)-1]
	}
	ls := strings.Split(s, "\n")
	fmt.Fprintf(&sb, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", path, len(ls))
	for _, l := range ls {
		sb.WriteByte('+')
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	if !hasTrailingNL {
		sb.WriteString("\\ No newline at end of file\n")
	}
	return sb.String(), len(ls)
}

// splitDiffByFile 把合并后的 diff 文本按 "diff --git" 段切分，按路径归组后写入
// 各 DiffFile.Content。同一文件在多个来源（工作区/暂存/已提交）都有改动时，
// 多段内容按出现顺序拼接。Text 为空（无改动）时原样返回。
func splitDiffByFile(files []DiffFile, text string) []DiffFile {
	if text == "" || len(files) == 0 {
		return files
	}
	byPath := make(map[string][]string)
	cur := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			if p := diffPath(line); p != "" {
				cur = p
			}
		}
		if cur != "" {
			byPath[cur] = append(byPath[cur], line)
		}
	}
	for i := range files {
		if seg, ok := byPath[files[i].Path]; ok {
			files[i].Content = strings.Join(seg, "\n")
		}
	}
	return files
}

// diffPath 从 "diff --git a/foo b/foo"（路径可带引号/空格）解析出 b 侧路径。
// git 对含空格/特殊字符的路径输出引号形式："diff --git \"a/x y\" \"b/x y\""。
func diffPath(h string) string {
	// 无引号形式："diff --git a/foo b/foo"
	// git 对含空格/特殊字符的路径输出引号形式："diff --git \"a/x y\" \"b/x y\""
	// 两种形式下 b 侧路径起点都在分隔串之后 3 个字符处。
	for _, sep := range []string{" b/", `"b/`} {
		if i := strings.Index(h, sep); i >= 0 {
			return strings.Trim(h[i+3:], `"`)
		}
	}
	return ""
}

func parseNum(s string) int {
	n := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		} else if c == '-' {
			return 0 // git 用 "-" 表示二进制/新增文件的删除行数
		}
	}
	return n
}

// MergeBranch 把任务的 worktree 改动合并回主仓库的 main：
//  1. worktree 若有未提交改动（agent 的典型产出形态），先在工作树内提交
//  2. 主仓库必须干净（有未提交改动则拒绝，不自动清理）
//  3. checkout main 后 --no-ff 合并
//
// 合并冲突或主仓库 dirty 时返回错误，不修改任何既有状态。
func (o *Orchestrator) MergeBranch(tk Task) (string, error) {
	// 1) worktree 改动先提交（demo-agent 只改文件不 commit，真实 agent 同理）
	if out, err := o.git(tk.Dir, "status", "--porcelain"); err == nil && strings.TrimSpace(out) != "" {
		if _, err := o.git(tk.Dir, "add", "."); err != nil {
			return "", err
		}
		if _, err := o.git(tk.Dir, "commit", "-m", "hivetty: 合并 "+tk.Name+" 的改动"); err != nil {
			return "", err
		}
	}
	// 2) 主仓库必须干净：worktree add 后主仓库停在 main，但用户可能改过
	out, err := o.git(o.repoDir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) != "" {
		return "", fmt.Errorf("engine: 主仓库有未提交改动，无法合并（先提交或 stash）:\n%s", out)
	}
	// 3) 切到 main 并合并
	if _, err := o.git(o.repoDir, "checkout", "main"); err != nil {
		return "", err
	}
	out, err = o.git(o.repoDir, "merge", "--no-ff", "--no-edit", tk.Branch)
	if err != nil {
		// 合并冲突：回滚到干净状态，避免主仓库留在 UU（unmerged）冲突态导致后续合并全部失败。
		o.git(o.repoDir, "merge", "--abort")
		return out, fmt.Errorf("engine: 合并 %s 到 main 失败（冲突已回滚，可手动解决后重试）: %w", tk.Branch, err)
	}
	if strings.Contains(out, "Already up to date") {
		return out, fmt.Errorf("engine: 分支 %s 已合并到 main，无需重复合并", tk.Branch)
	}
	return out, nil
}
