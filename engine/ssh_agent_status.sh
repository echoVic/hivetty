#!/bin/sh
# 由 Hivetty 安装：把 Claude Code / Codex 的状态写进所在终端（OSC 7501），Hivetty 据此显示状态和通知。
# 只上报状态和工具名，不发送对话内容。任何失败都静默退出，不影响 agent。
app=${2:-}
seq=
title=
case $app in
claude)
  in=$(cat)
  field() {
    printf '%s' "$in" | tr -d '\n' | grep -o "\"$1\" *: *\"[A-Za-z0-9_.-]*\"" | head -n 1 | sed 's/.*"\([^"]*\)"$/\1/'
  }
  case ${3:-} in
  SessionStart | SessionEnd) seq="state=clear" ;;
  UserPromptSubmit) seq="state=working" ;;
  PreToolUse)
    seq="state=working"
    title=$(field tool_name)
    ;;
  PermissionRequest) seq="state=blocked:kind=permission" ;;
  Notification)
    case $(field notification_type) in
    permission_prompt) seq="state=blocked:kind=permission" ;;
    elicitation_dialog) seq="state=blocked:kind=question" ;;
    esac
    ;;
  Stop) seq="state=done" ;;
  esac
  ;;
codex)
  case ${3:-} in
  *'"agent-turn-complete"'*) seq="state=done" ;;
  esac
  ;;
esac
[ -n "$seq" ] || exit 0
seq="$seq:app=$app"
if [ -n "$title" ]; then
  seq="$seq:title=$(printf 'Running %.100s' "$title" | base64 | tr -d '\n')"
fi

# agent 启动 hook 时会脱离终端，/dev/tty 打不开，所以沿父进程找它所在的终端。
ttys=
if [ -n "${TMUX:-}" ] && [ -n "${TMUX_PANE:-}" ]; then
  # tmux 默认会吞掉不认识的序列，直接写给连着它的终端。
  ttys=$(tmux list-clients -t "$TMUX_PANE" -F '#{client_tty}' 2>/dev/null)
fi
if [ -z "$ttys" ]; then
  pid=$PPID
  n=0
  while [ "${pid:-0}" -gt 1 ] && [ "$n" -lt 8 ]; do
    t=$(ps -o tty= -p "$pid" 2>/dev/null | tr -d ' ')
    case $t in
    '' | '?' | '??' | '-') ;;
    *)
      ttys=/dev/$t
      break
      ;;
    esac
    pid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
    n=$((n + 1))
  done
fi
for t in $ttys; do
  [ -c "$t" ] && (printf '\033]7501;%s\033\\' "$seq" >"$t") 2>/dev/null
done
exit 0
