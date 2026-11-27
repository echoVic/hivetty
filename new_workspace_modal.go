package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

// openCreate 打开新建 Worktree / Agent 工作区弹窗（⇧⌘N），并按当前选中工作区目录预填默认项。
func (a *app) openCreate() {
	a.createOpen = true
	a.fErr = ""
	if w := a.selWorkspace(); w != nil && liveWorkspaceDir(w) != "" {
		a.fDir = liveWorkspaceDir(w)
	} else {
		a.fDir = a.repoDir
	}
	a.fDirChecked = ""
	a.fDirProbing = ""
	a.fDirIsGit = false
	a.fDirRepoRoot = ""
	a.fDirBaseBranch = ""
	a.fBaseBranch = ""
	a.fDirBranches = nil
	a.probeModalDir(a.fDir)
	if a.fDirChecked == a.fDir && !a.fDirIsGit {
		a.fKind = 1
	} else if a.repoIsGit || a.fDirIsGit {
		a.fKind = 0 // Worktree 隔离
	} else {
		a.fKind = 1 // 本地目录
	}
	if a.fAgent == "" {
		a.fAgent = a.defaultModalAgent()
	}
}

func (a *app) openCreateWithAgent(agent string) {
	a.openCreate()
	if strings.TrimSpace(agent) != "" {
		a.fAgent = strings.TrimSpace(agent)
	}
}

func (a *app) probeModalDir(rawDir string) {
	dir := engine.ExpandHomePath(strings.TrimSpace(rawDir))
	if dir == "" {
		dir = a.repoDir
	}
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	if dir == "" {
		a.fDirChecked = ""
		a.fDirIsGit = false
		a.fDirRepoRoot = ""
		a.fDirBaseBranch = ""
		a.fBaseBranch = ""
		a.fDirBranches = nil
		return
	}
	if dir == a.fDirChecked || dir == a.fDirProbing {
		return
	}

	if a.skipDial {
		a.fDirChecked = dir
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			if root, ok := engine.DetectMainGitRoot(dir); ok {
				a.fDirIsGit = true
				a.fDirRepoRoot = root
				branches, defBranch, _ := engine.ListBaseBranches(dir)
				a.fDirBaseBranch = defBranch
				a.fDirBranches = branches
				a.fBaseBranch = defBranch
				return
			}
			a.fDirIsGit = false
			a.fDirRepoRoot = ""
			a.fDirBaseBranch = ""
			a.fBaseBranch = ""
			a.fDirBranches = nil
			return
		}
		if dir == a.repoDir {
			a.fDirIsGit = a.repoIsGit
			a.fDirRepoRoot = a.repoDir
			if a.repoIsGit {
				a.fDirBaseBranch = "main"
				a.fBaseBranch = "main"
				a.fDirBranches = []string{"main"}
			} else {
				a.fDirBaseBranch = ""
				a.fBaseBranch = ""
				a.fDirBranches = nil
			}
			return
		}
		a.fDirIsGit = false
		a.fDirRepoRoot = ""
		a.fDirBaseBranch = ""
		a.fBaseBranch = ""
		a.fDirBranches = nil
		return
	}

	a.fDirProbing = dir
	target := dir
	go func() {
		var isGit bool
		var root, base string
		var branches []string
		if st, err := os.Stat(target); err == nil && st.IsDir() {
			if r, ok := engine.DetectMainGitRoot(target); ok {
				isGit = true
				root = r
				branches, base, _ = engine.ListBaseBranches(target)
			}
		}
		a.update(func() {
			if a.fDirProbing == target {
				a.fDirProbing = ""
			}
			cur := engine.ExpandHomePath(strings.TrimSpace(a.fDir))
			if cur == "" {
				cur = a.repoDir
			}
			if cur != "" {
				cur = filepath.Clean(cur)
			}
			if cur == target {
				a.fDirChecked = target
				a.fDirIsGit = isGit
				a.fDirRepoRoot = root
				a.fDirBaseBranch = base
				a.fDirBranches = branches
				a.fBaseBranch = base
			}
		})
	}()
}

func (a *app) pickModalDirectory() {
	if a.skipDial {
		return
	}
	win := a.win
	cur := engine.ExpandHomePath(strings.TrimSpace(a.fDir))
	if cur == "" {
		cur = a.repoDir
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            win,
			Title:             "选择项目目录",
			DefaultPath:       cur,
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.update(func() {
			a.fDir = chosen
			a.fErr = ""
			a.fDirChecked = ""
			a.fDirProbing = ""
			a.probeModalDir(chosen)
		})
	}()
}

func (a *app) defaultModalAgent() string {
	// Worktree/Agent 弹窗优先选已启用且真实可用的 coding agent（claude/codex/gemini/opencode），再其次 shell。
	visible := a.visibleSelectableAgents()
	for _, pref := range []string{"claude", "codex", "gemini", "opencode", "shell"} {
		for _, ag := range visible {
			if ag.Name == pref && ag.Available {
				return formatAgentOption(ag.Name, true)
			}
		}
	}
	for _, ag := range visible {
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
	a.probeModalDir(a.fDir)

	dirReady := a.fDirChecked != ""
	dirIsGit := a.fDirIsGit
	baseName := a.fDirBaseBranch
	if baseName == "" {
		baseName = "main"
	}
	selectedBase := strings.TrimSpace(a.fBaseBranch)
	if selectedBase == "" {
		selectedBase = baseName
	}

	ui.Column(c).Width(540).Background(ui.Hex(tkSurface)).Radius(radiusLg).Padding(24).Gap(14).Children(func() {
		ui.Text(c, "新建 Worktree / Agent 工作区").FontSize(17).FontWeight(uiWeightSemibold)
		ui.Text(c, "日常打开本地终端直接按 ⌘N；这里可为任意 Git 仓库创建 Worktree 隔离分支或指定 Agent 工作区").
			FontSize(12).LineHeight(1.45).TextColor(t.TextMuted)

		ui.Field(c, "模式", func() {
			ui.Segmented(c.Key("ns-kind"), &a.fKind, "Worktree 隔离", "本地目录").FillEqually().Label("工作区模式")
		}).Description(func() string {
			if a.fKind == 0 && dirReady && !dirIsGit {
				return "所选目录不是 Git 仓库，请选择 Git 项目目录或切换为「本地目录」"
			}
			if a.fKind == 0 {
				return fmt.Sprintf("基于 %s 创建独立 git worktree 与分支，可随时 ⇧⌘G Diff 评审、回传批注、合并回 %s", selectedBase, selectedBase)
			}
			return "在指定项目目录直接开启一个工作区（可随时选择任意本地路径）"
		}())

		ui.Field(c, "项目目录", func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				dirInput := ui.TextInput(c.Key("ns-dir"), &a.fDir).Placeholder(a.repoDir).Grow(1)
				if dirInput.Changed() {
					a.fDirChecked = ""
					a.fDirProbing = ""
					a.probeModalDir(a.fDir)
				}
				ui.Button(c.Key("ns-browse"), "选择目录…").Height(30).Radius(radiusSm).FontSize(12).
					OnClick(a.pickModalDirectory)
			})
		}).Description(func() string {
			if a.fDirProbing != "" {
				return "正在检测目录是否为 Git 仓库…"
			}
			if !dirReady {
				return ""
			}
			if dirIsGit {
				cleanDir := filepath.Clean(engine.ExpandHomePath(a.fDir))
				resolvedDir := cleanDir
				if r, err := filepath.EvalSymlinks(cleanDir); err == nil {
					resolvedDir = r
				}
				if a.fDirRepoRoot != "" && a.fDirRepoRoot != cleanDir && a.fDirRepoRoot != resolvedDir {
					return fmt.Sprintf("✓ Git 仓库（主仓库 %s · 默认分支 %s）", a.shortHomePath(a.fDirRepoRoot), baseName)
				}
				return fmt.Sprintf("✓ Git 仓库（默认分支 %s）", baseName)
			}
			return "当前路径不是 Git 仓库（仅支持「本地目录」模式）"
		}())

		visible := a.visibleSelectableAgents()
		opts := make([]string, 0, len(visible))
		for _, ag := range visible {
			if strings.EqualFold(strings.TrimSpace(ag.Name), "demo") {
				continue
			}
			opts = append(opts, formatAgentOption(ag.Name, ag.Available))
		}
		if len(opts) == 0 {
			opts = []string{"● shell"}
		}
		ui.Field(c, "Agent / 终端", func() {
			ui.Combobox(c.Key("ns-agent"), &a.fAgent, opts).Label("Agent")
		})

		ui.Field(c, "名称（可选）", func() {
			ui.TextInput(c.Key("ns-name"), &a.fName).Placeholder("留空自动命名").AutoFocus()
		})

		if a.fKind == 0 {
			branchOpts := a.fDirBranches
			if len(branchOpts) == 0 {
				branchOpts = []string{baseName}
			}
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Start).Children(func() {
				ui.Box(c).Grow(1).Children(func() {
					ui.Field(c, "基于分支", func() {
						ui.Combobox(c.Key("ns-base-branch"), &a.fBaseBranch, branchOpts).
							Placeholder(baseName).Label("基于分支").FillWidth()
					})
				})
				ui.Box(c).Grow(1).Children(func() {
					ui.Field(c, "新分支名（可选）", func() {
						ui.TextInput(c.Key("ns-branch"), &a.fBranch).Placeholder("留空自动 feat/<id>").FillWidth()
					})
				})
			})
		}

		ui.Field(c, "初始 Prompt（可选）", func() {
			ui.TextArea(c.Key("ns-prompt"), &a.fPrompt).
				Placeholder("终端就绪后自动预填进输入框，不自动回车…").
				Font(a.codeFontFamily()).FontSize(13).LineHeight(1.45).Height(96)
		})

		if a.fErr != "" {
			ui.Text(c, a.fErr).FontSize(12).TextColor(ui.Hex(tkDanger))
		}

		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).AlignItems(ui.Center).Children(func() {
			ui.Button(c.Key("ns-cancel"), "取消").OnClick(func() {
				a.createOpen = false
			})
			ui.PrimaryButton(c.Key("ns-submit"), "创建并进入终端").
				Disabled(a.fKind == 0 && dirReady && !dirIsGit).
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
	dir := strings.TrimSpace(a.fDir)
	a.probeModalDir(dir)
	if kind == "worktree" && a.fDirChecked != "" && !a.fDirIsGit {
		a.fErr = "所选目录不是 Git 仓库，请更换 Git 目录或切换为「本地目录」"
		return
	}
	a.fErr = ""

	baseBranch := strings.TrimSpace(a.fBaseBranch)
	if baseBranch == "" {
		baseBranch = a.fDirBaseBranch
	}

	req := client.CreateWorkspaceRequest{
		Name:       strings.TrimSpace(a.fName),
		Agent:      agName,
		Branch:     strings.TrimSpace(a.fBranch),
		BaseBranch: baseBranch,
		Prompt:     a.fPrompt,
		Kind:       kind,
		Dir:        dir,
	}

	go func() {
		ws, err := a.cli.CreateWorkspace(req)
		launchedFallback := ""
		if err != nil && strings.Contains(err.Error(), "未知 agent") {
			if catAg, ok := engine.LookupCatalogAgent(agName); ok {
				fallbackReq := req
				fallbackReq.Agent = "shell"
				fallbackReq.Prompt = ""
				if ws2, err2 := a.cli.CreateWorkspace(fallbackReq); err2 == nil {
					ws = ws2
					err = nil
					launchedFallback = catAg.Bin
				}
			}
		}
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
			a.fBaseBranch = ""
			a.fPrompt = ""
			a.fErr = ""
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(fmt.Sprintf("已创建工作区：%s", ws.Name))
		})
		if launchedFallback != "" {
			time.Sleep(350 * time.Millisecond)
			_ = a.cli.SendInput(ws.ID, "agent", client.InputRequest{Data: launchedFallback, Submit: true})
		}
	}()
}
