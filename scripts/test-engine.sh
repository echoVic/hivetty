#!/bin/bash
# 把 engine 的测试分成 3 份并行跑；对时间敏感的那个最后单独跑。
set -uo pipefail
cd "$(dirname "$0")/../engine"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go test -c -o "$work/engine.test" . || exit 1
timing='TestControlPlaneOutputInputWaitAndEvents'
"$work/engine.test" -test.list '.*' | grep '^Test' | grep -vx "$timing" > "$work/all" || exit 1
pids=()
for i in 0 1 2; do
  names=$(awk -v i="$i" 'NR % 3 == i' "$work/all" | paste -sd'|' -)
  "$work/engine.test" -test.timeout=5m -test.run "^($names)\$" > "$work/$i.log" 2>&1 &
  pids+=($!)
done
status=0
for i in 0 1 2; do
  wait "${pids[$i]}" || { status=1; cat "$work/$i.log"; }
done
"$work/engine.test" -test.timeout=2m -test.run "^$timing\$" || status=1
[ "$status" -eq 0 ] && echo "engine: ok（$(wc -l < "$work/all" | tr -d ' ') + 1 个测试）"
exit "$status"
