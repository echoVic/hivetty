package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultShimDir 返回存放运行时 PATH 包装器（claude / codex）与临时 --settings JSON 的目录。
func DefaultShimDir() string {
	base, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "hivetty", "shims")
}

func buildClaudeHooksSettingsJSON(hookBin string) ([]byte, error) {
	quotedBin := quoteShellArg(hookBin)
	hooks := make(map[string]any, len(claudeHookEvents))
	for _, evName := range claudeHookEvents {
		hooks[evName] = []any{
			map[string]any{
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": quotedBin + " hook claude " + evName,
						"timeout": 5,
					},
				},
			},
		}
	}
	doc := map[string]any{"hooks": hooks}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

const claudeShimTemplate = `#!/bin/sh
set -u
self_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)

find_real_bin() {
  target="$1"
  old_ifs="$IFS"
  IFS=":"
  for d in $PATH; do
    [ -z "$d" ] && d="."
    case "$d" in
      */cmux-cli-shims|*/cmux-cli-shims/*|*/.cmuxterm/*|*/cmux.app/Contents/Resources/bin) continue ;;
    esac
    resolved=$(CDPATH= cd -- "$d" 2>/dev/null && pwd -P) || resolved=""
    [ "$resolved" = "$self_dir" ] && continue
    case "$resolved" in
      */cmux-cli-shims|*/cmux-cli-shims/*|*/.cmuxterm/*|*/cmux.app/Contents/Resources/bin) continue ;;
    esac
    cand="$d/$target"
    if [ -x "$cand" ] && [ ! -d "$cand" ]; then
      IFS="$old_ifs"
      printf '%s\n' "$cand"
      return 0
    fi
  done
  IFS="$old_ifs"
  return 1
}

real_bin=$(find_real_bin "claude") || {
  printf 'claude: command not found\n' >&2
  exit 127
}

unset CMUX_SURFACE_ID CMUX_WORKSPACE_ID CMUX_TAB_ID CMUX_PANEL_ID CMUX_SOCKET_PATH CMUX_CLAUDE_WRAPPER_SHIM CMUX_CLAUDE_WRAPPER_SHIM_ROOT CMUX_CODEX_WRAPPER_SHIM CMUX_CODEX_WRAPPER_SHIM_ROOT

if [ "${HIVETTY_HOOKS_DISABLED:-}" = "1" ] || [ "${HIVETTY_CLAUDE_HOOKS_DISABLED:-}" = "1" ] || [ -z "${HIVETTY_WORKSPACE_ID:-}" ] || [ -z "${HIVETTY_ADDR:-}" ]; then
  exec "$real_bin" "$@"
fi

settings_file="$self_dir/claude-hooks.json"
if [ ! -f "$settings_file" ]; then
  exec "$real_bin" "$@"
fi

inject=1
first_pos=""
expect_val=0
for arg in "$@"; do
  if [ "$expect_val" = "1" ]; then
    expect_val=0
    continue
  fi
  case "$arg" in
    --help|-h|--version|-v|--bare|--settings|--settings=*)
      inject=0
      break
      ;;
    --model|--output-format|--input-format|--permission-mode|--resume|--session-id|--add-dir|--agent|--effort|--setting-sources|--append-system-prompt|--append-system-prompt-file|--system-prompt|--system-prompt-file|--mcp-config|--plugin-dir|--tools)
      expect_val=1
      ;;
    -*)
      ;;
    *)
      if [ -z "$first_pos" ]; then
        first_pos="$arg"
      fi
      ;;
  esac
done

case "$first_pos" in
  mcp|plugin|plugins|update|upgrade|doctor|install|config|migrate-installer|setup-token|auth|login|logout|agents)
    inject=0
    ;;
esac

if [ "$inject" = "1" ]; then
  exec "$real_bin" --settings "$settings_file" "$@"
fi
exec "$real_bin" "$@"
`

func buildCodexShimScript(hookBin string) string {
	b1, _ := json.Marshal(hookBin)
	notifyOverride := fmt.Sprintf(`notify=[%s,"hook","codex"]`, string(b1))
	// 使用单引号安全转义嵌入 POSIX sh 字符串字面量：' -> '\''
	escaped := strings.ReplaceAll(notifyOverride, `'`, `'\''`)

	return `#!/bin/sh
set -u
self_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)

find_real_bin() {
  target="$1"
  old_ifs="$IFS"
  IFS=":"
  for d in $PATH; do
    [ -z "$d" ] && d="."
    case "$d" in
      */cmux-cli-shims|*/cmux-cli-shims/*|*/.cmuxterm/*|*/cmux.app/Contents/Resources/bin) continue ;;
    esac
    resolved=$(CDPATH= cd -- "$d" 2>/dev/null && pwd -P) || resolved=""
    [ "$resolved" = "$self_dir" ] && continue
    case "$resolved" in
      */cmux-cli-shims|*/cmux-cli-shims/*|*/.cmuxterm/*|*/cmux.app/Contents/Resources/bin) continue ;;
    esac
    cand="$d/$target"
    if [ -x "$cand" ] && [ ! -d "$cand" ]; then
      IFS="$old_ifs"
      printf '%s\n' "$cand"
      return 0
    fi
  done
  IFS="$old_ifs"
  return 1
}

real_bin=$(find_real_bin "codex") || {
  printf 'codex: command not found\n' >&2
  exit 127
}

unset CMUX_SURFACE_ID CMUX_WORKSPACE_ID CMUX_TAB_ID CMUX_PANEL_ID CMUX_SOCKET_PATH CMUX_CLAUDE_WRAPPER_SHIM CMUX_CLAUDE_WRAPPER_SHIM_ROOT CMUX_CODEX_WRAPPER_SHIM CMUX_CODEX_WRAPPER_SHIM_ROOT

if [ "${HIVETTY_HOOKS_DISABLED:-}" = "1" ] || [ "${HIVETTY_CODEX_HOOKS_DISABLED:-}" = "1" ] || [ -z "${HIVETTY_WORKSPACE_ID:-}" ] || [ -z "${HIVETTY_ADDR:-}" ]; then
  exec "$real_bin" "$@"
fi

inject=1
first_pos=""
expect_val=0
for arg in "$@"; do
  if [ "$expect_val" = "1" ]; then
    expect_val=0
    case "$arg" in
      notify=*)
        inject=0
        break
        ;;
    esac
    continue
  fi
  case "$arg" in
    --help|-h|--version|-V|-v)
      inject=0
      break
      ;;
    -c|--config)
      expect_val=1
      ;;
    --config=notify=*)
      inject=0
      break
      ;;
    -*)
      ;;
    *)
      if [ -z "$first_pos" ]; then
        first_pos="$arg"
      fi
      ;;
  esac
done

case "$first_pos" in
  login|logout|mcp|mcp-server|completion|sandbox|debug|apply|doctor|features|cloud|app|app-server|migrate-nfs-db|help)
    inject=0
    ;;
esac

if [ "$inject" = "1" ]; then
  exec "$real_bin" -c '` + escaped + `' "$@"
fi
exec "$real_bin" "$@"
`
}

func writeFileIfChanged(path string, data []byte, perm os.FileMode) error {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
		if st, serr := os.Stat(path); serr == nil && st.Mode().Perm() == perm {
			return nil
		}
		return os.Chmod(path, perm)
	}
	return atomicWriteFile(path, data, perm)
}

// PrepareRuntimeShims 在 shimDir（空则取 DefaultShimDir）幂等生成零配置运行时 shim：
// claude-hooks.json、claude 与 codex，供 PTY 前置到 PATH。
func PrepareRuntimeShims(shimDir, hookBin string) (string, error) {
	if strings.TrimSpace(shimDir) == "" {
		shimDir = DefaultShimDir()
	}
	if strings.TrimSpace(hookBin) == "" {
		hookBin = ResolveHookBinary()
	}
	settingsJSON, err := buildClaudeHooksSettingsJSON(hookBin)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		return "", err
	}
	if err := writeFileIfChanged(filepath.Join(shimDir, "claude-hooks.json"), settingsJSON, 0o644); err != nil {
		return "", err
	}
	if err := writeFileIfChanged(filepath.Join(shimDir, "claude"), []byte(claudeShimTemplate), 0o755); err != nil {
		return "", err
	}
	if err := writeFileIfChanged(filepath.Join(shimDir, "codex"), []byte(buildCodexShimScript(hookBin)), 0o755); err != nil {
		return "", err
	}
	if filepath.IsAbs(hookBin) {
		hivettyShim := "#!/bin/sh\nexec " + quoteShellArg(hookBin) + " \"$@\"\n"
		if err := writeFileIfChanged(filepath.Join(shimDir, "hivetty"), []byte(hivettyShim), 0o755); err != nil {
			return "", err
		}
	}
	return shimDir, nil
}
