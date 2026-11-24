package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// ptySession 对应 daemon /api/v1/sessions 返回的 v3 M0 会话摘要。
type ptySession struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Branch   string `json:"branch"`
	Dir      string `json:"dir"`
	Agent    string `json:"agent"`
	Alive    bool   `json:"alive"`
	ExitCode int    `json:"exit_code"`
}

// fetchSessions 拉取 v3 PTY 会话列表（仅返回数据，由调用方决定何时刷新视图）。
func (a *app) fetchSessions() ([]ptySession, error) {
	resp, err := a.cli.HTTP.Get(a.cli.Base + "/api/v1/sessions")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var ss []ptySession
	if err := json.NewDecoder(resp.Body).Decode(&ss); err != nil {
		return nil, err
	}
	return ss, nil
}

// attachPTY 异步建立到指定会话的 WebSocket 终端连接，避免在主线程阻塞拨号。
func (a *app) attachPTY(sid string) {
	if a.ptyActiveID == sid && (a.ptyTerm != nil || a.ptyConnecting) {
		return
	}
	a.detachPTY()
	a.ptyActiveID = sid
	a.ptyConnecting = true
	a.ptyErr = ""
	a.ptySeq++
	seq := a.ptySeq

	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	base := a.cli.Base

	go func() {
		conn, err := newWSConnContext(parent, base, sid)
		if err != nil {
			a.update(func() {
				if a.ptySeq != seq {
					return
				}
				a.ptyConnecting = false
				a.ptyErr = "PTY 连接失败: " + err.Error()
			})
			return
		}
		term, err := terminal.New(terminal.Options{
			Conn:  conn,
			Font:  terminal.Font{Size: 13},
			Theme: parallelTerminalTheme(),
			OnSearch: func(st terminal.SearchStatus) {
				if a.ptyActiveID == sid {
					a.onTerminalSearch(st)
				}
			},
		})
		if err != nil {
			_ = conn.Close()
			a.update(func() {
				if a.ptySeq != seq {
					return
				}
				a.ptyConnecting = false
				a.ptyErr = "终端初始化失败: " + err.Error()
			})
			return
		}
		a.update(func() {
			if a.ptySeq != seq {
				term.Close()
				_ = conn.Close()
				return
			}
			a.ptyConnecting = false
			a.ptyConn = conn
			a.ptyTerm = term
		})
	}()
}

// detachPTY 断开当前 GUI 的 PTY 视图连接（daemon 侧 PTY 进程继续存活）。
func (a *app) detachPTY() {
	a.ptySeq++
	a.ptyActiveID = ""
	a.ptyConnecting = false
	a.ptyErr = ""
	a.resetTermSearch()
	if a.ptyTerm != nil {
		a.ptyTerm.Close()
		a.ptyTerm = nil
	}
	if a.ptyConn != nil {
		_ = a.ptyConn.Close()
		a.ptyConn = nil
	}
}

// newPTYSession 异步创建 v3 PTY 会话并自动 attach。
func (a *app) newPTYSession(agent string) {
	if agent == "" {
		agent = "demo"
	}
	a.act("已创建 PTY 会话", "启动 PTY ", func() error {
		body, _ := json.Marshal(map[string]string{
			"agent": agent,
			"name":  agent + " session",
		})
		resp, err := a.cli.HTTP.Post(a.cli.Base+"/api/v1/sessions", "application/json", strings.NewReader(string(body)))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
		}
		var s ptySession
		if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
			return err
		}
		sessions, _ := a.fetchSessions()
		a.update(func() {
			if sessions != nil {
				a.ptySessions = sessions
			} else {
				a.ptySessions = append(a.ptySessions, s)
			}
			a.attachPTY(s.ID)
		})
		return nil
	})
}

// ptyView 渲染 v3 可交互 PTY 会话：顶部条（返回 + 会话信息 + 查找）+ 查找栏 + MyGo terminal.View。
func (a *app) ptyView(c *ui.Context, t *ui.Theme) {
	var cur *ptySession
	for i := range a.ptySessions {
		if a.ptySessions[i].ID == a.ptyActiveID {
			cur = &a.ptySessions[i]
			break
		}
	}

	ui.Column(c).Grow(1).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Height(40).Padding(0, 12, 0, 12).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Button(c.Key("pty-back"), "← 返回").Height(28).Radius(6).FontSize(12).OnClick(func() {
				a.detachPTY()
			})
			if cur != nil {
				ui.Text(c, cur.Name).FontSize(14).Bold()
				ui.Text(c, "["+cur.Agent+"]").FontSize(11).Font("monospace").TextColor(agentBadgeColor(cur.Agent))
				ui.Text(c, cur.Branch).FontSize(12).Font("monospace").TextColor(t.TextMuted).Tooltip(cur.Dir)
			} else {
				ui.Text(c, "PTY 会话: "+a.ptyActiveID).FontSize(13).TextColor(t.TextMuted)
			}
			ui.Spacer(c)
			ui.Button(c.Key("pty-find"), "查找").Height(26).Radius(6).FontSize(11).
				Disabled(a.ptyTerm == nil).Tooltip("在终端中查找 ⌘F").
				OnClick(func() { a.termFinding = true })
		})

		if a.ptyConnecting {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "正在连接 PTY 会话…").FontSize(13).TextColor(t.TextMuted)
			})
			return
		}
		if a.ptyErr != "" {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Children(func() {
				ui.Text(c, a.ptyErr).FontSize(13).TextColor(ui.Hex(tkDanger))
				ui.PrimaryButton(c.Key("pty-retry"), "重试连接").OnClick(func() {
					sid := a.ptyActiveID
					a.ptyActiveID = ""
					a.attachPTY(sid)
				})
			})
			return
		}
		if a.ptyTerm == nil {
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
				ui.Text(c, "终端未就绪").TextColor(t.TextMuted)
			})
			return
		}

		a.terminalFindBar(c, a.ptyTerm)
		terminal.View(c.Key("pty-term-"+a.ptyActiveID), a.ptyTerm).Grow(1).FillWidth().AutoFocus()
	})
}

// terminalFindBar 渲染基于 MyGo v0.10.0 ui.FindBar + terminal.Search 的终端查找栏。
func (a *app) terminalFindBar(c *ui.Context, term *terminal.Terminal) {
	if term == nil {
		return
	}
	prevIdx := a.termMatchIdx
	bar := ui.FindBar(c.Key("term-find-bar"), &a.termFinding, &a.termQuery, a.termSearch.Total, &a.termMatchIdx)
	if !a.termFinding {
		if a.termLastQuery != "" {
			term.EndSearch()
			a.resetTermSearch()
		}
		return
	}
	if a.termQuery != a.termLastQuery {
		a.termLastQuery = a.termQuery
		term.Search(a.termQuery)
		return
	}
	if bar.Changed() && a.termSearch.Total > 0 {
		if a.termMatchIdx == (prevIdx+1)%a.termSearch.Total {
			term.SearchNext()
		} else {
			term.SearchPrevious()
		}
	}
}

func (a *app) onTerminalSearch(st terminal.SearchStatus) {
	a.termSearch = st
	if st.Selected > 0 {
		a.termMatchIdx = st.Selected - 1
	} else {
		a.termMatchIdx = 0
	}
}

func (a *app) resetTermSearch() {
	a.termFinding = false
	a.termQuery = ""
	a.termLastQuery = ""
	a.termSearch = terminal.SearchStatus{}
	a.termMatchIdx = 0
}

// activeTerminal 返回当前工作区正在展示的终端实例（用于 Cmd+F 查找等动作）。
func (a *app) activeTerminal() *terminal.Terminal {
	if a.ptyActiveID != "" {
		return a.ptyTerm
	}
	if a.tab == 0 && a.selID != "" {
		return a.terms[a.selID]
	}
	return nil
}
