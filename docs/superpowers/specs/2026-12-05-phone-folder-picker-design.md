# 手机新建任务时选 Mac 上的目录 设计

- 日期：2026-12-05
- 状态：待评审
- 依赖：远程控制台（[2026-11-30-remote-console-design.md](2026-11-30-remote-console-design.md)）

## 1. 目标

在手机的「新建任务」页，除了现有的仓库下拉（daemon 的默认目录加上已有工作区用过的仓库），还能浏览这台 Mac 上家目录（`~`）下的文件夹，选一个作为新任务的目录。选定的目录可以是 git 仓库，也可以是普通文件夹。

### 不在范围内

- 手输路径。
- 在手机上新建文件夹。
- 浏览家目录以外的位置（`/`、外接磁盘、`/tmp` 等）。
- 文件列表、文件内容预览：只列文件夹。

## 2. 已确认的决策

| 问题 | 决策 |
|---|---|
| 浏览范围 | 家目录 `~` 及其下所有子目录 |
| 隐藏目录 | 不显示，也不能选：名字以 `.` 开头的，以及 macOS 标记为隐藏的（如 `~/Library`） |
| 最近仓库 | 保留，放在选择器顶部 |
| 兼容 | daemon 在握手的 `features` 里声明 `fs`；没有这一项时页面保持原来的下拉 |

## 3. 安全上的变化

原设计（远程控制台 §4.3）规定 `workspace.create` 只接受 `options.get` 返回的 `repo_id`，「客户端不能传任意路径」。本设计放宽为：**客户端可以传家目录下、非隐藏的目录**。

依据：配对的设备已经等于完全控制这台 Mac（远程控制台 §4.6），能给 agent 派任务就能让它读写任何文件。放宽后新增的暴露面只是手机能看到家目录下的文件夹名，以及能在这些文件夹里开工作区，二者都不超出已有的权限。仍然保留的限制：

- 只在家目录内：daemon 对路径解析符号链接后再判断，`..`、指向家目录外的符号链接都不行。
- 不碰隐藏目录：`~/.ssh`、`~/.config`、`~/Library` 这类目录既不列出，也不能作为 `dir` 传入。
- 只列文件夹，不返回文件名和文件内容。

## 4. 协议

### 4.1 `fs.list`

| 参数 | 说明 |
|---|---|
| `path` | 可选，绝对路径。不带或为空表示家目录。 |

结果：

```json
{
  "path": "/Users/me/Documents/GitHub",
  "display": "~/Documents/GitHub",
  "parent": "/Users/me/Documents",
  "git": false,
  "entries": [
    {"name": "hivetty", "path": "/Users/me/Documents/GitHub/hivetty", "git": true},
    {"name": "notes", "path": "/Users/me/Documents/GitHub/notes", "git": false}
  ],
  "truncated": false
}
```

- `path` 是解析符号链接之前、清理过（`filepath.Clean`）的路径，页面用它做面包屑；`display` 把家目录前缀换成 `~`。
- `parent` 在家目录本身时为 `null`。
- `entries` 只含文件夹，按名字排序，不区分大小写。符号链接指向文件夹且目标在家目录内的也列出；其他符号链接跳过。
- `git`（顶层的指当前文件夹，`entries` 里的指各子文件夹）：该文件夹里有 `.git`（目录或文件，后者是 worktree）。只看这一层，不往上找。页面据此决定「独立 worktree」开关能不能开。
- 家目录下的 `Desktop`、`Documents`、`Downloads` 不探测 `.git`，`git` 恒为 `false`：它们受 macOS 隐私权限保护，探测里面的 `.git` 可能让 Mac 弹出授权询问，而这几个文件夹本身几乎不会是仓库。
- 最多返回 500 项，超出时 `truncated` 为 `true`。
- 3 秒超时覆盖整次处理（校验路径、读目录、逐项检查），不只是读目录。

错误：

| 情况 | 错误码 | 页面提示 |
|---|---|---|
| 路径不在家目录内，或含隐藏的一段 | `bad_params` | 「只能选家目录下的文件夹」 |
| 路径不存在或不是文件夹 | `not_found` | 「这个文件夹不存在了」 |
| 没有权限读取（macOS 隐私权限，`EPERM`/`EACCES`） | `permission_denied`（新增） | 「Mac 没允许 Hivetty 访问这个文件夹。到 Mac 的「系统设置 → 隐私与安全性 → 文件与文件夹」里打开 Hivetty 的权限。」 |
| 3 秒内没读完 | `timeout`（新增） | 「Mac 上读取这个文件夹太慢，稍后再试」 |

`~/Desktop`、`~/Documents`、`~/Downloads` 受 macOS 隐私权限保护。Hivetty 被允许访问过的可以正常列出；从没被允许过的，daemon 对它调 `access(2)` 得到 `EPERM`（2026-12-03 在本机验证过 `~/Desktop`），预计 `readdir` 同样返回 `EPERM`，映射为 `permission_denied`。实现时在隔离的测试 daemon 上实测确认。3 秒超时是兜底：万一系统在 Mac 上弹出授权询问而读取一直挂着，手机不会无限等待。

### 4.2 `workspace.create` 新增 `dir`

| 参数 | 说明 |
|---|---|
| `repo_id` | 原有：最近仓库里的一项 |
| `dir` | 新增：绝对路径，来自 `fs.list` |

两者恰好给一个，否则 `bad_params`。`dir` 的校验与 `fs.list` 相同（家目录内、无隐藏段、是文件夹、解析符号链接后仍在家目录内），校验通过后与选 `repo_id` 走同一条创建路径：`worktree` 只在目录是 git 仓库时生效。

新建成功后，该目录成为工作区的仓库，下次 `options.get` 会自然出现在最近仓库里，不需要另存「最近」。

### 4.3 能力声明

`Handlers.Features()` 增加 `fs`。新页面连旧 daemon 时没有 `fs`，页面保持原来的下拉；旧页面（中继还没更新）连新 daemon 时只是不用新方法，不受影响。

## 5. daemon 实现

- 新文件 `remote/folders.go`：
  - `homeDir()`：`os.UserHomeDir()`，再取 `filepath.EvalSymlinks` 得到真实路径（测试里可替换）。
  - `checkDir(path) (clean, real string, err error)`：`filepath.IsAbs`、`Clean`；相对家目录的每一段不能以 `.` 开头；`EvalSymlinks` 后的真实路径必须等于真实家目录或以「真实家目录 + `/`」开头；`Stat` 必须是目录。
  - `ListFolders(path string) (FolderList, error)`：在单独的 goroutine 里 `os.ReadDir`，用 3 秒超时等待；逐项过滤（隐藏名、隐藏标记、非目录、越界的符号链接），判断 `.git`，排序，截断。
- 隐藏标记：darwin 上读 `syscall.Stat_t.Flags & UF_HIDDEN`（`0x8000`），放在 `folders_darwin.go`；其他平台的 `folders_other.go` 返回 `false`。
- `Backend` 接口增加 `ListFolders(path string) (FolderList, error)`；`EngineBackend.Create` 处理 `CreateRequest.Dir`。
- `handlers.go`：分发 `fs.list`，把 `ErrPermission`、`ErrTimeout` 映射到新错误码；`CreateRequest` 增加 `Dir string`。
- 新增的汉字字符串在 `daemontext/english.go` 加英文，`go generate ./daemontext`。

## 6. 手机页面

新建任务页原来的「仓库」下拉换成「目录」一栏，显示选中目录的名字和 `~/…` 路径，点开是一个全屏选择器：

- **最近**：`options.get` 返回的仓库，git 仓库标「git」。点一项即选中并返回。
- **浏览 Mac 上的文件夹…**：进入浏览视图，从这台 Mac 上次浏览到的位置开始（存 `localStorage`，按 Mac 区分；第一次或那个位置读不到时从 `~` 开始）。
  - 顶部面包屑（`~ / Documents / GitHub`），点任一段跳回去。
  - 列表：文件夹名；git 仓库带「git」标签和一个「选择」按钮，直接选中不必先进去。点行本身是进入。
  - 底部固定按钮「选择「GitHub」」选中当前所在的文件夹。
  - 读取中显示加载状态；出错时在列表位置显示第 4.1 节的提示，面包屑仍可点。
  - `truncated` 时列表末尾提示「只显示了前 500 个文件夹」。
- 选中非 git 目录时，「独立 worktree」开关关闭并禁用（与现有行为一致）。
- 提交时：选的是最近仓库就发 `repo_id`，选的是浏览到的目录就发 `dir`。
- 没有 `fs` 能力时不显示「浏览…」，只有最近仓库，等同现在的下拉。

新增的界面文字走 `t()`，英文加进 `remote/web/i18n.js`。

## 7. 测试

- `remote/folders_test.go`（临时目录当家目录）：
  - 只列文件夹；按名字排序；`.` 开头的不列；带 `UF_HIDDEN` 标记的不列（darwin 上用 `chflags hidden` 造）。
  - `.git` 是目录或文件时都标 `git`。
  - 超过 500 项截断。
  - 越界：`..`、家目录外的绝对路径、指向家目录外的符号链接、含隐藏段的路径，都返回参数错误；指向家目录内的符号链接正常列出。
  - 无权限的目录（`chmod 000`）返回 `permission_denied`。
  - 读取超时：用可替换的读取函数模拟阻塞，3 秒（测试里调短）后返回 `timeout`。
- `handlers_test.go`：`fs.list` 参数与错误码映射；`workspace.create` 的 `repo_id` 与 `dir` 恰好给一个；`Features()` 含 `fs`。
- `engine_backend_test.go`：用 `dir` 建工作区，git 目录可以开 worktree，非 git 目录忽略 `worktree`。
- 页面：在本机浏览器（chrome-devtools）里连测试 daemon（独立 HOME 与端口），走一遍浏览 → 进入 → 选择 → 新建。无 `fs` 能力时退回下拉只在「新页面 + 旧 daemon」经中继时出现，直连时页面与 daemon 总是同一版本，走查构造不出来，靠代码审查确认。

## 8. 交付顺序

1. daemon：`folders.go` 与测试。
2. 协议：`fs.list`、`workspace.create` 的 `dir`、`fs` 能力、错误码，与测试。
3. 页面：选择器与新建任务页改动。
4. 文档：远程控制台设计 §4.3 的 `repo_id` 说明指向本文；README「远程访问」一节补一句可以浏览 Mac 上的文件夹；CHANGELOG。
