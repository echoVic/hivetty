# Changelog

All notable changes to Hivetty will be documented in this file.

## [0.1.0] - 2026-11-27

### Added

- **Workspace 工作区与原生 Ghostty VT 终端**：每个工作区绑定本地目录或独立 Git Worktree，支持多 Tab、无限递归左右/上下分屏、Tab 拖拽排序与跨窗格移动，以及 `hivettyd` 后台持久化与 `libghostty-vt` 无损状态重连。
- **按需 Git Worktree 与 `.hivetty.json` 生命周期**：支持选择基线分支创建隔离 Worktree，自动执行 `symlink`、`copy` 与异步 `setup` 初始化脚本，并提供一键合并回基线分支与脏 Worktree 保护提示的归档清理。
- **Diff 评审抽屉与批注回流**：内置 `ui.Outline` 树形文件目录与筛选、`editor.DiffView` 统一/并排对比、改动块上下跳转（`⌘F8` / `⇧⌘F8`）、18px 交互式 Minimap、行内评审批注一键回流终端（Send Back），以及 Markdown / 代码高亮完整文件快览与终端 `⌘+Click` 文件行号跳转。
- **内置本地 Web 预览与状态感知**：侧栏可点击监听端口直接在右侧 `WebView` 预览，支持 Claude Code / Codex Hooks 与 OSC 7501 状态协议、桌面通知与未读徽章、Liquid Glass 命令面板与通知弹窗。
- **CLI 控制面与 MCP Server**：内置 `hivetty ls / split / run / capture / send / wait` 与 JSON-RPC 2.0 `hivetty mcp` 服务端，支持通过应用菜单或命令面板一键安装 `hivetty` CLI 与 Claude Code Hooks。
- **主流 CLI Coding Agent 自动扫描与接入面板**：自动扫描本机已安装的 Claude Code / Codex / Gemini CLI / OpenCode / Copilot CLI / Pi / Kimi Code / Qwen Code / Aider / Amp / Grok Build / Antigravity CLI / Goose / Hermes Agent / OpenClaw / Cursor Agent / Cline CLI（自动过滤第三方残余 shim 并提取版本号），支持按需开关接入、快速新建工作区以及在终端中一键安装未装工具。
- **macOS 签名公证与原生自动更新**：接入 Developer ID 签名、Apple 公证、DMG 打包与 `plugins/updater/native` 原生检查/增量更新能力（应用菜单、命令面板与设置弹窗均支持手动检查与后台定时检查开关）。
