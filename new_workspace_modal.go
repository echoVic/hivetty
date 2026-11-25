package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
)

// openCreate 打开新建 Worktree / Agent 工作区弹窗（⇧⌘N），并按当前仓库与选中工作区预填默认项。
func (a *app) openCreate() {
	a.createOpen = true
	a.fErr = ""
	if a.repoIsGit {
		a.fKind = 0 // Worktree 隔离
	} else {
		a.fKind = 1 // 本地目录
	}
	if w := a.selWorkspace(); w != nil && liveWorkspaceDir(w) != "" {
		a.fDir = liveWorkspaceDir(w)
	} else {
		a.fDir = a.repoDir
	}
	if a.fAgent == "" {
		a.fAgent = a.defaultModalAgent()
	}
}

func (a *app) defaultModalAgent() string {
	// Worktree/Agent 弹窗优先选真实 coding agent（claude/codex/opencode），其次 demo，再其次 shell。
	for _, pref := range []string{"claude", "codex", "opencode", "demo", "shell"} {
		for _, ag := range a.agents {
			if ag.Name == pref && ag.Available {
				return formatAgentOption(ag.Name, true)
			}
		}
	}
	for _, ag := range a.agents {
		if ag.Available {
			return formatAgentOption(ag.Name, true)
		}
	}
	return "● shell"
}

func formatAgentOption(name string, available bool) string {
	if available {
		return "● " + name
	}
	return "○ " + name
}

func parseAgentOption(opt string) string {
	if i := strings.Index(opt, " "); i >= 0 {
		return strings.TrimSpace(opt[i+1:])
	}
	return strings.TrimSpace(opt)
}

// newWorkspaceModal 渲染新建 Worktree / Agent 工作区弹窗（ui.Modal + ui.Field）。
func (a *app) newWorkspaceModal(c *ui.Context, t *ui.Theme) {
	ui.Column(c).Width(540).Background(ui.Hex(tkSurface)).Radius(10).Padding(24).Gap(14).Children(func() {
		ui.Text(c, "新建 Worktree / Agent 工作区").FontSize(18).Bold()
		ui.Text(c, "日常打开本地终端直接按 ⌘N；这里用于创建 Worktree 并行分支或指定 Agent 工作区").
			FontSize(12).TextColor(t.TextMuted)

		ui.Field(c, "模式", func() {
			ui.Segmented(c.Key("ns-kind"), &a.fKind, "Worktree 隔离", "本地目录").FillEqually().Label("工作区模式")
		}).Description(func() string {
			if a.fKind == 0 && !a.repoIsGit {
				return "当前目录不是 git 仓库，无法创建 worktree，建议选「本地目录」"
			}
			if a.fKind == 0 {
				return "自动创建独立 git worktree 与分支，可随时 ⇧⌘G Diff 评审、回传批注、合并回 main"
			}
			return "在指定项目目录直接开启一个工作区（可手动切换任意项目路径）"
		}())

		opts := make([]string, 0, len(a.agents))
		for _, ag := range a.agents {
			opts = append(opts, formatAgentOption(ag.Name, ag.Available))
		}
		ui.Field(c, "Agent / 终端", func() {
			ui.Combobox(c.Key("ns-agent"), &a.fAgent, opts).Label("Agent")
		})

		ui.Field(c, "名称（可选）", func() {
			ui.TextInput(c.Key("ns-name"), &a.fName).Placeholder("留空自动命名").AutoFocus()
		})

		if a.fKind == 0 {
			ui.Field(c, "分支（可选）", func() {
				ui.TextInput(c.Key("ns-branch"), &a.fBranch).Placeholder("留空自动 feat/<id>")
			})
		} else {
			ui.Field(c, "工作目录（可选）", func() {
				ui.TextInput(c.Key("ns-dir"), &a.fDir).Placeholder(a.repoDir)
			})
		}

		ui.Field(c, "初始 Prompt（可选）", func() {
			ui.TextArea(c.Key("ns-prompt"), &a.fPrompt).
				Placeholder("终端就绪后自动预填进输入框，不自动回车…").
				Font("monospace").FontSize(13).Height(96)
		})

		if a.fErr != "" {
			ui.Text(c, a.fErr).FontSize(12).TextColor(ui.Hex(tkDanger))
		}

		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).AlignItems(ui.Center).Children(func() {
			ui.Button(c.Key("ns-cancel"), "取消").OnClick(func() {
				a.createOpen = false
			})
			ui.PrimaryButton(c.Key("ns-submit"), "创建并进入终端").
				Disabled(a.fKind == 0 && !a.repoIsGit).
				OnClick(a.submitNewWorkspace)
		})
	})
}

func (a *app) submitNewWorkspace() {
	agName := parseAgentOption(a.fAgent)
	if agName == "" {
		a.fErr = "请选择一个 Agent 或 Shell"
		return
	}
	kind := "worktree"
	if a.fKind == 1 {
		kind = "local"
	}
	if kind == "worktree" && !a.repoIsGit {
		a.fErr = "当前目录不是 git 仓库，请切换为「本地目录」"
		return
	}
	a.fErr = ""

	req := client.CreateWorkspaceRequest{
		Name:   strings.TrimSpace(a.fName),
		Agent:  agName,
		Branch: strings.TrimSpace(a.fBranch),
		Prompt: a.fPrompt,
		Kind:   kind,
	}
	if kind == "local" {
		req.Dir = strings.TrimSpace(a.fDir)
	}

	go func() {
		ws, err := a.cli.CreateWorkspace(req)
		if err != nil {
			a.update(func() {
				a.fErr = err.Error()
				a.notifyErr("创建工作区失败", err)
			})
			return
		}
		a.update(func() {
			a.createOpen = false
			a.fName = ""
			a.fBranch = ""
			a.fPrompt = ""
			a.fErr = ""
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(fmt.Sprintf("已创建工作区：%s", ws.Name))
		})
	}()
}
