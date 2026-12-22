package engine

import (
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed ssh_agent_status.sh
var sshAgentStatusScript []byte

const sshAgentStatusPath = "/.hivetty/agent-status" // 接在远端家目录后面

// SSHAgentHooks 是在远端接入或移除状态上报的结果。
type SSHAgentHooks struct {
	Claude bool // 找到并处理了 ~/.claude
	Codex  bool // 找到并处理了 ~/.codex
	// CodexCustom 表示 Codex 已经配了用户自己的 notify，没有动它。
	CodexCustom bool
}

type sshRemoteFile struct {
	sum     string // cksum 的输出；文件不存在时为空
	content []byte
}

const sshReadConfigScript = `set -eu
printf 'HIVETTY:home %s\n' "$HOME"
for f in .claude/settings.json .codex/config.toml; do
  [ -d "$HOME/${f%/*}" ] || continue
  printf 'HIVETTY:dir %s\n' "$f"
  if [ -e "$HOME/$f" ]; then
    printf 'HIVETTY:sum %s\n' "$(cksum < "$HOME/$f")"
    printf 'HIVETTY:data %s\n' "$(base64 < "$HOME/$f" | tr -d '\n')"
  fi
done
`

// put 替换配置文件：确认读取之后没人改过，留一份 .hivetty-bak，保留权限；符号链接改它指向的文件。
const sshWriteConfigPrelude = `set -eu
put() {
  f=$1
  if [ -L "$f" ]; then f=$(readlink -f "$f"); fi
  if [ -e "$f" ]; then
    if [ "$(cksum < "$f")" != "$2" ]; then echo "$f changed" >&2; exit 9; fi
    cp -p "$f" "$f.hivetty-bak"
    cp -p "$f" "$f.hivetty-tmp"
  elif [ -n "$2" ]; then
    echo "$f changed" >&2; exit 9
  fi
  base64 -d > "$f.hivetty-tmp"
  mv -f "$f.hivetty-tmp" "$f"
}
`

// SetSSHAgentHooks 在 host 上接入（enable）或移除 Claude Code、Codex 的状态上报。
// 合并配置在本机做，用的是和本机接入同一套代码，远端只需要 sh。
func SetSSHAgentHooks(ctx context.Context, host string, enable bool) (SSHAgentHooks, error) {
	var res SSHAgentHooks
	home, files, err := readSSHAgentConfigs(ctx, host)
	if err != nil {
		return res, err
	}
	if len(files) == 0 {
		return res, fmt.Errorf("%s 上没有 ~/.claude 或 ~/.codex，请先在上面运行一次 Claude Code 或 Codex", host)
	}
	tmp, err := os.MkdirTemp("", "hivetty-ssh-hooks-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)

	bin := home + sshAgentStatusPath
	var script strings.Builder
	script.WriteString(sshWriteConfigPrelude)
	if enable {
		script.WriteString("mkdir -p \"$HOME/.hivetty\"\nbase64 -d > \"$HOME/.hivetty/agent-status.tmp\"" + heredocBase64(sshAgentStatusScript) +
			"chmod 755 \"$HOME/.hivetty/agent-status.tmp\"\nmv -f \"$HOME/.hivetty/agent-status.tmp\" \"$HOME/.hivetty/agent-status\"\n")
	}
	apply := func(name string, edit func(path string) (bool, error)) error {
		f := files[name]
		local := filepath.Join(tmp, filepath.Base(name))
		if f.sum != "" {
			if err := os.WriteFile(local, f.content, 0o600); err != nil {
				return err
			}
		}
		changed, err := edit(local)
		if err != nil || !changed {
			return err
		}
		out, err := os.ReadFile(local)
		if err != nil {
			return err
		}
		script.WriteString("put \"$HOME/" + name + "\" '" + f.sum + "'" + heredocBase64(out))
		return nil
	}

	if f, ok := files[".claude/settings.json"]; ok {
		if hasForeignHivettyHook(f.content, "hook claude") {
			return res, fmt.Errorf("%s 上装了 Hivetty 自己的 hooks，没有改动", host)
		}
		err := apply(".claude/settings.json", func(p string) (bool, error) {
			if enable {
				return InstallClaudeHooks(p, bin)
			}
			return UninstallClaudeHooks(p)
		})
		if err != nil {
			return res, fmt.Errorf("修改 %s 的 ~/.claude/settings.json 失败：%w", host, hideTempDir(err, tmp))
		}
		res.Claude = true
	}
	if f, ok := files[".codex/config.toml"]; ok {
		lines := strings.Split(strings.ReplaceAll(string(f.content), "\r\n", "\n"), "\n")
		start, end, found := parseCodexNotifyRange(lines)
		if found && !strings.Contains(strings.Join(lines[start:end+1], "\n"), sshAgentStatusPath) {
			res.CodexCustom = true
		} else {
			err := apply(".codex/config.toml", func(p string) (bool, error) {
				if enable {
					return InstallCodexHooks(p, bin, false)
				}
				return UninstallCodexHooks(p)
			})
			if err != nil {
				return res, fmt.Errorf("修改 %s 的 ~/.codex/config.toml 失败：%w", host, hideTempDir(err, tmp))
			}
			res.Codex = true
		}
	}
	if !enable {
		// 正在运行的 agent 还记着旧 hook，删掉脚本会让它们报错，所以换成什么都不做的。
		script.WriteString("if [ -e \"$HOME/.hivetty/agent-status\" ]; then printf '#!/bin/sh\\nexit 0\\n' > \"$HOME/.hivetty/agent-status\"; fi\n")
	}
	_, err = runSSHScript(ctx, host, script.String())
	return res, err
}

func readSSHAgentConfigs(ctx context.Context, host string) (home string, files map[string]sshRemoteFile, err error) {
	out, err := runSSHScript(ctx, host, sshReadConfigScript)
	if err != nil {
		return "", nil, err
	}
	files = map[string]sshRemoteFile{}
	name := ""
	for _, l := range out {
		key, val, _ := strings.Cut(l, " ")
		f := files[name]
		switch key {
		case "home":
			home = val
			continue
		case "dir":
			name, f = val, sshRemoteFile{}
		case "sum":
			f.sum = val
		case "data":
			if f.content, err = base64.StdEncoding.DecodeString(val); err != nil {
				return "", nil, err
			}
		default:
			continue
		}
		files[name] = f
	}
	if !strings.HasPrefix(home, "/") {
		return "", nil, fmt.Errorf("读不到 %s 的家目录", host)
	}
	return home, files, nil
}

// hasForeignHivettyHook 判断配置里有没有别的 Hivetty 装的 hook（远端是另一台装了 Hivetty 的 Mac）。
func hasForeignHivettyHook(content []byte, call string) bool {
	s := string(content)
	return strings.Count(s, call) > strings.Count(s, sshAgentStatusPath)
}

// hideTempDir 去掉错误里的本机临时路径，用户关心的是远端文件。
func hideTempDir(err error, dir string) error {
	return errors.New(strings.ReplaceAll(err.Error(), dir+string(filepath.Separator), ""))
}

// sshAgentTitles 是远端 agent 上报的 app 名对应的通知标题。
// claude-code 是新版 Claude Code 自己上报的（2.1.355 实测，不用接入 hook），claude 和 codex 来自我们的 hook。
var sshAgentTitles = map[string]string{"claude-code": "Claude", "claude": "Claude", "codex": "Codex"}

const (
	sshAgentQuiet  = 15 * time.Second
	sshAgentAnswer = 2 * time.Second
)

// sshAgentStatusStale 判断远端 hook 上报的状态是否已经过时。有两种变化 agent 不会触发 hook：
// 按 Esc 打断，以及答复权限确认。Claude Code 工作时一直在刷新画面，所以安静一阵就是停了；
// 答复之后画面会继续变化，而只在选项间移动时，画面在按键后马上静止。
func sshAgentStatusStale(ps *ProgramStatus, lastIn, lastOut, now time.Time) bool {
	if ps == nil || sshAgentTitles[ps.App] != "Claude" {
		return false
	}
	switch ps.State {
	case AgentStateWorking:
		return now.Sub(ps.UpdatedAt) > sshAgentQuiet && now.Sub(lastOut) > sshAgentQuiet
	case AgentStateBlocked:
		return lastIn.After(ps.UpdatedAt) && lastOut.After(lastIn.Add(sshAgentAnswer))
	}
	return false
}

// notifySSHAgent 在远端 agent 做完或等人确认时发通知，和本机 hook 的通知走同一条路（未读、手机推送）。
func (m *WorkspaceManager) notifySSHAgent(w *Workspace, t *WorkspaceTerminal, state string, reason StateReason) {
	if w.Kind != WorkspaceKindSSH || reason.Source != "osc7501" {
		return
	}
	root, _ := t.PTY.ProgramStatus()
	if root == nil || root.State != state || root.Replayed {
		return
	}
	title := sshAgentTitles[root.App]
	if title == "" {
		return
	}
	ev := HookEvent{WorkspaceID: w.ID, TerminalID: t.ID, Title: title}
	switch state {
	case AgentStateDone:
		ev.Notify, ev.Body = true, "Task completed"
	case AgentStateBlocked:
		ev.Notify, ev.Body = true, reason.Detail
	case AgentStateWorking:
		ev.ClearRead, ev.ClearNotify = true, true
	default:
		return
	}
	_, _ = m.ApplyHookEvent(ev)
}
