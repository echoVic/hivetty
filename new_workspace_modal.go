package main

import (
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
			Title:             tr("选择项目目录"),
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

func agentChipLabel(ag client.Agent) string {
	if strings.TrimSpace(ag.DisplayName) != "" {
		return strings.TrimSpace(ag.DisplayName)
	}
	if ent, ok := engine.LookupCatalogEntry(ag.Name); ok && ent.DisplayName != "" {
		return ent.DisplayName
	}
	if ag.Name == "shell" {
		return "Shell"
	}
	return ag.Name
}

// newWorkspaceModal 以无双层套壳的轻量 macOS Sheet 风格渲染新建 Worktree / Agent 工作区弹窗。
func (a *app) newWorkspaceModal(c *ui.Context, t *ui.Theme) {
	if !a.createOpen {
		return
	}
	pal := a.dialogPalette()
	winW, winH := c.Size()
	maxW := max(float32(320), winW-40)
	maxH := max(float32(280), winH-40)
	shadowAlpha := float32(0.45)
	if !pal.Dark {
		shadowAlpha = 0.20
	}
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

	ui.Modal(c, &a.createOpen, func() {
		// 顶部标题栏：标题 + 模式切换 Segmented + 关闭按钮
		ui.Row(c).FillWidth().Padding(14, 18, 12, 18).Gap(10).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, tr("新建 Worktree / Agent 工作区")).FontSize(15).FontWeight(uiWeightSemibold).Grow(1)
			ui.Segmented(c.Key("ns-kind"), &a.fKind, tr("Worktree 隔离"), tr("本地目录")).Label(tr("工作区模式"))
			iconButton(c, "ns-close", iconClose, 12, 24, 24, tr("关闭"), tr("关闭 (Esc)"),
				t.TextMuted, ui.Transparent, false, func() { a.createOpen = false })
		})

		// 紧凑表单主体
		ui.Column(c).FillWidth().Padding(14, 18, 14, 18).Gap(12).Children(func() {
			// 项目目录 + 内联 Git 状态徽章
			ui.Column(c).FillWidth().Gap(5).Children(func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, tr("项目目录")).FontSize(12).FontWeight(uiWeightMedium).TextColor(t.TextMuted)
					ui.Spacer(c)
					switch {
					case a.fDirProbing != "":
						ui.Text(c, tr("检测中…")).FontSize(11).TextColor(t.TextMuted)
					case dirReady && dirIsGit:
						cleanDir := filepath.Clean(engine.ExpandHomePath(a.fDir))
						resolvedDir := cleanDir
						if r, err := filepath.EvalSymlinks(cleanDir); err == nil {
							resolvedDir = r
						}
						msg := trf("✓ Git 仓库（默认分支 %s）", baseName)
						if a.fDirRepoRoot != "" && a.fDirRepoRoot != cleanDir && a.fDirRepoRoot != resolvedDir {
							msg = trf("✓ Git 仓库（主仓库 %s · %s）", a.shortHomePath(a.fDirRepoRoot), baseName)
						}
						ui.Text(c, msg).FontSize(11).TextColor(ui.Hex(pal.Success)).SingleLine()
					case dirReady && !dirIsGit:
						ui.Text(c, tr("非 Git 目录 · 仅本地模式")).FontSize(11).TextColor(ui.Hex(pal.Warn)).SingleLine()
					}
				})
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					dirInput := ui.TextInput(c.Key("ns-dir"), &a.fDir).Placeholder(a.repoDir).Grow(1)
					if dirInput.Changed() {
						a.fDirChecked = ""
						a.fDirProbing = ""
						a.probeModalDir(a.fDir)
					}
					ui.Button(c.Key("ns-browse"), tr("选择目录…")).Height(30).Radius(radiusSm).FontSize(12).
						OnClick(a.pickModalDirectory)
				})
			})

			// Agent / 终端（横向紧凑胶囊选择器，替代占位的全宽下拉框）
			visible := a.visibleSelectableAgents()
			if len(visible) == 0 {
				visible = []client.Agent{{Name: "shell", DisplayName: "Shell", Available: true}}
			}
			curAgent := strings.ToLower(parseAgentOption(a.fAgent))
			ui.Column(c).FillWidth().Gap(5).Children(func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, tr("Agent / 终端")).FontSize(12).FontWeight(uiWeightMedium).TextColor(t.TextMuted).Grow(1)
					ui.Button(c.Key("ns-manage-agents"), tr("管理接入…")).Height(20).Padding(0, 6, 0, 6).
						Radius(radiusXs).FontSize(11).Background(ui.Transparent).TextColor(t.TextMuted).
						OnClick(func() {
							a.createOpen = false
							a.openAgentSettingsModal()
						})
				})
				ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
					for _, ag := range visible {
						if strings.EqualFold(strings.TrimSpace(ag.Name), "demo") {
							continue
						}
						sel := strings.EqualFold(ag.Name, curAgent)
						bg := ui.Hex(pal.Bg)
						fg := ui.Hex(pal.Text)
						bd := t.Border
						if sel {
							bg = ui.Hex(pal.Accent).Alpha(0.15)
							fg = ui.Hex(pal.TextStrong)
							bd = ui.Hex(pal.Accent)
						}
						dotCol := agentSettingsAccentFor(pal, ag.Name)
						if ag.Name == "shell" {
							dotCol = ui.Hex(pal.AgentShell)
						}
						agCopy := ag
						chip := ui.ButtonBase(c.Key("ns-chip-"+ag.Name)).Height(28).Padding(0, 10, 0, 9).
							Gap(6).Radius(radiusSm).Background(bg).Border(1, bd).TextColor(fg).
							AlignItems(ui.Center).Label(formatAgentOption(ag.Name, ag.Available))
						chip.Children(func() {
							ui.Text(c, "●").FontSize(8).TextColor(dotCol)
							ui.Text(c, agentChipLabel(agCopy)).FontSize(12).FontWeight(uiWeightMedium).SingleLine()
						})
						if chip.Clicked() {
							a.fAgent = formatAgentOption(agCopy.Name, agCopy.Available)
						}
					}
				})
			})

			// 名称与分支（Worktree 时双栏并行对齐，减少纵向高度）
			if a.fKind == 0 {
				branchOpts := a.fDirBranches
				if len(branchOpts) == 0 {
					branchOpts = []string{baseName}
				}
				ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Start).Children(func() {
					ui.Box(c).Grow(1).Children(func() {
						ui.Field(c, tr("名称（可选）"), func() {
							ui.TextInput(c.Key("ns-name"), &a.fName).Placeholder(tr("留空自动命名")).AutoFocus().FillWidth()
						})
					})
					ui.Box(c).Grow(1).Children(func() {
						ui.Field(c, tr("基于分支"), func() {
							ui.Combobox(c.Key("ns-base-branch"), &a.fBaseBranch, branchOpts).
								Placeholder(baseName).Label(tr("基于分支")).FillWidth()
						})
					})
					ui.Box(c).Grow(1).Children(func() {
						ui.Field(c, tr("新分支名（可选）"), func() {
							ui.TextInput(c.Key("ns-branch"), &a.fBranch).Placeholder(tr("留空 feat/<id>")).FillWidth()
						})
					})
				})
			} else {
				ui.Field(c, tr("名称（可选）"), func() {
					ui.TextInput(c.Key("ns-name"), &a.fName).Placeholder(tr("留空按目录自动命名")).AutoFocus().FillWidth()
				})
			}

			// 初始 Prompt
			ui.Field(c, tr("初始 Prompt（可选）"), func() {
				ui.TextArea(c.Key("ns-prompt"), &a.fPrompt).
					Placeholder(tr("终端就绪后自动预填至输入框，不自动回车…")).
					Font(a.codeFontFamily()).FontSize(12).LineHeight(1.45).Height(64).FillWidth()
			})

			if a.fErr != "" {
				ui.Text(c, a.fErr).FontSize(12).TextColor(ui.Hex(pal.Danger))
			}
		})

		// 底部操作条（与主面板区分的微抬升底栏）
		ui.Row(c).FillWidth().Padding(10, 18, 12, 18).Gap(8).AlignItems(ui.Center).
			Background(ui.Hex(pal.SidebarBg)).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			tip := tr("⌘N 秒开本地终端 · Esc 关闭")
			if a.fKind == 0 {
				tip = trf("基于 %s 创建独立 git worktree 与分支 · ⇧⌘G Diff 评审", selectedBase)
			}
			ui.Text(c, tip).FontSize(11).TextColor(t.TextMuted).SingleLine().Grow(1)
			ui.Button(c.Key("ns-cancel"), tr("取消")).OnClick(func() {
				a.createOpen = false
			})
			ui.PrimaryButton(c.Key("ns-submit"), tr("创建并进入终端")).
				Disabled(a.fKind == 0 && dirReady && !dirIsGit).
				OnClick(a.submitNewWorkspace)
		})
	}).Padding(0).Gap(0).Width(min(540, maxW)).MaxWidth(maxW).MaxHeight(maxH).
		Background(ui.Hex(pal.Surface)).Border(1, ui.Hex(pal.BorderStrong)).
		Radius(radiusLg).Clip().NoShadow().Shadow(0, 18, 42, 0, ui.RGBA(0, 0, 0, shadowAlpha))
}

func (a *app) submitNewWorkspace() {
	agName := parseAgentOption(a.fAgent)
	if agName == "" {
		a.fErr = tr("请选择一个 Agent 或 Shell")
		return
	}
	kind := "worktree"
	if a.fKind == 1 {
		kind = "local"
	}
	dir := strings.TrimSpace(a.fDir)
	a.probeModalDir(dir)
	if kind == "worktree" && a.fDirChecked != "" && !a.fDirIsGit {
		a.fErr = tr("所选目录不是 Git 仓库，请更换 Git 目录或切换为「本地目录」")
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
				a.notifyErr(tr("创建工作区失败"), err)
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
			a.notify(trf("已创建工作区：%s", ws.Name))
		})
		if launchedFallback != "" {
			time.Sleep(350 * time.Millisecond)
			_ = a.cli.SendInput(ws.ID, "agent", client.InputRequest{Data: launchedFallback, Submit: true})
		}
	}()
}
