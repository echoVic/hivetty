# MyGo v0.3.7 实现能力报告

> 调研对象：`github.com/egoist/mygo@v0.3.7`（源码在 `~/go/pkg/mod/github.com/egoist/mygo@v0.3.7`）
> 用途：为 agentor GUI 重设计（阶段 B）提供可直接落地的 API 依据。
> 结论先行：**任务清单里要求的组件/能力在 v0.3.7 全部存在**，无缺口；最大新增武器是 `ui.List`（虚拟列表 + FollowEnd 自动跟随，终端日志场景原生友好）和 `Split`（可拖拽分栏）。

---

## 0. 心智模型（先读这个，否则 API 用不顺）

- **声明式 + 立即模式**：`view(c *ui.Context)` 是窗口状态的纯函数，每帧重建；组件不是"创建一次持有引用"，而是每帧调用 `ui.Xxx(c, ...)`。
- **状态写在 view 闭包外**：状态放在 app 结构里；从 goroutine 改状态必须 `win.Update(func(){ ... })`（agentor 现有代码已这么做）。
- **样式是链式 builder**：`ui.Text(c, "x").FontSize(12).Bold().TextColor(t.TextMuted).Padding(...)`，所有样式方法返回 `Element`。
- **事件即查询**：不是回调注册，而是 `if ui.Button(c, "保存").Clicked() { ... }`，在同一帧内执行。
- **Theme 通过 `c.Theme()` 拿**，`t.Background / t.Surface / t.Accent / t.Success / t.Danger / t.Warning / t.TextMuted` 等；颜色 `ui.Hex("#...")`，`color.Alpha(0.16)`。

---

## 1. 组件能力清单（逐项确认 + 最小示例）

### 1.1 Split —— 可拖拽分栏 ✅

签名（`ui/split.go`）：

```go
ui.Split(c, &size, first, second)            // 左右分栏
ui.SplitVertical(c, &size, first, second)    // 上下分栏
// size: *float32，first 面板宽/高（DIP）；divider 拖拽实时写回 *size；
// 自动保持 40 DIP 最小边距；divider 获键盘焦点后可用方向键移动。
```

```go
// app.go 里存：leftSize float32 = 280
ui.Split(c, &a.leftSize,
    func() { /* 左侧任务列表 */ },
    func() { /* 右侧工作区 */ },
).Fill()
```

> 注意：`size` 指针必须指向 app 里持久存在的字段（不能是局部变量），因为拖拽过程跨帧写回。当前 agentor 用固定 `Width(280)` 左栏——阶段 B 可换成 `Split`。

### 1.2 Sidebar ✅

```go
ui.Sidebar(c, &a.selAgent, func() {
    ui.SidebarItem(c, "demo", nil, "demo 模拟 agent")
    ui.SidebarItem(c, "claude", nil, "Claude Code")
})
// selected *string：选中项 id；点击切换。icon 是 *ui.SVG（可传 nil）。
```

### 1.3 Tabs ✅

```go
ui.Tabs(c, &a.modeIdx, "终端", "Diff", "评审")
// selected *int；三个标签。紧凑样式用 ui.TabsBase(c, &n, count) 自定义每 tab。
```

### 1.4 Combobox / Select / Autocomplete ✅

```go
ui.Combobox(c, &a.newTaskAgent, []string{"demo", "claude"}).Label("Agent").Width(200)
ui.Select(c, &a.filter, []string{"全部", "运行中", "已完成", "已失败"})
ui.Autocomplete(c, &a.newTaskName, []string{"...建议..."})
```

### 1.5 TextArea / TextInput ✅

```go
ui.TextInput(c, &a.newTaskName).Placeholder("任务名…")
ui.TextArea(c, &a.newTaskPrompt).Placeholder("给 agent 的提示词…").Fill()
// 长内容编辑：TextAreaBuffer(c, *TextBuffer)
```

### 1.6 List / ListState —— 虚拟列表（终端/长列表关键）✅

签名（`ui/list_builder.go`）：`ui.List(c, state *ListState, n int, row func(i int))`。
ListState 关键字段（`ui/list.go`）：

| 字段/方法 | 作用 |
|---|---|
| `Key func(row int) any` | 行身份（如任务 ID）；行增删时焦点/选中不漂移 |
| `FollowEnd bool` | **从尾部开始并自动跟随**——聊天/日志场景原生支持；用户上翻自动暂停跟随，滚回末尾恢复 |
| `Selected *int` | 点击/上下键选中行；`Submitted`（双击/回车）回调做动作 |
| `ScrollTo(row, align)` / `ScrollToEnd()` / `ScrollIntoView(row)` | 编程滚动 |
| `Visible() (first,last)` / `AtEnd() bool` | 判断当前视口，做"回到底部"按钮 |

```go
// app: feedList ui.ListState   // FollowEnd: true
ui.List(c, &a.feedList, len(a.lines), func(i int) {
    ui.Text(c, a.lines[i]).Font("monospace").FontSize(12)
}).Fill()
```

> 注意：只构建可视行（overscan 2 行），百万行也不卡。**agentor 当前终端走 terminal 插件（xterm 仿真），List 是 diff 文件列表 / 任务列表的升级选项**。

### 1.7 Table ✅

```go
// app: tasksTable ui.ListState
ui.Table(c, &a.tasksTable, []ui.TableColumn{
    {Title: "任务", Width: 220}, {Title: "状态", Width: 80}, {Title: "分支", Width: 140},
}, len(a.tasks), func(row, col int) { /* 渲染单元格 */ })
```

### 1.8 Tree / Outline ✅

```go
ui.Tree(c, func() {
    ui.TreeItem(c, "engine/", &a.treeOpen, func() {
        ui.Text(c, "engine.go")
    })
})
// 大数据用泛型 Outline[K]：roots + children 回调惰性展开。
```

### 1.9 Badge / Avatar / Spinner / Progress ✅

```go
ui.Badge(c, "running")          // 状态小徽章
ui.Avatar(c, "张", nil)          // 名字首字头像；*Bitmap 可放图片
ui.Spinner(c)                   // 运行中指示
ui.Progress(c, 0.62)            // value 0~1
ui.Meter(c, v, lo, hi, nil)     // 分档计量
```

### 1.10 Toast ✅

最简（`*Context` 方法，**无需 viewport 配置即可用**）：

```go
if ui.Button(c, "合并").Clicked() {
    a.act("合并 ", func() error {
        err := a.cli.Merge(tk.ID)
        a.win.Update(func() {
            if err != nil { c.AddToast(ui.Toast{Title: "合并失败", Type: "error"}) }
            else          { c.Toast("合并完成") }   // 等价 AddToast{ID:msg,Title:msg}
        })
    })
}
c.ToastAction("任务已删除", "撤销", func(){ /* undo */ })
```

自定义外观才需要 `ToastViewportBase(c, fn(viewport, []Toast))` + `ToastBase`，默认外观已够用。同 ID 的 toast 重复触发会"重新计时"。

### 1.11 Tooltip ✅

```go
tip := ui.TooltipBase(c, anchorBtn, func(tip ui.Element) {
    ui.Text(c, "把已评审通过的任务分支合并回主分支").FontSize(11)
})
```

### 1.12 MenuButton ✅

```go
ui.MenuButton(c, "+ 新建任务", func(m *ui.Menu) {
    m.Add("从模板", ...)   // 具体 API 见 menu.go；弹出式菜单
})
```

### 1.13 窗口菜单栏 / Dock / 托盘 / 通知 ✅

**菜单栏**（`menu.go`，应用级）：

```go
mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
    {Label: "新建任务", Role: mygo.RoleAppMenu, Action: func(){ ... }},
    {Type: mygo.MenuItemSeparator},
    {Label: "退出", Role: mygo.RoleQuit},
}))
// 有 Role 体系（undo/copy/paste/quit/about...），macOS 自动进应用菜单。
```

**托盘**（`modules.go:427`，必须在 `App.WhenReady` 之后）：

```go
mygo.App.WhenReady(func() {
    tray, err := mygo.NewTray(mygo.TrayOptions{
        Icon: pngBytes, IconIsTemplate: true, Title: "agentor", ToolTip: "并行 agent 编排",
        Menu: mygo.NewMenu(...),
    })
    _ = tray
})
```

**系统通知**（`modules.go:564`）：

```go
n := mygo.NewNotification(mygo.NotificationOptions{Title: "任务完成", Body: tk.Name + " 已就绪待评审"})
n.OnClick(func(){ mygo.App.Focus() })
if err := n.Show(); err != nil { /* 未授权 ErrNotificationsDenied */ }
mygo.ClearNotifications() // 回到前台时清掉通知中心
```

> 注意：macOS 上通知需要打包后的 .app（`mygo build` 产物）；`go run` 裸二进制下 `NotificationsSupported()` 可能为 false——阶段 B 若做"任务完成提醒"，开发期要容忍 Show 失败。

### 1.14 macOS Vibrancy（毛玻璃）✅

`WindowOptions{Vibrancy: mygo.VibrancySidebar}`（或 `VibrancyWindow / VibrancyUnderPage` 等），配合页面透明背景即出毛玻璃效果。Linux 不支持，Windows 11 映射 Mica/Acrylic。

### 1.15 快捷键（两层）✅

**窗口内**（view 里每帧查询，`*Context` 方法）：

```go
if c.Shortcut(ui.Cmd, ui.KeyR) { /* Cmd+R 刷新 */ }
if c.Shortcut(ui.Cmd, ui.Key1+ui.Key(i)) { /* Cmd+1..9 切任务 */ }
```

**持久全局加速器**：`c.OnShortcut(ui.Cmd, ui.KeyQuit, mygo.App.Quit)`
修饰键常量：`ui.Cmd`（跨平台，mac=Super/Win=Ctrl）、`ui.Shift`、`ui.Alt`、`ui.Ctrl`。
**系统级全局热键**（app 失焦也响应）：

```go
mygo.GlobalShortcut.Register("CmdOrCtrl+Shift+Space", func(){ /* 唤起窗口 */ })
```

### 1.16 窗口截图 API ✅

```go
png, err := win.CapturePage()   // []byte PNG，当前可见页
os.WriteFile("after.png", png, 0644)
```

> 阶段 B 可直接用它做 before/after 自对比，不必依赖外部 screencapture。

---

## 2. 深色主题

- **默认行为**：跟随系统外观（`DarkTheme()` / `LightTheme()` 二选一自动）。
- **强制深色 + 定制色板**（在 view 第一帧、或 `App.WhenReady` 里）：

```go
func (a *app) view(c *ui.Context) {
    t := ui.DarkTheme()          // 从内置深色模板复制一份再改
    t.Accent = ui.Hex("#7c9eff") // 品牌蓝
    t.Success = ui.Hex("#34d399")
    t.Warning = ui.Hex("#fbbf24")
    t.Danger  = ui.Hex("#f87171")
    t.Spacing = 4                // 紧凑度：3 紧凑 / 4 默认 / 5 宽松
    t.FontSize = 13
    c.SetTheme(t)
    // ... 之后所有组件都用这个 t
}
```

> 注意：`SetTheme` 后**本帧及之后创建的组件**才用新主题；放在 view 最顶部最稳。改色板只改副本，别动全局单例。

**terminal 插件深色**：`terminal.Options{Theme: <light>, DarkTheme: <dark>}` 双主题；都不给则终端跟随窗口明暗。阶段 B 若窗口强制深色，建议显式给 `DarkTheme: terminal.DarkTheme()` 或自定义 ghostty 主题（`terminal.GhosttyTheme()` 可取内置主题名）。

---

## 3. 终端插件（plugins/terminal）现状与升级空间

- agentor 已在用：`terminal.New(Options{Conn: daemonConn})` + `term.Feed(b)` 把 SSE 字节喂进 xterm 仿真器（Ghostty libghostty-vt，运行时加载、无 cgo）。
- 能力：ANSI 256/真彩、滚动回滚 10MB、选择即复制、OSC8 超链接、键盘协议。
- 阶段 B 可加：`Options.Title`/`OnTitle`、`Transparent: true` 透进毛玻璃、`Font: terminal.Font{Size: 13}`、`Cursor`、`OnNotify`（终端 bell 时发桌面通知——agent 完成提醒可走这条）。

---

## 4. 对阶段 B 重设计的直接建议（基于现有代码）

| 现状（main.go） | 升级方向 |
|---|---|
| 左栏固定 `Width(280)` | `ui.Split(c, &a.leftSize, ...)` 可拖拽 |
| 任务卡片手写 Column+Background | 可用 `ui.List` + `ListState.Selected`（键盘可选），或 `ui.Table` 多列 |
| 顶栏手写 Row | `ui.Toolbar(c)`；状态点用 `ui.Badge` |
| 操作按钮平铺 | 主操作用 `ui.PrimaryButton`；危险操作 `ButtonBase` 配色；`ui.MenuButton` 收次要项 |
| 无 Toast | 评审/合并/启动结果走 `c.Toast` / `AddToast(error)` |
| 无快捷键 | `c.Shortcut(ui.Cmd, ui.KeyR)` 刷新、`Cmd+1..3` 切任务、`Cmd+Enter` 评审通过 |
| 状态栏手写 | 可保留；加"回到底部"按钮（`feedList.AtEnd()` 判断） |
| 浅色跟随系统 | 强制 `ui.DarkTheme()` 色板（设计规格定） |
| 任务卡片无 agent 字段 | 需 engine.Task + daemon taskJSON + client.Task 三层加 `Agent` 字段（agent-hint 已确认） |

---

## 5. 已验证事实

- `go build ./...` / `go vet ./...` / `go test ./...` 全绿（toolchain 自动切 go1.27.1）。
- daemon 复用既有 `/tmp/agentord -demo -port 18080`（PID 42756），`/healthz` `/api/tasks` `/api/agents` 均正常。
- GUI 真窗口跑通（见 `docs/before-redesign.png`）：任务列表、终端 feed、评审三按钮、刷新/diff/启动按钮、状态栏均可见可用。
