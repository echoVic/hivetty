# SSH 工作区：远端 Agent 状态、文件上传与 Diff 设计

- 日期：2026-12-22
- 前置：`2026-12-22-ssh-terminal-design.md`

## 1. 后台连接

`engine/ssh_exec.go` 的 `runSSHScript` 用系统 `ssh` 在远端跑一段 sh 脚本，脚本从标准输入传过去，与远端登录 shell 无关。

- `BatchMode=yes`：没有终端可以输密码，只支持免密登录，连不上时直接报错。
- `ClearAllForwardings=yes`、`RemoteCommand=none`：用户配置的转发只属于交互会话，后台连接再开一次会抢端口。
- `ControlMaster=no`：可以复用已有的共享连接，但不新开常驻连接。
- 输出只认 `HIVETTY:` 开头的行，远端登录脚本打印的内容不会混进来。

界面直接调用 engine，不加 daemon 接口。手机发图片走 daemon，上限 12 秒，因为手机等 15 秒就报超时。

## 2. Agent 状态

新版 Claude Code（2.1.355 实测）启动时会用 `OSC 7501;?` 探测终端，得到回应后自己上报状态，`app` 为 `claude-code`，经 SSH 也有效。hook 只为 Codex、旧版 Claude Code 和远端 tmux（探测会被 tmux 吞掉）准备。两边同时上报时状态一致，不会重复通知，因为通知只在状态变化时发。

hook 由用户在右键菜单里接入，改动远端之前先弹窗说明。

- 远端安装 `~/.hivetty/agent-status`（POSIX sh，不需要 jq、python 或 node），把状态写成 OSC 7501。终端本来就认识这个序列。
- Claude Code 启动 hook 时会脱离终端，`/dev/tty` 打不开（2.1.355 实测），所以脚本沿父进程找 agent 所在的终端。在 tmux 里直接写给连着的客户端终端，因为 tmux 默认吞掉不认识的序列。
- 只发状态和工具名，不发对话内容。
- 配置读回本机，用 `InstallClaudeHooks`、`InstallCodexHooks` 合并后写回。写入前核对 `cksum`，保留备份、权限和符号链接。
- 不动用户自己的 Codex `notify`，也不动另一个 Hivetty 装的 hook。
- 移除时脚本换成空操作，不删除，免得正在运行的 agent 报错。

有两种变化不会触发 hook，由 `sshAgentStatusStale` 判断：按 Esc 打断（工作中但画面静止 15 秒），以及答复权限确认（按键 2 秒之后画面仍在变化）。

## 3. 文件上传

粘贴、拖入和手机图片都经 `UploadSSHFiles` 传到 `~/.cache/hivetty/uploads/<批次>/<文件名>`，再粘贴远端路径。一次最多 50 MB，每次上传时清理一周前的批次。

## 4. Diff

`SSHDiff` 一次连接取回全部 git 输出，和本机共用 `assembleDiff` 解析。看的是新建时填的远端目录，不跟随终端里的 `cd`。

- 提交、还原和 PR 见第 5 节；daemon 的 Diff 和 Git 接口仍然拒绝 SSH 工作区。
- 只在打开和刷新时采集，不轮询。侧栏的远端分支和改动数取自最近一次采集；看过 Diff 的工作区，远端 agent 干完一轮时再采集一次，只更新侧栏，不动已经打开的 Diff。
- 界面直接采集，不经 daemon。手机端由 daemon 采集，最多 12 秒，不能评审。
- 没有本地 `main` 或 `master` 时，用 `origin` 上的作基线。
- 每段输出最多 8 MB，未跟踪文件最多 200 个、每个 1 MB，超出的不显示。

## 5. 远端 Git 操作

都在 `engine/ssh_git.go`，每次操作连一次，用户输入只放进脚本的位置参数。

- 提交和 PR 带上 Diff 里看到的分支，远端已经换了分支就拒绝。
- 还原未跟踪的新文件等于删除，删之前比对内容，变过就拒绝。
- 用远端的 `git` 和 `gh`，不支持交互输入；签名要输密码的提交会失败。
- 不管成功失败都重新采集 Diff：超时或断线时，远端可能已经做完了。
- 批注回传仍经 daemon。只有 Claude Code 或 Codex 报过状态、并且不在等确认时才贴进终端；否则另一头可能是 shell，文字会被当成命令。agent 被强行杀掉、没来得及清除状态时，这个判断可能出错。
- 手机上的提交和 PR 还要比对内容指纹（分支、HEAD、origin、全部未提交内容），和看 Diff 时不同就拒绝。算指纹要读完所有未跟踪的文件，所以桌面端不算。
- 不提供评审通过和合并，那是本机 worktree 的流程。

## 6. 远端端口

`StartSSHForward` 用 `ssh -N -L` 建隧道，只监听 127.0.0.1。

- 隧道归界面管，界面退出或崩溃时标准输入关闭，ssh 随之结束。
- 断线后用同一个本机端口重连，间隔逐渐拉长，共约 5 分钟。
- 用户开了连接复用时，关闭隧道要再发一次 `ssh -O cancel`。界面崩溃时发不出去，转发会留到主连接结束。
- 只在打开弹窗时读取端口，不轮询。

## 7. 验证情况

Diff、提交、还原、端口列表和隧道（含连接复用）用本机临时起的 OpenSSH `sshd` 验证过。

没有验证：真正的远端 Linux 主机、真实的 tmux、远端 Codex，以及用真实的 `gh` 创建 PR。
