package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

// openCreate 打开新建 Worktree / Agent 工作区弹窗（⇧⌘N），并按当前选中工作区目录预填默认项。
func (a *app) openCreate() {
	a.createDialogGeneration++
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
	if a.fSSHAgent == "" {
		a.fSSHAgent = formatAgentOption("shell", true)
	}
	a.fSSHKeep = !a.sshNoKeep
	a.loadSSHConfigHosts()
}

// openCreateSSH 打开同一个弹窗，直接停在「SSH 主机」。
func (a *app) openCreateSSH() {
	a.openCreate()
	a.fKind = createKindSSH
}

// newWorkspaceMenu 是各处「新建」菜单共用的几种工作区。
func (a *app) newWorkspaceMenu(m *ui.Menu) {
	m.Item(tr("新建本地终端 (⌘N)")).OnClick(onUI(a, a.quickNewWorkspace))
	m.Item(tr("新建 Worktree / Agent… (⇧⌘N)")).OnClick(onUI(a, a.openCreate))
	m.Item(tr("连接 SSH 主机…")).OnClick(onUI(a, a.openCreateSSH))
}

func (a *app) openCreateWithAgent(agent string) {
	a.openCreate()
	if strings.TrimSpace(agent) != "" {
		a.fAgent = strings.TrimSpace(agent)
	}
}

func (a *app) modalDir(rawDir string) string {
	dir := engine.ExpandHomePath(strings.TrimSpace(rawDir))
	if dir == "" {
		dir = a.repoDir
	}
	if dir != "" {
		return filepath.Clean(dir)
	}
	return ""
}

func (a *app) invalidateModalDirProbe() {
	a.createProbeGeneration++
	a.fDirChecked, a.fDirProbing = "", ""
}

func (a *app) probeModalDir(rawDir string) {
	dir := a.modalDir(rawDir)
	if dir == "" {
		a.invalidateModalDirProbe()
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

	a.createProbeGeneration++
	dialog, probe := a.createDialogGeneration, a.createProbeGeneration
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
			if !a.createOpen || a.createDialogGeneration != dialog || a.createProbeGeneration != probe || a.modalDir(a.fDir) != target {
				return
			}
			a.fDirProbing = ""
			a.fDirChecked = target
			a.fDirIsGit = isGit
			a.fDirRepoRoot = root
			a.fDirBaseBranch = base
			a.fDirBranches = branches
			a.fBaseBranch = base
		})
	}()
}

func (a *app) pickModalDirectory() {
	if a.skipDial {
		return
	}
	win, dialog := a.win, a.createDialogGeneration
	title := tr("选择项目目录")
	cur := engine.ExpandHomePath(strings.TrimSpace(a.fDir))
	if cur == "" {
		cur = a.repoDir
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            win,
			Title:             title,
			DefaultPath:       cur,
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		chosen := paths[0]
		a.update(func() {
			if !a.createOpen || a.createDialogGeneration != dialog {
				return
			}
			a.fDir = chosen
			a.fErr = ""
			a.invalidateModalDirProbe()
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

func (a *app) submitNewWorkspace() {
	if a.fKind == createKindSSH {
		a.submitSSHWorkspace()
		return
	}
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

	cli, dialog := a.cli, a.createDialogGeneration
	go func() {
		ws, err := cli.CreateWorkspace(req)
		launchedFallback := ""
		if err != nil && strings.Contains(err.Error(), "未知 agent") {
			if catAg, ok := engine.LookupCatalogAgent(agName); ok {
				fallbackReq := req
				fallbackReq.Agent = "shell"
				fallbackReq.Prompt = ""
				if ws2, err2 := cli.CreateWorkspace(fallbackReq); err2 == nil {
					ws = ws2
					err = nil
					launchedFallback = catAg.Bin
				}
			}
		}
		if err != nil {
			a.update(func() {
				if a.createOpen && a.createDialogGeneration == dialog {
					a.fErr = trErr(err)
				}
				a.notifyErr(tr("创建工作区失败"), err)
			})
			return
		}
		a.update(func() {
			if a.createOpen && a.createDialogGeneration == dialog {
				a.createOpen = false
				a.fName, a.fBranch, a.fBaseBranch, a.fPrompt, a.fErr = "", "", "", "", ""
			}
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(trf("已创建工作区：%s", ws.Name))
		})
		if launchedFallback != "" {
			time.Sleep(350 * time.Millisecond)
			_ = cli.SendInput(ws.ID, "agent", client.InputRequest{Data: launchedFallback, Submit: true, WhenReady: true})
		}
	}()
}

// newWorkspaceModal keeps common fields mounted while the directory probe and mode change.
func (a *app) newWorkspaceModal(_ *ui.Theme) {
	open := binding(a, &a.createOpen)
	kind := binding(a, &a.fKind)
	dir := binding(a, &a.fDir)
	agent := binding(a, &a.fAgent)
	name := binding(a, &a.fName)
	base := binding(a, &a.fBaseBranch)
	branch := binding(a, &a.fBranch)
	prompt := binding(a, &a.fPrompt)
	errText := binding(a, &a.fErr)
	sshHost := binding(a, &a.fSSHHost)
	remoteDir := binding(a, &a.fRemoteDir)
	sshAgent := binding(a, &a.fSSHAgent)
	isSSH := func() bool { return kind.Get() == createKindSSH }
	muted := s.TextColor(s.Palette.TextMuted)
	close := func() { a.createOpen = false }
	a.trackOverlay(&a.createOpen, a.invalidateModalDirProbe)
	ui.Watch(open.Get, func(show, _ bool) {
		if show {
			onUI(a, func() { a.probeModalDir(a.fDir) })()
		}
	})
	a.watchBaseBranch()
	baseName := func() string {
		a.observe()
		if a.fDirBaseBranch != "" {
			return a.fDirBaseBranch
		}
		return "main"
	}
	ui.Dialog(open, func(panel ui.Element) {
		a.styleFormDialog(panel, func() float32 { return 640 })
		// 从 SSH 入口打开时光标放在主机上。之后再切换模式不抢光标，免得打断键盘操作。
		startSSH := kind.Peek() == createKindSSH
		ui.Row().Style(s.Width(s.Fill), s.Padding(14, 18, 12, 18), s.Gap(10), s.Align(s.Center), s.BorderColor(s.Palette.Border), s.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Text(a.localeText("新建 Worktree / Agent 工作区")).Style(s.FontSize(15), s.FontWeight(s.Weight(uiWeightSemibold)), s.Grow(1))
			reactiveSegmented(kind, false, a.localeText("Worktree 隔离"), a.localeText("本地目录"), a.localeText("SSH 主机")).Key("ns-kind").Label(a.localeText("工作区模式")).OnChange(onUI(a, func() {}))
			a.formCloseButton("ns-close", "关闭", "关闭 (Esc)", close)
		})
		ui.Column().Style(s.Width(s.Fill), s.Padding(14, 18, 14, 18), s.Gap(12)).Children(func() {
			ui.Show(isSSH, func() { a.sshWorkspaceFields(sshHost, remoteDir, branch, startSSH) }, func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
					var caption ui.Element
					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
						caption = ui.Text(a.localeText("项目目录")).Style(s.FontSize(12), s.FontWeight(s.Weight(uiWeightMedium)), muted)
						ui.Spacer()
						ui.Text(func() string {
							a.observe()
							switch {
							case a.fDirProbing != "":
								return tr("检测中…")
							case a.fDirChecked == "":
								return ""
							case !a.fDirIsGit:
								return tr("非 Git 目录 · 仅本地模式")
							}
							cleanDir := a.modalDir(dir.Get())
							if a.fDirRepoRoot != "" && a.fDirRepoRoot != cleanDir {
								if resolved, err := filepath.EvalSymlinks(cleanDir); err != nil || a.fDirRepoRoot != resolved {
									return trf("✓ Git 仓库（主仓库 %s · %s）", a.shortHomePath(a.fDirRepoRoot), baseName())
								}
							}
							return trf("✓ Git 仓库（默认分支 %s）", baseName())
						}).Style(s.FontSize(11), s.SingleLine(true), s.TextColor(func() s.Color {
							a.observe()
							if a.fDirProbing != "" || a.fDirChecked == "" {
								return s.Palette.TextMuted
							}
							if a.fDirIsGit {
								return s.Hex(a.dialogPalette().Success)
							}
							return s.Hex(a.dialogPalette().Warn)
						}))
					})
					ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.TextInput(dir).Placeholder(func() string { a.observe(); return a.repoDir }).OnChange(onUI(a, func() {
							a.invalidateModalDirProbe()
							a.probeModalDir(a.fDir)
						})).Key("ns-dir").LabelledBy(caption).Style(s.Grow(1))
						ui.Button(a.localeText("选择目录…")).Key("ns-browse").Style(s.Height(30), s.Radius(radiusSm), s.FontSize(12)).OnClick(onUI(a, a.pickModalDirectory))
					})
				})
				a.workspaceAgentChips(agent, &a.fAgent, a.localAgentChoices, true)
			})
			ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Start)).Children(func() {
				ui.Box().Style(s.Grow(1)).Children(func() {
					reactiveField(a.localeText("名称（可选）"), func(caption ui.Element) {
						in := ui.TextInput(name).Placeholder(func() string {
							a.observe()
							if kind.Get() == 0 {
								return tr("留空自动命名")
							}
							if isSSH() {
								return tr("留空用主机名")
							}
							return tr("留空按目录自动命名")
						}).Key("ns-name").LabelledBy(caption).Style(s.Width(s.Fill))
						if !startSSH {
							in.AutoFocus()
						}
					})
				})
				ui.Show(func() bool { return kind.Get() == 0 }, func() {
					ui.Box().Style(s.Grow(1)).Children(func() {
						reactiveField(a.localeText("基于分支"), func(caption ui.Element) {
							ui.Combobox(base, func() []string {
								a.observe()
								if len(a.fDirBranches) == 0 {
									return []string{baseName()}
								}
								return a.fDirBranches
							}).Placeholder(baseName).Key("ns-base-branch").LabelledBy(caption).Style(s.Width(s.Fill))
						})
					})
					ui.Box().Style(s.Grow(1)).Children(func() {
						reactiveField(a.localeText("新分支名（可选）"), func(caption ui.Element) {
							ui.TextInput(branch).Placeholder(a.localeText("留空 feat/<id>")).Key("ns-branch").LabelledBy(caption).Style(s.Width(s.Fill))
						})
					})
				})
			})
			ui.Show(func() bool { return kind.Get() == 0 }, a.baseBranchRow)
			// 远端只开 shell 时没有地方填任务。
			ui.Show(func() bool { return !isSSH() || parseAgentOption(sshAgent.Get()) != "shell" }, func() {
				reactiveField(a.localeText("初始 Prompt（可选）"), func(caption ui.Element) {
					ui.TextArea(prompt).Placeholder(a.localeText("终端就绪后自动预填至输入框，不自动回车…")).Key("ns-prompt").LabelledBy(caption).
						Style(s.Font(func() string { a.observe(); return a.codeFontFamily() }), s.FontSize(12), s.LineHeight(1.45), s.Height(64), s.Width(s.Fill))
				})
			})
			ui.Show(isSSH, a.sshKeepField)
			ui.Show(func() bool { return errText.Get() != "" }, func() {
				ui.Text(errText).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Padding(10, 18, 12, 18), s.Gap(8), s.Align(s.Center),
			s.Background(func() s.Color { a.observe(); return s.Hex(a.dialogPalette().SidebarBg) }), s.BorderColor(s.Palette.Border), s.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Text(func() string {
				a.observe()
				if isSSH() {
					return tr("用系统 ssh 连接，密码等在终端里输入")
				}
				if kind.Get() != 0 {
					return tr("⌘N 秒开本地终端 · Esc 关闭")
				}
				selected := strings.TrimSpace(base.Get())
				if selected == "" {
					selected = baseName()
				}
				return trf("基于 %s 创建独立 git worktree 与分支 · ⇧⌘G Diff 评审", selected)
			}).Style(s.FontSize(11), muted, s.SingleLine(true), s.Grow(1))
			ui.Button(a.localeText("取消")).Key("ns-cancel").OnClick(onUI(a, close))
			ui.PrimaryButton(a.localeText("创建并进入终端")).Key("ns-submit").Disabled(func() bool {
				a.observe()
				if isSSH() {
					return strings.TrimSpace(sshHost.Get()) == ""
				}
				return kind.Get() == 0 && a.fDirChecked != "" && !a.fDirIsGit
			}).OnClick(onUI(a, a.submitNewWorkspace))
		})
	})
}

// localAgentChoices 是这台 Mac 上能选的 Agent。
func (a *app) localAgentChoices() []client.Agent {
	var visible []client.Agent
	for _, item := range a.visibleSelectableAgents() {
		if !strings.EqualFold(strings.TrimSpace(item.Name), "demo") {
			visible = append(visible, item)
		}
	}
	if len(visible) == 0 {
		return []client.Agent{{Name: "shell", DisplayName: "Shell", Available: true}}
	}
	return visible
}

// workspaceAgentChips 列出 choices 供选择，选中的写进 field。manage 时带上管理本机 Agent 的入口。
func (a *app) workspaceAgentChips(agent *ui.Signal[string], field *string, choices func() []client.Agent, manage bool) {
	muted := s.TextColor(s.Palette.TextMuted)
	ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(a.localeText("Agent / 终端")).Style(s.FontSize(12), s.FontWeight(s.Weight(uiWeightMedium)), muted, s.Grow(1))
			if !manage {
				return
			}
			ui.Button(a.localeText("管理接入…")).Key("ns-manage-agents").Style(s.Height(20), s.Padding(0, 6, 0, 6), s.Radius(radiusXs), s.FontSize(11), s.Background(s.Transparent), muted).
				OnClick(onUI(a, func() { a.createOpen = false; a.openAgentSettingsModal() }))
		})
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.For(func() []client.Agent {
				a.observe()
				return choices()
			}, func(item client.Agent) string { return item.Name }, func(item client.Agent) {
				value := formatAgentOption(item.Name, item.Available)
				ui.ButtonBase().Key("ns-chip-"+item.Name).Label(value).
					Style(s.Height(28), s.Padding(0, 10, 0, 9), s.Gap(6), s.Radius(radiusSm), s.BorderWidth(1), s.Align(s.Center), s.Dynamic(func() s.Attr {
						a.observe()
						pal := a.dialogPalette()
						if strings.EqualFold(item.Name, parseAgentOption(agent.Get())) {
							return s.Of(s.Background(s.Hex(pal.Accent).Alpha(0.15)), s.BorderColor(s.Hex(pal.Accent)), s.TextColor(s.Hex(pal.TextStrong)))
						}
						return s.Of(s.Background(s.Hex(pal.Bg)), s.BorderColor(s.Palette.Border), s.TextColor(s.Hex(pal.Text)))
					})).OnClick(onUI(a, func() { *field = value })).Children(func() {
					ui.Text("●").Style(s.FontSize(8), s.TextColor(func() s.Color {
						a.observe()
						pal := a.dialogPalette()
						if item.Name == "shell" {
							return s.Hex(pal.AgentShell)
						}
						return agentSettingsAccentFor(pal, item.Name)
					}))
					ui.Text(agentChipLabel(item)).Style(s.FontSize(12), s.FontWeight(s.Weight(uiWeightMedium)), s.SingleLine(true))
				})
			})
		})
	})
}
