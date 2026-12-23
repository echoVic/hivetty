package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// PRStatus 描述当前分支关联的 GitHub Pull Request 状态。
type PRStatus struct {
	Number         int    `json:"number"`
	URL            string `json:"url"`
	State          string `json:"state"`
	IsDraft        bool   `json:"is_draft,omitempty"`
	Title          string `json:"title,omitempty"`
	ReviewDecision string `json:"review_decision,omitempty"`
}

var (
	prURLRe       = regexp.MustCompile(`https://github\.com/[^\s]+/pull/(\d+)`)
	patchNewPath  = regexp.MustCompile(`(?m)^\+\+\+ b/(.+)$`)
	patchNullFrom = regexp.MustCompile(`(?m)^--- /dev/null$`)
)

// RevertDiffHunk 将单个 unified diff patch（或 hunk）真实反向应用（git apply -R）到工作区文件。
// 若目标文件为尚未被 git 跟踪的新建文件，则安全校验路径后直接移除该文件。
func RevertDiffHunk(dir, patchText string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return fmt.Errorf("工作目录不能为空")
	}
	if strings.TrimSpace(patchText) == "" {
		return fmt.Errorf("patch 内容不能为空")
	}
	if !strings.HasSuffix(patchText, "\n") {
		patchText += "\n"
	}

	if rel := newFileInPatch(patchText); rel != "" {
		lsCmd := exec.Command("git", "-C", dir, "ls-files", "--error-unmatch", "--", rel)
		if lsCmd.Run() != nil {
			target := filepath.Join(dir, rel)
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("移除新建文件失败: %w", err)
			}
			return nil
		}
	}

	runApply := func(extra ...string) (string, error) {
		args := append([]string{"-C", dir, "apply", "--reverse", "--whitespace=nowarn"}, extra...)
		args = append(args, "-")
		cmd := exec.Command("git", args...)
		cmd.Stdin = strings.NewReader(patchText)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		return strings.TrimSpace(out.String()), err
	}

	if outStr, err := runApply(); err != nil {
		if outStr2, err2 := runApply("--unidiff-zero"); err2 != nil {
			detail := outStr2
			if detail == "" {
				detail = outStr
			}
			if detail != "" {
				return fmt.Errorf("还原改动块失败: %s", detail)
			}
			return fmt.Errorf("还原改动块失败: %w", err2)
		}
	}
	return nil
}

// newFileInPatch 返回 patch 新建的文件相对仓库的路径；不是新建文件或路径越界时为空。
func newFileInPatch(patchText string) string {
	m := patchNewPath.FindStringSubmatch(patchText)
	if len(m) != 2 || !patchNullFrom.MatchString(patchText) {
		return ""
	}
	rel := filepath.Clean(strings.TrimSpace(m[1]))
	if rel == "." || !filepath.IsLocal(rel) {
		return ""
	}
	return rel
}

// CommitWorkspaceChanges 暂存并提交工作区中的全部本地改动，返回提交短 hash。
func CommitWorkspaceChanges(dir, message string) (string, error) {
	return CommitWorkspaceChangesContext(context.Background(), strings.TrimSpace(dir), message, "", "")
}

// CommitWorkspaceChangesContext commits the worktree using its normal Git hooks.
func CommitWorkspaceChangesContext(ctx context.Context, dir, message, branch, expectedHead string) (string, error) {
	msg := strings.TrimSpace(message)
	if dir == "" {
		return "", fmt.Errorf("工作目录不能为空")
	}
	if msg == "" {
		return "", fmt.Errorf("提交说明不能为空")
	}

	addCmd := exec.CommandContext(ctx, "git", "-C", dir, "add", "-A")
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git add 失败: %s", strings.TrimSpace(string(out)))
	}

	diffCheck := exec.CommandContext(ctx, "git", "-C", dir, "diff", "--cached", "--quiet")
	if out, err := diffCheck.CombinedOutput(); err == nil {
		return "", fmt.Errorf("当前没有可提交的改动")
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		return "", fmt.Errorf("git diff 失败: %s", strings.TrimSpace(string(out)))
	}
	if branch != "" {
		head, _ := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "HEAD").Output()
		ref, err := exec.CommandContext(ctx, "git", "-C", dir, "symbolic-ref", "--quiet", "HEAD").Output()
		if err != nil || strings.TrimSuffix(string(ref), "\n") != "refs/heads/"+branch || strings.TrimSpace(string(head)) != expectedHead {
			return "", fmt.Errorf("提交前当前分支已变化，请重新检查 Git 改动")
		}
	}

	commitCmd := exec.CommandContext(ctx, "git", "-C", dir, "commit", "-m", msg)
	if out, err := commitCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git commit 失败: %s", strings.TrimSpace(string(out)))
	}

	revCmd := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD")
	revOut, err := revCmd.Output()
	if err != nil {
		return "", nil
	}
	return strings.TrimSpace(string(revOut)), nil
}

// QueryPRStatus 查询当前分支关联的 GitHub Pull Request 状态；无 PR 或未安装 gh 时返回 (nil, nil)。
func QueryPRStatus(ctx context.Context, dir, branch string) (*PRStatus, error) {
	dir = strings.TrimSpace(dir)
	branch = strings.TrimSpace(branch)
	if dir == "" || branch == "" || branch == "main" || branch == "master" || branch == "HEAD" {
		return nil, nil
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(qCtx, "gh", "pr", "view", branch, "--json", "number,url,state,isDraft,title,reviewDecision")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, nil
	}
	var raw struct {
		Number         int    `json:"number"`
		URL            string `json:"url"`
		State          string `json:"state"`
		IsDraft        bool   `json:"isDraft"`
		Title          string `json:"title"`
		ReviewDecision string `json:"reviewDecision"`
	}
	if err := json.Unmarshal(out, &raw); err != nil || raw.Number == 0 {
		return nil, nil
	}
	return &PRStatus{
		Number:         raw.Number,
		URL:            raw.URL,
		State:          raw.State,
		IsDraft:        raw.IsDraft,
		Title:          raw.Title,
		ReviewDecision: raw.ReviewDecision,
	}, nil
}

// CreatePullRequest 推送当前分支到 origin 并调用 gh pr create 创建 Pull Request。
func CreatePullRequest(ctx context.Context, dir, title, body, baseBranch string) (*PRStatus, error) {
	return createPullRequest(ctx, strings.TrimSpace(dir), title, body, baseBranch, nil)
}

// DraftPullRequestSource specifies the reviewed commit and where it will be pushed.
type DraftPullRequestSource struct {
	Branch, Commit, Origin, Repo string
}

func CreateDraftPullRequest(ctx context.Context, dir, title, body, baseBranch string, source DraftPullRequestSource) (*PRStatus, error) {
	return createPullRequest(ctx, dir, title, body, baseBranch, &source)
}

func createPullRequest(ctx context.Context, dir, title, body, baseBranch string, draft *DraftPullRequestSource) (*PRStatus, error) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if dir == "" {
		return nil, fmt.Errorf("工作目录不能为空")
	}
	baseBranch = BaseBranchName(dir, baseBranch)
	if title == "" {
		return nil, fmt.Errorf("PR 标题不能为空")
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fmt.Errorf("未检测到 gh CLI（请先执行 brew install gh && gh auth login）")
	}

	if ctx == nil {
		ctx = context.Background()
	}
	var branch string
	if draft == nil {
		brCmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
		brOut, err := brCmd.Output()
		if err != nil {
			return nil, fmt.Errorf("读取当前分支失败: %w", err)
		}
		branch = strings.TrimSpace(string(brOut))
	} else {
		branch = draft.Branch
	}
	if branch == "" || branch == "HEAD" || branch == baseBranch {
		return nil, fmt.Errorf("请先切出独立开发分支再创建 PR（当前分支 %s）", branch)
	}

	pushCtx, cancelPush := context.WithTimeout(ctx, 30*time.Second)
	defer cancelPush()
	pushArgs := []string{"-C", dir, "push", "-u", "origin", "HEAD"}
	if draft != nil {
		pushArgs = []string{"-C", dir, "push", "--", draft.Origin, draft.Commit + ":refs/heads/" + branch}
	}
	pushCmd := exec.CommandContext(pushCtx, "git", pushArgs...)
	if draft != nil {
		pushCmd.Env = append(pushCmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	}
	if out, err := pushCmd.CombinedOutput(); err != nil {
		message := strings.TrimSpace(string(out))
		if draft != nil {
			message = strings.ReplaceAll(message, draft.Origin, "github.com/"+draft.Repo)
		}
		return nil, fmt.Errorf("git push 失败: %s", message)
	}

	prCtx, cancelPR := context.WithTimeout(ctx, 30*time.Second)
	defer cancelPR()
	args := []string{"pr", "create", "--title", title, "--body", body}
	if baseBranch != "" {
		args = append(args, "--base", baseBranch)
	}
	if draft != nil {
		args = append(args, "--draft", "--head", branch, "--repo", "github.com/"+draft.Repo)
	}
	prCmd := exec.CommandContext(prCtx, "gh", args...)
	prCmd.Dir = dir
	if draft != nil {
		prCmd.Env = append(prCmd.Environ(), "GH_PROMPT_DISABLED=1")
	}
	out, err := prCmd.CombinedOutput()
	if err != nil {
		if draft != nil {
			return nil, fmt.Errorf("分支已推送，创建草稿 PR 失败: %s", strings.TrimSpace(string(out)))
		}
		return nil, fmt.Errorf("gh pr create 失败: %s", strings.TrimSpace(string(out)))
	}
	if draft == nil {
		if st, _ := QueryPRStatus(ctx, dir, branch); st != nil {
			return st, nil
		}
	}
	outText := strings.TrimSpace(string(out))
	st := &PRStatus{State: "OPEN", Title: title, URL: outText, IsDraft: draft != nil}
	if m := prURLRe.FindStringSubmatch(outText); len(m) == 2 {
		st.URL = m[0]
		_, _ = fmt.Sscanf(m[1], "%d", &st.Number)
	}
	return st, nil
}
