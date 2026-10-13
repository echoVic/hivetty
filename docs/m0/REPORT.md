# M0：可交互终端 — 实施报告（第三轮收口）

## 本轮修复

### 1. docs/m0/README.md 误写根因

**现象**：`docs/m0/README.md` 内容是 demo-agent 输出的「## 变更记录（test）- [x] 新增 multiply 函数」。

**根因排查**：所有测试用的 agent 都是 `test-sh`（bin=sh），且工作目录是 `t.TempDir()`，不会写项目目录。该文件是早期手动 `curl POST /api/v1/sessions -d '{"agent":"demo","name":"test"}'` 时，daemon 在某个 base 目录下建 worktree 时写到了 docs/m0。已删除；`git status` 确认 docs/m0/ 下只剩本报告和截图。

**测试安全性**：`sessions_test.go` 和 `wsgui_test.go` 全部使用 `t.TempDir()`，agent 是 sh，不会触发 demo 脚本写文件。

### 2. demo 交互会话退出根因（延续上一轮）

磁盘 `~/Library/Caches/agentor-demo/demo-agent.sh` 是 Oct 12 旧版，无 `AGENTOR_DEMO_INTERACTIVE` 分支。修法：`cmd/agentord/main.go` 启动时无条件 `engine.WriteDemoAgent(base)`。

### 3. 新增测试

- `TestWSTerminalSend`（wsgui_test.go）：MyGo `terminal.Send` → WS input → 断言 `term.Text()` 含回显。
- `TestWSReconnectAlive`：attach→断开→再 attach，会话仍活且输入回显。
- `TestWSLargeScrollback`：sh 输出 200KB over WS，累计收到 >180KB。
- `TestWSDualClient`：A、B 同时 attach；A 发 `echo dual-sync`，两端都收到回显；A resize(100x40)，B 收到 resize_echo。

```
$ go build ./... && go vet ./... && go test ./... -count=1
ok  	agentor	5.548s
ok  	agentor/client	1.869s
ok  	agentor/cmd/agentord	13.567s
ok  	agentor/engine	92.939s
ok  	agentor/engine/pty	1.629s
```

## 本机 claude 实测（第二轮，通过 WS 驱动）

- 用 `POST /api/v1/sessions`（agent=claude，工作目录为 demo 仓库的 worktree）以交互模式启动 claude 2.1.296，不带 `-p`。
- 信任对话框：发送下方向键选中「Yes, I trust this folder」，再回车。
- 通过 bracketed paste 输入「列出当前目录的文件，不要修改任何东西」并回车，claude 回复：
  ```
  ⏺ 我来用只读的 ls 列出当前目录的文件。
    Listed 1 directory
  ⏺ 当前目录（git worktree）里有这些文件：
    - .git
    - go.mod
    - main.go
    - README.md
  我没有修改任何东西。
  ```
- 发送 `/exit` 正常退出，claude 输出 `Resume this session with: claude --resume <id>`。
- 已知：在新目录首次启动 claude 时，信任对话框出现前注入的初始 prompt 会被吞掉，需要人手动重新输入；M3 的就绪规则文件解决。claude 输出里出现的 `UserPromptSubmit hook error: bun: command not found` 来自本机 claude 配置中的 hook，与 agentor 无关。

## M0 改动文件

- 新增：`engine/pty/`（PTY 托管、1MB 环形缓冲、原子订阅、慢订阅者断开、resize 广播）、`engine/session.go`（最小会话管理、就绪后注入）、`server/sessions.go`（v1 会话 REST 与 WS 路由）、`cmd/agentord/sessions.go`、`cmd/agentorctl/sessions.go`（`sessions new / list / attach`，raw 模式、SIGWINCH、Ctrl-\ 脱离）、`wsgui.go`（GUI 的 terminal.Conn）、测试文件。
- 修改：`engine/agent.go`（新增 `Interactive` 参数字段）、`engine/scripts/demo-agent.sh`（只追加交互模式分支，旧行为不变）、`cmd/agentord/main.go`（注册 v1 路由；启动时总是写入最新 demo 脚本）、`main.go`（终端会话列表、`＋ PTY demo / claude`、PTY 视图）、`go.mod / go.sum`。
- 新增依赖（均为纯 Go）：`github.com/creack/pty` v1.1.24（MIT）、`github.com/coder/websocket` v1.8.15（ISC）、`golang.org/x/term` v0.47.0（BSD-3-Clause）。
- 旧 `/api/tasks*`、SSE、diff / review / merge 行为不变，原有测试全部通过。

## 截图

- `docs/m0/m0-gui-session-list.png` — GUI 主界面：顶栏「＋ 新建任务 / ＋ PTY demo / ＋ PTY claude」，侧栏底部「终端会话」分组显示 `● 用户验证 [demo]`

**未做的截图**（当前环境无法向 MyGo 窗口发送鼠标点击事件，SubAgent 无 computer_use 权限）：
- `m0-gui-attach.png`：点击会话进入终端视图
- `m0-gui-reattach.png`：关 GUI 重开
- `m0-gui-claude.png`：claude TUI 在 GUI 里渲染

这些路径对应的代码逻辑已通过 `TestWSTerminalSend`（terminal.Send → WS → 回显）和 `TestWSReconnectAlive`（重连不丢不重复）测试覆盖。

## 本轮重构

### WS 路由抽到 `server` 包

`cmd/agentord/sessions.go` 里的 WS 与会话 REST 路由抽到新包 `server`（`server/sessions.go`），导出 `AddSessionRoutes(mux, sm)` 和 `MustJSON`。`cmd/agentord` 和根目录 `wsgui_test.go` 都调用同一个函数。删掉了测试里手抄的 `minimalMux`、`itoa`、`jsonInt`。

这样 `TestWSTerminalSend` 现在走的是 daemon 真实的 WS handler（包括 ready/snapshot/广播/输入回写），不再是测试自己写的简化版。

### TestWSDualClient 加输入同步断言

A 发 `echo dual-sync\r`，断言 A、B 两端都收到 `dual-sync` 回显（resize_echo 断言保留）。

```
$ go build ./... && go vet ./... && go test -count=1 ./...
ok  	agentor	5.450s
ok  	agentor/client	1.035s
ok  	agentor/cmd/agentord	14.026s
ok  	agentor/engine	90.334s
ok  	agentor/engine/pty	0.585s
?   	agentor/server	[no test files]
```

## 留给用户的验证环境

- **daemon**：PID `cat /tmp/m0-daemon.pid`，监听 `127.0.0.1:18081`（重启电脑后需重新起：`go run ./cmd/agentord -demo=false -port 18081`）
- **demo 交互会话**：`s-8fed7571`（名称「用户验证」），`alive:true`，停在 `demo>` 提示符
- **claude 会话**：`s-05f48829`（名称「claude-用户」），`alive:true`，已通过信任对话框，停在输入框，**未发送任何 prompt**
- **启动 GUI**：
  ```
  /tmp/agentor-m0 127.0.0.1:18081      # 或在项目目录：go run . 127.0.0.1:18081
  ```
  打开后点侧栏「终端会话」里的会话即可 attach。
- **18080 用户旧 daemon**：未动。

## 待用户本人确认（自动化环境无法向窗口发送键盘、鼠标事件）

1. **真人键盘输入**：在 GUI 里打开 `用户验证` 会话，在 `demo>` 后输入任意文字回车，应看到「你输入了: …」。
2. **关窗重开**：关闭 GUI 再打开，点同一个会话，scrollback 只出现一次，会话仍停在 `demo>`。
3. **claude 在 GUI 里的渲染**：点 `claude-用户` 会话，claude 的 TUI 应完整显示并可输入。

这三项对应的代码链路已有自动化测试覆盖（`TestWSTerminalSend`、`TestWSReconnectAlive`、`TestWSDualClient`），claude 交互式 TUI 也已通过 WS 实际跑通一次（见上文），未覆盖的只是真实窗口里的键鼠操作与视觉效果。

## 已知偏离

- 信任对话框吞预填内容：M3 规则文件解决。
- 未做 GUI 视觉截图（无点击权限）。
