package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func clonePersistedUI(src *persistedWorkspaceUI) *persistedWorkspaceUI {
	if src == nil || src.Root == nil {
		return nil
	}
	return &persistedWorkspaceUI{
		Root:          remapPaneTIDs(src.Root, nil),
		FocusedPaneID: src.FocusedPaneID,
		ZoomedPaneID:  src.ZoomedPaneID,
		PaneSeq:       src.PaneSeq,
	}
}

func remapPaneTIDs(p *persistedPane, tidMap map[string]string) *persistedPane {
	if p == nil {
		return nil
	}
	out := &persistedPane{
		ID:        p.ID,
		Dir:       p.Dir,
		Pct:       p.Pct,
		First:     remapPaneTIDs(p.First, tidMap),
		Second:    remapPaneTIDs(p.Second, tidMap),
		ActiveTID: p.ActiveTID,
	}
	if mapped, ok := tidMap[p.ActiveTID]; ok && mapped != "" {
		out.ActiveTID = mapped
	}
	if len(p.Tabs) > 0 {
		out.Tabs = make([]string, 0, len(p.Tabs))
		for _, tid := range p.Tabs {
			if mapped, ok := tidMap[tid]; ok && mapped != "" {
				out.Tabs = append(out.Tabs, mapped)
			} else {
				out.Tabs = append(out.Tabs, tid)
			}
		}
	}
	return out
}

func (a *app) captureSessionSnapshots() []persistedSessionWorkspace {
	if len(a.workspaces) == 0 {
		return nil
	}
	out := make([]persistedSessionWorkspace, 0, len(a.workspaces))
	for i := range a.workspaces {
		s := &a.workspaces[i]
		dir := strings.TrimSpace(s.Dir)
		if dir == "" {
			dir = strings.TrimSpace(s.Cwd)
		}
		if dir == "" {
			continue
		}
		item := persistedSessionWorkspace{
			ID:             s.ID,
			Name:           s.Name,
			Kind:           s.Kind,
			Dir:            dir,
			Cwd:            liveWorkspaceDir(s),
			RepoRoot:       s.RepoRoot,
			Branch:         s.Branch,
			BaseBranch:     s.BaseBranch,
			Agent:          s.Agent,
			AgentSessionID: s.AgentSessionID,
			ResumeAgent:    s.ResumeAgent,
		}
		for _, tm := range s.Terminals {
			sid := tm.AgentSessionID
			rAg := tm.ResumeAgent
			if tm.ID == "agent" && sid == "" {
				sid = s.AgentSessionID
				rAg = s.ResumeAgent
			}
			item.Terminals = append(item.Terminals, persistedSessionTerminal{
				ID:             tm.ID,
				Role:           tm.Role,
				Title:          tm.Title,
				Cwd:            tm.Cwd,
				AgentSessionID: sid,
				ResumeAgent:    rAg,
			})
		}
		if wu := a.workspaceUIs[s.ID]; wu != nil && wu.root != nil {
			item.UI = &persistedWorkspaceUI{
				Root:          toPersistedPane(wu.root),
				FocusedPaneID: wu.focusedPaneID,
				ZoomedPaneID:  wu.zoomedPaneID,
				PaneSeq:       wu.paneSeq,
			}
		}
		out = append(out, item)
	}
	return out
}

func (a *app) saveSessionSnapshotAction() {
	if len(a.workspaces) > 0 {
		a.savedSessions = a.captureSessionSnapshots()
	}
	a.saveLayoutIfChanged()
	if !a.skipDial && a.cli != nil && a.connOK {
		go func() {
			if err := a.cli.SaveState(); err == nil {
				a.update(func() { a.notify(tr("已保存工作区会话快照（含分屏与 SessionID）")) })
				return
			}
			a.update(func() { a.notify(tr("已保存本地工作区会话快照")) })
		}()
		return
	}
	a.notify(tr("已保存工作区会话快照"))
}

func (a *app) restoreSavedSessionAction() {
	if a.restoringSession {
		return
	}
	if a.skipDial || a.cli == nil || !a.connOK {
		a.notify(tr("请先连接 daemon 后再恢复会话"))
		return
	}
	snap := append([]persistedSessionWorkspace(nil), a.savedSessions...)
	a.restoringSession = true

	go func() {
		defer a.update(func() { a.restoringSession = false })

		// 1) 优先尝试由 daemon 恢复它自身持久化文件里的会话。
		_, daemonList, _ := a.cli.RestoreState()
		if len(daemonList) == 0 {
			daemonList, _ = a.cli.ListWorkspaces()
		}

		// 记录当前已经存活的 (kind|dir) 避免重复创建。
		aliveByKey := make(map[string]client.Workspace, len(daemonList))
		for _, ws := range daemonList {
			k := ws.Kind + "|" + filepath.Clean(strings.TrimSpace(ws.Dir))
			aliveByKey[k] = ws
		}

		var restoredCount int
		remappedUIs := map[string]*persistedWorkspaceUI{}

		for _, saved := range snap {
			dir := strings.TrimSpace(saved.Dir)
			if dir == "" {
				continue
			}
			st, err := os.Stat(dir)
			if err != nil || !st.IsDir() {
				continue
			}
			kind := saved.Kind
			if kind != "worktree" && kind != "local" {
				kind = "local"
			}
			key := kind + "|" + filepath.Clean(dir)
			if existing, exists := aliveByKey[key]; exists {
				if saved.UI != nil {
					remappedUIs[existing.ID] = clonePersistedUI(saved.UI)
				}
				continue
			}

			agName := strings.TrimSpace(saved.Agent)
			if agName == "" || agName == "demo" {
				agName = "shell"
			}
			req := client.CreateWorkspaceRequest{
				Name:            saved.Name,
				Agent:           agName,
				Kind:            kind,
				Dir:             dir,
				Branch:          saved.Branch,
				BaseBranch:      saved.BaseBranch,
				ResumeSessionID: saved.AgentSessionID,
				ResumeAgent:     saved.ResumeAgent,
			}
			ws, cErr := a.cli.CreateWorkspace(req)
			if cErr != nil && req.ResumeSessionID != "" {
				// 若因旧 daemon 不认识或 CLI 已缺失无法 --resume，自动降级为正常打开原工作区目录。
				req.ResumeSessionID = ""
				req.ResumeAgent = ""
				ws, cErr = a.cli.CreateWorkspace(req)
			}
			if cErr != nil {
				continue
			}
			restoredCount++
			aliveByKey[key] = ws

			tidMap := map[string]string{"agent": "agent"}
			for _, tm := range saved.Terminals {
				if tm.ID == "" || tm.ID == "agent" {
					continue
				}
				tDir := strings.TrimSpace(tm.Cwd)
				if tDir == "" {
					tDir = dir
				}
				createdTerm, tErr := a.cli.AddTerminalInDir(ws.ID, tm.Role, tm.Title, tDir)
				if tErr == nil && createdTerm.ID != "" {
					tidMap[tm.ID] = createdTerm.ID
				}
			}
			if saved.UI != nil && saved.UI.Root != nil {
				remappedUIs[ws.ID] = &persistedWorkspaceUI{
					Root:          remapPaneTIDs(saved.UI.Root, tidMap),
					FocusedPaneID: saved.UI.FocusedPaneID,
					ZoomedPaneID:  saved.UI.ZoomedPaneID,
					PaneSeq:       saved.UI.PaneSeq,
				}
			}
		}

		finalList, lErr := a.cli.ListWorkspaces()
		a.update(func() {
			if lErr == nil {
				for wid, pui := range remappedUIs {
					if pui == nil || pui.Root == nil {
						continue
					}
					root, maxSeq := fromPersistedPane(pui.Root)
					if root != nil {
						seq := max(pui.PaneSeq, maxSeq)
						if seq <= 0 {
							seq = 1
						}
						a.workspaceUIs[wid] = &workspaceUI{
							root:          root,
							focusedPaneID: pui.FocusedPaneID,
							zoomedPaneID:  pui.ZoomedPaneID,
							paneSeq:       seq,
						}
					}
				}
				finalList = applyWorkspaceOrder(finalList, a.workspaceOrder)
				a.workspaces = finalList
				a.reconcileLoadedLayout(finalList)
				a.saveLayoutIfChanged()
			}
			if restoredCount > 0 || len(daemonList) > 0 {
				a.notify(trf("已恢复 %d 个工作区会话", len(finalList)))
			} else {
				a.notify(tr("未找到可恢复的工作区快照"))
			}
		})
	}()
}

// initTestResumeEnv 确保 tests 可引用 engine 包中的 resume 检查（保留编译一致）。
var _ = engine.SupportsNativeResume
