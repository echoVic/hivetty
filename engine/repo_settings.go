package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// ── 每个仓库的设置 ──
//
// 仓库里的 .hivetty.json 可以带命令，克隆下来的仓库谁都能写，所以头一次运行前要用户点头。
// 点过头的命令和用户自己给这个仓库加的启动命令，都记在状态文件旁边的 repo-settings.json 里。

// repoSettingsName 是设置文件名，和 daemon 状态文件放在同一个目录。
const repoSettingsName = "repo-settings.json"

// maxRepoApprovals 是一个仓库最多记住多少次同意，超出时丢掉最早的。
const maxRepoApprovals = 100

// 同意运行的命令属于哪一类。
const approvalSetup = "setup"

type repoSettings struct {
	Approved  []string `json:"approved,omitempty"`   // commandsHash 的值，按同意的先后
	Dev       string   `json:"dev,omitempty"`        // 用户自己填的开发服务器启动命令
	NoPreview bool     `json:"no_preview,omitempty"` // 启动后不打开网页预览
}

func (r *repoSettings) empty() bool {
	return r == nil || len(r.Approved) == 0 && r.Dev == "" && !r.NoPreview
}

type repoSettingsFile struct {
	Version int                      `json:"version"`
	Repos   map[string]*repoSettings `json:"repos"` // 键是仓库主目录
}

// repoSettingsStore 读写 repo-settings.json。没有路径时（演示模式、测试）只放在内存里。
type repoSettingsStore struct {
	mu  sync.Mutex
	mem repoSettingsFile
}

// commandsHash 标识一组命令：类别、内容、顺序有一点不同就是另一组，要重新确认。
func commandsHash(kind string, cmds []string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + strings.Join(cmds, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (m *WorkspaceManager) repoSettingsPath() string {
	if p := m.StatePath(); p != "" {
		return filepath.Join(filepath.Dir(p), repoSettingsName)
	}
	return ""
}

// loadLocked 每次都重新读文件：另一个端口上的 daemon 可能也在写它。
func (st *repoSettingsStore) loadLocked(path string) (repoSettingsFile, error) {
	if path == "" {
		if st.mem.Repos == nil {
			st.mem.Repos = map[string]*repoSettings{}
		}
		return st.mem, nil
	}
	f := repoSettingsFile{Version: 1, Repos: map[string]*repoSettings{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return f, fmt.Errorf("解析 %s: %w", path, err)
	}
	if f.Repos == nil {
		f.Repos = map[string]*repoSettings{}
	}
	return f, nil
}

func (m *WorkspaceManager) repoSettings(repoRoot string) repoSettings {
	path := m.repoSettingsPath()
	m.repos.mu.Lock()
	defer m.repos.mu.Unlock()
	f, err := m.repos.loadLocked(path)
	if err != nil {
		log.Printf("hivettyd: 读不到仓库设置: %v", err)
	}
	if r := f.Repos[filepath.Clean(repoRoot)]; r != nil {
		out := *r
		out.Approved = slices.Clone(r.Approved)
		return out
	}
	return repoSettings{}
}

func (m *WorkspaceManager) updateRepoSettings(repoRoot string, change func(*repoSettings)) error {
	path := m.repoSettingsPath()
	key := filepath.Clean(repoRoot)
	m.repos.mu.Lock()
	defer m.repos.mu.Unlock()
	f, err := m.repos.loadLocked(path)
	if err != nil {
		return err
	}
	r := f.Repos[key]
	if r == nil {
		r = &repoSettings{}
	}
	change(r)
	if r.empty() {
		delete(f.Repos, key)
	} else {
		f.Repos[key] = r
	}
	if path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(raw, '\n'), 0o600)
}

// commandsApproved 判断用户是否同意过在这个仓库里运行这组命令。
func (m *WorkspaceManager) commandsApproved(repoRoot, kind string, cmds []string) bool {
	return slices.Contains(m.repoSettings(repoRoot).Approved, commandsHash(kind, cmds))
}

// approveCommands 记住用户同意在这个仓库里运行这组命令。
func (m *WorkspaceManager) approveCommands(repoRoot, kind string, cmds []string) error {
	h := commandsHash(kind, cmds)
	return m.updateRepoSettings(repoRoot, func(r *repoSettings) {
		if slices.Contains(r.Approved, h) {
			return
		}
		r.Approved = append(r.Approved, h)
		if n := len(r.Approved) - maxRepoApprovals; n > 0 {
			r.Approved = slices.Delete(r.Approved, 0, n)
		}
	})
}
