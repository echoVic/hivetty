package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorktreeHookConfig 描述 .hivetty.json / .hivetty.local.json 中的 worktree 初始化配置。
// 支持 symlink（软链仓库根目录下未追踪文件如 .env）、copy（复制文件/目录）、setup（异步初始化命令）。
type WorktreeHookConfig struct {
	Symlink []string `json:"symlink,omitempty"`
	Copy    []string `json:"copy,omitempty"`
	Setup   []string `json:"setup,omitempty"`
}

func (c *WorktreeHookConfig) empty() bool {
	return c == nil || (len(c.Symlink) == 0 && len(c.Copy) == 0 && len(c.Setup) == 0)
}

type worktreeConfigFileEnvelope struct {
	Worktree *WorktreeHookConfig `json:"worktree"`
	Symlink  []string            `json:"symlink"`
	Copy     []string            `json:"copy"`
	Setup    []string            `json:"setup"`
}

func parseWorktreeConfigBytes(raw []byte) (*WorktreeHookConfig, error) {
	if strings.TrimSpace(string(raw)) == "" {
		return &WorktreeHookConfig{}, nil
	}
	var env worktreeConfigFileEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	out := &WorktreeHookConfig{}
	if env.Worktree != nil {
		out.Symlink = append(out.Symlink, env.Worktree.Symlink...)
		out.Copy = append(out.Copy, env.Worktree.Copy...)
		out.Setup = append(out.Setup, env.Worktree.Setup...)
	}
	out.Symlink = append(out.Symlink, env.Symlink...)
	out.Copy = append(out.Copy, env.Copy...)
	out.Setup = append(out.Setup, env.Setup...)
	return out, nil
}

func appendUniqueTrimmed(dst, items []string) []string {
	seen := make(map[string]struct{}, len(dst)+len(items))
	for _, s := range dst {
		seen[s] = struct{}{}
	}
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		dst = append(dst, s)
	}
	return dst
}

// LoadWorktreeHookConfig 从 repoRoot 依次加载 .hivetty.json 与 .hivetty.local.json，
// 同时兼容 {"worktree":{...}} 嵌套写法与顶层扁平写法，按顺序合并并去重。
// 两个文件都不存在或内容均为空时返回 (nil, nil)。
func LoadWorktreeHookConfig(repoRoot string) (*WorktreeHookConfig, error) {
	repoRoot = strings.TrimSpace(repoRoot)
	if repoRoot == "" {
		return nil, nil
	}
	merged := &WorktreeHookConfig{}
	for _, name := range []string{".hivetty.json", ".hivetty.local.json"} {
		path := filepath.Join(repoRoot, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("读取 %s: %w", name, err)
		}
		part, err := parseWorktreeConfigBytes(raw)
		if err != nil {
			return nil, fmt.Errorf("解析 %s: %w", name, err)
		}
		merged.Symlink = appendUniqueTrimmed(merged.Symlink, part.Symlink)
		merged.Copy = appendUniqueTrimmed(merged.Copy, part.Copy)
		merged.Setup = appendUniqueTrimmed(merged.Setup, part.Setup)
	}
	if merged.empty() {
		return nil, nil
	}
	return merged, nil
}

// sanitizeRepoRelPath 校验并归一化相对路径，严禁绝对路径、驱动器前缀与逃逸出仓库根的 ../ 路径。
func sanitizeRepoRelPath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", fmt.Errorf("空路径")
	}
	if strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("不允许绝对路径: %q", rel)
	}
	if len(rel) >= 2 && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) && rel[1] == ':' {
		return "", fmt.Errorf("不允许盘符路径: %q", rel)
	}
	slash := filepath.ToSlash(rel)
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", fmt.Errorf("不允许越权路径: %q", rel)
		}
	}
	clean := filepath.Clean(filepath.FromSlash(slash))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
		return "", fmt.Errorf("非法相对路径: %q", rel)
	}
	return clean, nil
}

// ApplyWorktreeFiles 在 worktree 创建后同步执行 symlink 与 copy 操作。
// 为保证安全，仅操作指向仓库内部的相对路径，且绝不覆盖 worktree 中已存在的同名文件/目录。
func ApplyWorktreeFiles(repoRoot, worktreeDir string, cfg *WorktreeHookConfig) (applied int, warnings []string) {
	if cfg == nil || strings.TrimSpace(repoRoot) == "" || strings.TrimSpace(worktreeDir) == "" {
		return 0, nil
	}
	for _, rawRel := range cfg.Symlink {
		clean, err := sanitizeRepoRelPath(rawRel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("symlink %q: %v", rawRel, err))
			continue
		}
		src := filepath.Join(repoRoot, clean)
		dst := filepath.Join(worktreeDir, clean)
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		if _, err := os.Lstat(dst); err == nil {
			continue // 不覆盖 worktree 已有/已跟踪文件
		} else if !os.IsNotExist(err) {
			warnings = append(warnings, fmt.Sprintf("symlink %q 检查目标失败: %v", clean, err))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			warnings = append(warnings, fmt.Sprintf("symlink %q 创建父目录失败: %v", clean, err))
			continue
		}
		if err := os.Symlink(src, dst); err != nil {
			warnings = append(warnings, fmt.Sprintf("symlink %q 失败: %v", clean, err))
			continue
		}
		applied++
	}
	for _, rawRel := range cfg.Copy {
		clean, err := sanitizeRepoRelPath(rawRel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("copy %q: %v", rawRel, err))
			continue
		}
		src := filepath.Join(repoRoot, clean)
		dst := filepath.Join(worktreeDir, clean)
		info, err := os.Lstat(src)
		if err != nil {
			continue
		}
		if _, err := os.Lstat(dst); err == nil {
			continue // 不覆盖 worktree 已有文件
		} else if !os.IsNotExist(err) {
			warnings = append(warnings, fmt.Sprintf("copy %q 检查目标失败: %v", clean, err))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			warnings = append(warnings, fmt.Sprintf("copy %q 创建父目录失败: %v", clean, err))
			continue
		}
		if err := copyFileOrDir(src, dst, info); err != nil {
			warnings = append(warnings, fmt.Sprintf("copy %q 失败: %v", clean, err))
			continue
		}
		applied++
	}
	return applied, warnings
}

func copyFileOrDir(src, dst string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, ent := range entries {
			subSrc := filepath.Join(src, ent.Name())
			subDst := filepath.Join(dst, ent.Name())
			subInfo, err := os.Lstat(subSrc)
			if err != nil {
				return err
			}
			if err := copyFileOrDir(subSrc, subDst, subInfo); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// RunWorktreeSetup 在 worktreeDir 下串行执行 setup 初始化命令列表。
func RunWorktreeSetup(
	ctx context.Context,
	repoRoot, worktreeDir, wid, branch, baseBranch string,
	cmds []string,
	onStep func(step, total int, cmd string),
) error {
	filtered := make([]string, 0, len(cmds))
	for _, c := range cmds {
		c = strings.TrimSpace(c)
		if c != "" {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	env := append(os.Environ(),
		"HIVETTY_REPO_ROOT="+repoRoot,
		"HIVETTY_WORKTREE_DIR="+worktreeDir,
		"HIVETTY_WORKSPACE_ID="+wid,
		"HIVETTY_BRANCH="+branch,
		"HIVETTY_BASE_BRANCH="+baseBranch,
	)
	for i, cmdStr := range filtered {
		if onStep != nil {
			onStep(i+1, len(filtered), cmdStr)
		}
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmdStr)
		c.Dir = worktreeDir
		c.Env = env
		out, err := c.CombinedOutput()
		if err != nil {
			tail := strings.TrimSpace(string(out))
			if len(tail) > 400 {
				tail = "…" + tail[len(tail)-400:]
			}
			if tail != "" {
				return fmt.Errorf("`%s` 失败 (%v): %s", cmdStr, err, tail)
			}
			return fmt.Errorf("`%s` 失败: %w", cmdStr, err)
		}
	}
	return nil
}
