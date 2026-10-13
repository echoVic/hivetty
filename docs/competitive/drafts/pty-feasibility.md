# PTY / 可交互 agent 终端技术可行性调研

> 目的：竞品分析很可能指向「嵌入真实可交互的 agent 终端（PTY）+ 持续对话」。
> 本报告基于读 MyGo v0.3.7 源码 + 最小实验验证，不做推测。
> 日期：2026-10-12。不改项目代码。

## 结论先行

1. **MyGo terminal 插件本身就是一个完整终端模拟器**（Ghostty libghostty-vt），Command 模式可以直接在 GUI 里跑交互式 PTY 程序（bash / claude），键盘输入、ANSI、alternate screen、鼠标、Kitty keyboard protocol 全支持。**实验已跑通**：`terminal.Options{Command: []string{"/bin/bash"}}` 起窗口后出现 `bash-3.2$` 提示符，块光标可输入。
2. **Conn 模式天然双向**：源码注释明确——「what the terminal reads from it shows, and what is typed is written to it」。当前 agentor 用 `daemonConn.Write` 直接丢弃，改成把键盘输入转发到远端 PTY 是**零新 API**：只要 Conn.Write 里发网络包即可。
3. **Resize 已留接口**：Conn 只要实现 `Resize(cols, rows int) error`，终端在窗口尺寸变化时自动回调。
4. **daemon 侧要从 exec.Cmd 改成 PTY 托管**：现有 `engine/runner.go` 是 `exec.Cmd.Start()/Wait()` + 管道采集（非 PTY）。要跑 Claude Code/Codex 这类 TUI 必须换成 PTY。MyGo 自带 `internal/pty`（不可导入）；Go 生态标准方案是 `creack/pty`——**本机模块缓存里没有，需要新增一个纯 Go 依赖**（无 cgo，跨平台，约 2k 行）。
5. **传输层**：MyGo 的 `plugins/websocket` 是给 webview 页面 JS 用的，**不是 Go 侧 WS 客户端**。Go 侧要双向流式 PTY 传输，最佳是 WebSocket（需 `gorilla/websocket` 或 `nhooyr.io/websocket`，新增依赖）；继续走 SSE+POST 也能做（输出 SSE、输入 POST），但每条按键一个 HTTP 请求开销大、无法天然双向，**不推荐**。
6. 两种架构对比见 §4。对 agentor 的 API-first / headless 定位，推荐 **B：daemon 托管 PTY + GUI attach**。

---

## 证据

### 1. MyGo terminal 插件输入能力（源码：`plugins/terminal/terminal.go`）

`Options` 关键三项：

```go
type Options struct {
    Command []string          // GUI 本地起 PTY 跑这个程序
    Dir     string
    Env     []string
    Conn    io.ReadWriteCloser // 远端连接：读它=显示，敲键=写它
    // Conn 若实现 Resize(cols, rows int) error，终端在尺寸变化时自动调用
    OnExit func(code int)
    // ...
}
```

源码注释（terminal.go:57-61）原文：
> Conn connects the terminal to something other than a program, such as a remote shell: what the terminal reads from it shows, and what is typed is written to it. Command, Dir and Env are then ignored. A Conn with a method Resize(cols, rows int) error is told the size.

`Resize` 回调路径（terminal.go:610）：

```go
func (t *Terminal) resizeConn(c interface{ Resize(cols, rows int) error }, s gridSize) {
    ...
    c.Resize(s.cols, s.rows)
}
```

Command 模式内部：`internal/pty.Start(Options)` 起 PTY + 子进程（pty_unix.go 里 `Resize` 用 `ioctl(TIOCSWINSZ)` + SIGWINCH）。

### 2. 实验：Command 模式跑 bash（已跑通）

最小程序（scratch/pty-exp，已清理）：

```go
term, _ := terminal.New(terminal.Options{
    Command: []string{"/bin/bash"},
    Font:    terminal.Font{Size: 13},
})
mygo.NewWindow(mygo.WindowOptions{
    Title:   "pty-experiment",
    Width:   900, Height: 600,
    Content: ui.View(func(c *ui.Context) { terminal.View(c, term).Fill() }),
})
```

截图证据：窗口内出现 `bash-3.2$` 块光标提示符，标准交互式 shell。**结论：GUI 本地 PTY 路径零风险。**

### 3. daemon 侧现状（engine/runner.go）

```go
cmd *exec.Cmd
...
cmd.Start()
...
cmd.Wait()
```

普通管道采集 stdout/stderr，无 PTY。TUI 程序（claude 的 Ink 界面、codex 的 TUI）在管道里会退化成纯文本甚至拒绝启动。

### 4. PTY 库

- `creack/pty`：本机模块缓存**没有**，需 `go get`。纯 Go，跨平台（darwin/linux/windows），无 cgo。这是 Go 生态事实标准。
- MyGo `internal/pty`：不可导入（internal 包），不能复用。

### 5. WebSocket

MyGo `plugins/websocket` 是 webview 侧 JS `WebSocket` 类的桥，Go 侧只做握手/鉴权。**不能**当 Go 客户端用。
Go 侧 WS 客户端需新增依赖（`gorilla/websocket` 最成熟，或标准库 `net/http` 手动升级太脏）。

---

## 两种架构对比

### A. GUI 本地直接起 PTY（terminal.Command 模式）

```
GUI ──spawn──> PTY ──> claude 进程（worktree 目录）
```

- 优点：零网络、零新依赖（terminal 插件自带 PTY）；延迟最低；实现最简单（把现在 `terminal.New(Conn: daemonConn)` 换成 `terminal.New(Command: agent.Args, Dir: worktree)`）。
- 缺点：
  - **会话绑在 GUI 进程上**——关窗即死，跟 agentor 的 headless/daemon 定位直接冲突。
  - CLI（agentorctl）和别的客户端 attach 不上同一个会话。
  - 并行度受 GUI 窗口数限制；多任务需要多个 PTY 生命周期全在 GUI 管理。
  - 与现有 REST+SSE API-first 架构割裂。

### B. daemon 托管 PTY + GUI attach（推荐）

```
GUI ──WS/REST──> daemon ──PTY──> claude 进程（worktree）
                  ▲ CLI / 多客户端 也可 attach
```

- 优点：
  - 关 GUI 不丢会话，daemon 常驻；CLI 也能 `agentorctl attach <id>` 进同一 PTY。
  - 多客户端 attach（GUI + 手机 + web）天然。
  - 与现有 API-first / headless 定位一致，引擎职责统一。
- 缺点：
  - 新增依赖：`creack/pty`（daemon 侧）+ `gorilla/websocket`（双向流）。
  - 改造面比 A 大。

### 对 agentor 的建议

**选 B**，但可以分两步走：
1. **第一步（A 的简化版过渡）**：保留现有非 PTY 的「输出日志视图」做任务监控；新增一个「交互终端」按钮，点击后 GUI 本地 `Command` 模式在 worktree 起 PTY（直接跑 claude），用于人工接管/调试。这一步零新依赖，1-2 天工作量。
2. **第二步（完整 B）**：daemon 改 PTY 托管，加 `/api/tasks/{id}/pty` WebSocket 端点，GUI Conn 模式接 WS。这一步才是竞品级形态。

---

## 需要新增的依赖

| 依赖 | 用途 | 侧 | 大小/性质 |
|---|---|---|---|
| `github.com/creack/pty` | daemon 起 PTY 托管 agent 进程 | engine/daemon | 纯 Go，无 cgo，~2k 行 |
| `github.com/gorilla/websocket`（或 `nhooyr.io/websocket`） | GUI↔daemon 双向 PTY 流 | daemon server + client | 纯 Go，成熟 |

两者都在 Go 生态事实标准范畴，不引入框架，符合「不引入新框架」约束（是基础库不是框架）。

## 改造工作量估计（B 方案）

- daemon PTY 托管：runner.go 把 exec.Cmd 换 pty.Start，输出改 PTY master 读、输入写 PTY master，新增 Resize 端点；~200 行。
- WS 端点：`/api/tasks/{id}/pty` upgrade，把 WS 双向 pipe 到 PTY master；~100 行。
- client：新增 `AttachPTY(id, conn io.ReadWriteCloser)`；~50 行。
- GUI：把现在 `terminal.New(Conn: daemonConn)` 换成 WS-backed Conn（带 Resize 方法）；~80 行。
- 合计：~1-1.5 周（含测试和断连重连打磨）。

A 过渡方案（本地 Command 模式交互终端）：~1 天。
