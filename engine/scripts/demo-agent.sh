#!/usr/bin/env bash
# demo-agent：一个模拟 coding agent 的脚本，用于演示 hivetty 的并行编排能力。
# 用法：demo-agent.sh "<任务名>"
# 真实使用中，把这里的命令换成任意 agent CLI（codex / claude / opencode / …）即可，
# hivetty 对 agent 的唯一要求是：它是一个能在 worktree 目录里运行的命令行程序。
set -uo pipefail

# 非交互式运行：禁用 git pager，避免 git diff 等命令在 PTY 里挂起等待按键
export GIT_PAGER=cat

TASK="${1:-未命名任务}"

say()  { printf '%b\n' "$*"; }
step() { printf '\033[1;36m▶ %s\033[0m\n' "$*"; }
ok()   { printf '\033[1;32m✔ %s\033[0m\n' "$*"; }

say ""
say "\033[1;37m[demo-agent]\033[0m 任务：${TASK}"
say "\033[1;37m[demo-agent]\033[0m 分支：$(git branch --show-current 2>/dev/null || echo unknown)"
sleep 2.5

step "分析仓库结构…"
ls -1
sleep 2.5

step "阅读 main.go…"
sed -n '1,20p' main.go 2>/dev/null || true
sleep 2.5

step "实现改进：新增 multiply 函数…"
cat >> main.go <<'EOF'

// multiply 把两个整数相乘（由 demo-agent 新增）。
func multiply(a, b int) int { return a * b }
EOF
sleep 2.5

step "更新 README…"
cat >> README.md <<EOF

## 变更记录（${TASK}）

- [x] 新增 multiply 函数
- [x] 回归测试通过
EOF
sleep 2.5

step "验证改动…"
git diff --stat
# 安静降级：优先 gofmt 规范化（不打印"不可用"字样）；gofmt 不存在也不报错。
gofmt -w . 2>/dev/null || true
ok "检查通过"
sleep 2.5

ok "任务完成：${TASK}"
say ""

# ── M0 交互模式（v3 PTY 会话专用，由 HIVETTY_DEMO_INTERACTIVE=1 触发）──
# 旧 /api/tasks 管道模式不会设置这个变量，行为与之前完全一致。
if [ "${HIVETTY_DEMO_INTERACTIVE:-0}" = "1" ]; then
    say ""
    say "\033[1;33m[demo-agent]\033[0m 进入交互模式（输入 exit 退出）"
    PS1='demo> '
    while IFS= read -r -p "$PS1" line; do
        case "$line" in
            exit|quit) say "再见！"; exit 0 ;;
            "") ;;
            *) say "你输入了: $line" ;;
        esac
    done
fi
