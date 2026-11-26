# agentor 桌面 GUI 重设计规格 v2.0「Parallel Deck」

> **历史规格（superseded）**：以下是 agentor 时期（2026-10）的 Parallel Deck 规格，已不再与当前 Hivetty 实现一致。品牌身份见 [brand.md](brand.md)，当前产品 UI 语言见 [design.md](design.md)。

> 本文是 agentor MyGo 桌面 GUI 重设计的权威实现规格（2026-10-12 定稿）。
> 设计方：UI 设计师（Parallel Deck 概念，交互原型 https://bytedance.doubaoapps.com/app/app_17fwyy8m6kz）。
> 规格可直接指导 MyGo 原生 GUI 实现：**分区 → 组件 → 行为**三层全部落到 MyGo v0.3.7 能力；
> 禁止纯 Web 式交互（网页级滚动布局、浏览器式导航、像素级 CSS 动画）。中文为主，可中英混排。
>
> **引擎语义核对附注（实现方已核对 engine 源码后修正）**：
> - 「停止」的引擎终态是 `failed`（finalize 中 ctxCanceled → StatusFailed，输出缓冲保留），不是 pending。按钮随之回到「重跑」。§5.2 已按此修正。
> - 评审可随时覆盖提交（engine SetReview 直接覆写，无状态门禁）。
> - 合并由 daemon 强制：运行中 409、已合并幂等 409、冲突自动回滚。

## 0. 设计定位

- **心智模型**：并行 agent 工作台（deck）。一屏回答四问：几个 agent 在跑？各自进展？谁等我评审？合并了没？
- **审美延续**：延续 Web 控制台「现代深色工作台 + 状态可视化」语言；桌面版差异 = 更高信息密度、原生控件质感、等宽字体的终端气质。
- **三条硬原则**：状态四通道表达（符号+颜色+文案+动效，不单靠颜色）；评审/合并不打断看输出的心流（反馈走 Toast、确认走内联，不弹遮罩）；每个元素可映射 MyGo 组件清单。

## 1. 信息架构

```
主窗口 1180×760（默认）｜最小 960×600｜标题 "agentor — 并行 agent 编排工作台"
├─ A 顶栏 48px：品牌区（logo + agentor + 副标题）｜并行总览（并行环 Canvas + 计数）｜连接区（状态点 + 地址 + 刷新/重连）｜[＋ 新建任务]
├─ B 主区 ui.Split（水平，可拖拽）
│  ├─ B1 任务侧栏 ui.Sidebar（初始 300px，240–420）
│  │  ├─ B1.1 侧栏头 44px：「任务」+ 总数 + [＋ 新建]
│  │  ├─ B1.2 筛选 Tabs 36px：全部 / 运行中 / 待评审（带计数）
│  │  ├─ B1.3 任务卡列表（ui.List + ListState 虚拟滚动）
│  │  └─ B1.4 侧栏脚 28px：agent 注册表摘要（"4 agents · 3 可用"）
│  └─ B2 任务工作区
│     ├─ B2.1 任务头 60px：任务名 + 状态章 + agent 徽标 + 分支/worktree + 生命周期按钮
│     ├─ B2.2 上下文操作条 44px：视图 Tabs（终端/Diff）+ 评审组 + 合并
│     └─ B2.3 内容区：terminal.View 实时终端 ｜ Diff 双栏（ui.Split + ui.Tree）
│        └─ 覆盖层（显式时）：创建任务面板（scrim + 居中 Column）
└─ C 底部状态栏 28px：连接状态 + 操作提示 + 并行计数 + SSE 活动数
```

**导航逻辑**：左列表单击选中驱动右侧（↑/↓ 键盘可达）；内容区仅终端/Diff 两个 Tabs（⌘1/⌘2）；创建面板是 B2 上的显式浮层，非新窗口非页面跳转；全局动作唯一入口（新建：顶栏+菜单+⌘N；刷新 ⌘R；重连：失败时顶栏/错误卡）。

## 2. 布局线框（尺寸与分栏）

- 窗口 Grid：行1 顶栏 Fixed 48｜行2 主区 Fr 1｜行3 状态栏 Fixed 28。
- 主分栏 `ui.Split` 水平：初始 300，min 240，max 420，拖拽宽度持久化。
- Diff 内分栏：文件树 280 [200,400]，仅 Diff 视图存在。
- 侧栏内部：头 44 / Tabs 36 / 列表 Fr 1 / 脚 28；工作区内部：头 60 / 操作条 44 / 内容 Fr 1。
- 900px 最小宽度挤压顺序：侧栏压到 240 → 评审组收起备注输入框 → worktree 路径截断为「…」。
- 全窗口只有两处内部滚动：B1.3（虚拟列表）、Diff 右侧（ui.Scroll）；垂直方向永不页面级滚动。

## 3. 视觉风格（Design Tokens）

### 3.1 深色色板（Hex）与 MyGo Theme 映射

| Token | 色值 | 用途 | MyGo 映射 |
|---|---|---|---|
| bg.base | `#0D1117` | 窗口底 | `Theme.Background` |
| bg.surface | `#151B23` | 卡片/面板 | `Theme.Surface` |
| bg.surfaceHover | `#1B232E` | hover 行 | 派生常量 |
| bg.terminal | `#0A0E13` | 终端/diff 代码底 | terminal 主题 |
| border.subtle / strong | `#272F3A` / `#3A4552` | 描边/分割线 | 自定义常量 |
| text.primary / muted | `#E6EDF3` / `#9AA7B4` | 正文/次要 | `Theme.Text` / `TextMuted` |
| accent.brand | `#2DD4BF` | teal：选中/主按钮/hunk/焦点环 | `Theme.Accent`（Hover `#1FB8A5`、Pressed `#17A092`、Text `#052E2B`） |
| status.success | `#3FB950` | done/新增行/通过 | `Theme.Success` |
| status.warning | `#E3B341` | running | `Theme.Warning` |
| status.danger | `#F85149` | failed/删除行/打回/错误 | `Theme.Danger` |
| status.pending | `#8B98A5` | pending/未评审 | 归 `TextMuted` |
| selection | teal @15% | 选中卡/行 | `Theme.Selection` |
| focus.ring | `#2DD4BF` 2px | 键盘焦点 | `Theme.Focus` |
| inverse | `#E6EDF3` 底 | 反白徽章（已合并） | `Theme.Inverse` |

### 3.2 字体层级（系统原生字体，不打包 webfont）
Display 20 Bold（品牌）/ Title 16 Bold（工作区任务名）/ Body 14（卡片名、按钮）/ Secondary 13（状态、Tabs、徽标）/ Caption 12（分支、路径）/ Micro 11（徽标计数）/ **Mono 13**（终端、diff、分支名、路径——等宽字体是本设计的品牌记忆点之一）。

### 3.3 间距/圆角
4px 基（4/8/12/16/24）；卡片内边距 12、面板 24；圆角：控件 6 / 卡片 8 / 面板 10；层次用「surface 底 + 1px border.subtle」表达（原生无阴影体系）。图标全部用文本符号（○ ▶ ✔ ✘ ↻ ■ ⇥ ＋ ⚠），不引图标资源包。

### 3.4 品牌点缀（共 4 处，克制）
① logo mark = 24×24 圆角 teal 方块内三条平行横线（上短中长下短，Canvas 绘制），隐喻并行 agent；② 顶栏并行度环（Canvas 28×28 环宽 3，按状态分段着色）；③ 任务头状态章（符号+色，全界面视觉锚点）；④ 空态用同款三平行线大号淡色插画（TextMuted @20%，Canvas 绘制，零位图资源）。

### 3.5 agent 徽标配色（文本色点缀）
claude 橙 `#E58C4B`｜codex 青 `#2DD4BF`｜opencode 紫 `#B085F5`｜demo 灰 `#8B98A5`｜自定义蓝 `#7BA7D9`；形制 `[ agent名 ]` 等宽 Caption、圆角 4、1px 描边。

## 4. 组件规格表（元素 → MyGo 组件）

| 区域 | 元素 | MyGo 组件 | 关键参数 |
|---|---|---|---|
| A 顶栏 | 容器 / logo / 并行环 | `ui.Row`(Toolbar 语义) / `ui.Canvas` ×2 | 高 48，Gap 16 |
| A | 品牌/连接/按钮 | `ui.Text` / `ui.Spinner` / `ui.Button` | 新建 = Accent 主强调 |
| B | 主分栏 | `ui.Split` | 水平 300 [240,420] |
| B1 | 侧栏 / 筛选 / 列表 | `ui.Sidebar` / `ui.Tabs` / `ui.List`(ListState) + `ui.Scroll` | 卡高 64，Gap 8 |
| B1.3 | 任务卡（点击选中） | `ui.Column` | 选中 = Selection 底 + 左侧 2px teal 竖条 |
| B1.3 | 状态行 / 评审徽标 / agent 徽标 | `ui.Text`+`ui.Spinner` / `ui.Badge` / `ui.Text` | running 用 12px Spinner 替换符号（动效通道） |
| B1.4 | agent 摘要 | `ui.Text` + `ui.Menu` | 点击弹各 agent 可用性 |
| B2.1 | 任务头 / 生命周期按钮 | `ui.Row` / `ui.Button` | 高 60 |
| B2.2 | 视图切换 / 备注 / 评审·合并 | `ui.Tabs` / `ui.TextInput` / `ui.Button`×3 | 合并 = 主强调；禁用配 `ui.TooltipBase` 说明原因 |
| B2.3 | 终端 | `terminal.View` + `Feed`（Conn 模式沿现版 daemonConn） | 等宽 13，bg.terminal |
| B2.3 | Diff 分栏 / 文件树 / 内容 / 统计条 | `ui.Split` / `ui.Tree` / `ui.Scroll`+`ui.Text` / `ui.Text`+`ui.Progress` | 树 280 [200,400] |
| 覆盖层 | scrim / 面板 / 表单 | `ui.View` / `ui.Column` / `ui.TextInput`·`ui.Combobox`·`ui.TextArea` | 面板宽 560（≤B2−48 取小），Radius 10 |
| C 状态栏 | 容器 | `ui.Row` | 高 28 |
| 全局 | Toast / 焦点环 | `ui.ToastViewportBase`+`ui.ToastBase` / `Theme.Focus` | 锚定右下（状态栏上方），3.5s 自动消失 |
| 窗口级 | 菜单 / 托盘 / 通知 / 快捷键 / vibrancy | `Menu`/`NewMenu` / `NewTray` / 系统通知 / 键盘快捷键 / 窗口能力 | 见 §5.6–5.7 |

## 5. 交互细节

### 5.1 创建任务（⌘N / 顶栏 [＋ 新建任务] / 菜单）
打开 scrim（bg.base @60%）+ 居中面板，Esc 关闭，焦点落任务名。表单：任务名（TextInput，必填）→ agent（Combobox，数据源 GET /api/agents，每项「agent名 · ●可用/○未安装」，未安装禁选，默认第一个可用）→ 分支（可选，placeholder「留空自动 feat/<id>」）→ prompt（TextArea ≥4 行，必填，等宽 13）。校验纯前端：必填为空 → 描边 Danger + Caption 红字，不发请求。两个提交：**[创建]**（登记为 pending）与 **[创建并启动]**（登记 + 立即 POST start）。成功 → Toast + 关闭面板 + 新卡置顶选中 + 切到终端视图；失败 → Toast danger + 保留输入。

### 5.2 生命周期按钮（单按钮位，随状态切换）
- pending → **[▶ 启动]**（主强调，POST start 后按钮 Spinner，SSE snapshot/轮询确认转 running）
- running → **[■ 停止]**（Danger 描边，POST stop）
  - **引擎语义（已核对）**：stop 的终态是 failed（finalize: ctxCanceled → StatusFailed），输出缓冲保留；按钮随之回到 **[↻ 重跑]**。
- done/failed → **[↻ 重跑]**：**内联二次确认**——首次点击按钮文字变「确认重跑？输出将清空」（Danger），3s 内再点才执行，超时还原。重跑清空输出属破坏性操作，用内联确认而非对话框，不打断心流。

### 5.3 评审与合并（B2.2 右组）
任务 done/failed 才显示评审组（running/pending 隐藏留白，不做灰置）。**[✔ 通过]** POST approve（备注可选）→ Toast + 徽标「✔ 已通过」+ 合并按钮点亮；**[✘ 打回]** POST reject（备注为空可用但 Tooltip 建议「填写打回原因」）→ 徽标「✘ 已打回」。评审可覆盖（最后一次提交为准，非破坏性，无需二次确认）。**[⇥ 合并]** 仅 approved 可用（否则禁用 + Tooltip「先评审通过」）→ **内联二次确认**「确认合并到 main？」3s → POST merge：成功 Toast「feat/task-1 → main 已合并」+ Inverse 徽标「⇥ 已合并」+ 按钮禁用（幂等 409）；冲突 Toast danger「合并冲突，已自动回滚，主仓库未受影响」。

### 5.4 视图与 Diff
Tabs + ⌘1/⌘2，会话内记住每任务上次视图。首次切 Diff → GET diff，期间 `ui.Progress` 不确定态 +「正在采集 diff…」；缓存随任务状态变化（SSE exit/exitCode）失效重拉。文件树按目录层级折叠（默认展开至第一层含文件），叶子行 `[+n −m] 文件名`：新增>删除偏 Success、反之 Danger、纯改名 Accent。右侧逐行等宽 13，行首固定符号列（+/−/空）强化色弱可读；行色：hunk=`#2DD4BF`、+=Success、−=Danger、diff 头=TextMuted、上下文=Text。统计条「6 个文件 · +84 −27」+ [复制 diff]。

### 5.5 终端
terminal.View Conn 模式，SSE snapshot → output* → exit；exit 触发状态刷新 + 并行环更新。流中断（Tail onerror）→ 终端右上角浮出 Badge「⚠ 输出流中断」+ [重连流]，内容保留不清。

### 5.6 快捷键
⌘N 新建｜↑/↓ 列表选择（循环）｜⌘Enter 启动（含二次确认规则）｜⌘. 停止｜⌘1/⌘2 视图｜A 通过 / R 打回（仅 done/failed 且焦点不在输入控件时）｜⌘M 合并｜⌘R 刷新/重连｜Esc 关闭创建面板（不清空选择）。

### 5.7 菜单/托盘/通知（P2）
菜单四组（agentor：关于/GitHub/退出；任务：新建/启动/停止/重跑/通过/打回/合并；视图：终端/Diff/刷新/侧栏显隐；帮助：快捷键/CLI 对照）。托盘 = logo 缩版，菜单「显示/新建/退出」，默认关窗即退出（贴合「几十 MB 随开随关」人设，不做后台驻留）。系统通知：任务转 done/failed 且窗口失焦时发送，点击聚焦并选中该任务。窗口：尺寸与分栏持久化，位置不持久化（沿现状 Center() 防小屏窗外）。macOS vibrancy 标题栏。

### 5.8 确认/撤销语义总表
启动/停止/重跑 = 按钮内 Spinner → 状态章变化 + Toast（重跑二次确认前置防误触）；评审 = 天然可逆（覆盖提交）；合并 = 内联二次确认 + 引擎冲突自动回滚兜底；创建任务 = 无删除 API 故不提供撤销（如实无此能力，不假装）；失败 = Toast danger 5s + 状态栏红字，界面不乐观更新。

## 6. 状态呈现规范

### 6.1 状态 × 评审矩阵（四通道）

| 状态 | 符号 | 颜色 | 文案 | 动效 |
|---|---|---|---|---|
| pending | ○ | `#8B98A5` | 待启动 | 无 |
| running | ▶ | `#E3B341` | 运行中 | 12px Spinner 替换符号 |
| done | ✔ | `#3FB950` | 已完成 | 无 |
| failed | ✘ | `#F85149` | 失败 | 无 |

评审徽标：— 未评审（TextMuted；done 任务用 teal 描边强化「待办」）/ ✔ 已通过（Success）/ ✘ 已打回（Danger）/ ⇥ 已合并（Inverse 反白）。卡片三行：状态行（状态章+评审徽标）→ 任务名（14 Bold）→ agent 徽标 + 分支（等宽 Caption）；worktree 完整路径只在任务头出现。

### 6.2 并行度三处同源（同一内存态渲染）
顶栏 Canvas 环按任务数分段（running 琥珀/done 绿/failed 红/pending 灰@40%）+ 摘要「3 运行 · 2 完成 · 1 失败」（Tooltip 全分解含待评数）；状态栏微缩「▶3 ○1 ✔5 ✘1 · SSE ×3」（SSE 活动数证明「实时」在发生）；Tabs 计数 全部(6)/运行中(3)/待评审(2)——待评审 = done 且未评审。数据源：2s 轮询 GET /api/tasks + SSE snapshot upsert。

### 6.3 空/加载/错误态
- **无任务空态**：侧栏居中三平行线插画 +「还没有任务」+ [＋ 新建任务]；工作区同款放大 + 三步引导「1 选 agent → 2 写 prompt → 3 启动，agent 将在独立 worktree 并行工作」。
- **未选中空态**：工作区「从左侧选择一个任务」，终端/Diff/评审组不渲染（非灰置）。
- **加载态**：首次连接 <500ms 不显示加载 UI（防闪烁），≥500ms 显示 Spinner +「连接 daemon…」；轮询刷新不显示加载（原地 upsert）；Diff 采集用 Progress。
- **断连错误态**：顶栏 ○ 未连接（红）+ [重连]；侧栏保留末次数据但 50% 透明禁交互；工作区错误卡（✘ +「无法连接 daemon」+ 等宽命令 `agentord -demo -port 18080 &` + [重连] 主按钮）；状态栏红字。持久性错误用常驻 UI，不用会消失的 Toast。
- **操作失败**：Toast danger 5s + 状态栏红字。**SSE 中断**：终端右上 ⚠ Badge + 重连流。**Diff 空态**：「该任务暂无改动 — agent 尚未写入文件」。

## 7. 落地实现清单

- **P0 — 核心布局与状态可视化**：① Theme 色板覆写（§3.1）+ 派生常量；② Grid 三行 + ui.Split 主分栏（300 [240,420]）+ 尺寸/分栏持久化；③ 顶栏（品牌区/并行环 Canvas/连接区/新建按钮）；④ 侧栏 Tabs 筛选 + 任务卡改版（状态章/评审徽标/agent 徽标/分支，去掉卡内 worktree）+ ListState 虚拟滚动；⑤ 任务头 + 上下文条（评审组显隐规则）；⑥ Diff 文件树 Tree 化 + 符号列；⑦ 状态栏 + ToastViewport + 全部 act() 接 Toast；⑧ 空/加载/错误三态。
- **P1 — 创建任务流程**：① GET /api/agents 客户端方法 + 可用性模型；② 创建面板覆盖层 + 表单 + 校验；③ Combobox（禁用未安装项）；④ POST /api/tasks 创建/创建并启动 + 成功选中新卡 + 失败保留输入。
- **P2 — 窗口级增强**：① 菜单（NewMenu）四组 + 托盘（NewTray）；② 系统通知（失焦 done/failed）+ 点击定位；③ 快捷键全套（含输入态拦截）；④ Tooltip 补齐（禁用原因/并行环分解/agent 可用性）；⑤ vibrancy、[复制 diff]、二次确认文案打磨。

---

# v2.1 delta「Parallel Deck · 减负版」

> 基线 v2.0。本轮只做删减、合并、留白、对齐，不引入任何新元素/新概念。已落地。

## §1 顶栏
左→右：logo mark 24 + wordmark「agentor」20 Bold + Spacer + 连接区（● + daemon，Tooltip 地址/错误）+ [↻ 28×28 刷新]（断连时变 [重连]）+ [＋ 新建任务]（32 高 primary）。删副标题、删并行度分段条与摘要。

## §2 并行度统计归一
唯一保留：侧栏 Tabs 计数「全部 n / 运行中 n / 待评审 n」。删顶栏分段条摘要；删状态栏计数与 SSE 活动数。

## §3 底部状态栏
整行删除。Grid 改两行（48 + Fr）。反馈走 Toast；连接详情走顶栏 Tooltip；agents 摘要移回侧栏脚。

## §4 侧栏
删侧栏头行（「任务」标题 + [＋新建]），新建入口归顶栏唯一；Tabs 上移首行 36px；脚 28px agents 摘要保留。

## §5 任务卡（三行→两行，52 高）
行1：状态符号（running Spinner）+ 任务名 14 Bold + Spacer + 评审微型符号（✔/✘/—/⇥，11px）。
行2：[agent] 11px mono 彩色 + 分支 11px mono muted。删状态文字标签、删评审文字徽标。

## §6 任务头（60→44 单行）
任务名 16 Bold + [agent] + 分支 12 mono muted（Tooltip worktree 路径）+ Spacer + 生命周期单按钮。删状态章。

## §7 间距统一
主区左右 16（顶栏 20）；区块 Gap 12；同组按钮 Gap 8；卡内 H12/V8；操作条按钮 28 高 / 12 字 / 圆角 6；主强调 32 高 / 圆角 6。

## §8 demo 输出降噪
`engine/scripts/demo-agent.sh`：`$TASK` 改 `${TASK}` 消除 `set -u` 全角括号误拆 unbound；go vet 步骤换为 gofmt -w 安静降级 + 「检查通过」，不再打印「go vet 不可用」。
