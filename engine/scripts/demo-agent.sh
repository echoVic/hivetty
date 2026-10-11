#!/usr/bin/env bash
# demo-agent：一个模拟 coding agent 的脚本，用于演示 agentor 的并行编排能力。
# 用法：demo-agent.sh "<任务名>"
# 真实使用中，把这里的命令换成任意 agent CLI（codex / claude / opencode / …）即可，
# agentor 对 agent 的唯一要求是：它是一个能在 worktree 目录里运行的命令行程序。
set -uo pipefail

# 非交互式运行：禁用 git pager，避免 git diff 等命令在 PTY 里挂起等待按键
export GIT_PAGER=cat

TASK="${1:-未命名任务}"

say()  { printf '%b\n' "$*"; }
step() { printf '\033[1;36m▶ %s\033[0m\n' "$*"; }
ok()   { printf '\033[1;32m✔ %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m! %s\033[0m\n' "$*"; }

say ""
say "\033[1;37m[demo-agent]\033[0m 任务：$TASK"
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

## 变更记录（$TASK）

- [x] 新增 multiply 函数
- [x] 回归测试通过
EOF
sleep 2.5

step "验证改动…"
git diff --stat
if go vet ./... 2>/dev/null; then
	ok "go vet 通过"
else
	warn "go vet 不可用（跳过）"
fi
sleep 2.5

ok "任务完成：$TASK"
say ""
