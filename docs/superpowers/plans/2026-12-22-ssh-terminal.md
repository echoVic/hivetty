# SSH 终端工作区 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 Hivetty 里新建连到开发机的终端工作区，支持分屏、断线后按回车重连、daemon 重启后重新连接。

**Architecture:** 新增工作区类型 `ssh`，终端里跑的是系统 `ssh`，外面包一段本地 `/bin/sh` 脚本处理重连。engine 用独立文件负责主机列表、命令生成和生命周期；现有 Git、Diff、CWD、会话恢复逻辑遇到 `ssh` 类型一律绕开。GUI 在 `⇧⌘N` 弹窗里加第三种模式。

**Tech Stack:** Go 1.27、MyGo v1.0.0-beta.9、系统 OpenSSH。不新增依赖。

**Spec:** [docs/superpowers/specs/2026-12-22-ssh-terminal-design.md](../specs/2026-12-22-ssh-terminal-design.md)

## Global Constraints

- 只读 `~/.ssh/config`，不写；不保存密码。
- `ssh` 参数以数组传递，主机名不拼进 shell 文本；以 `-` 开头的主机或用户名拒绝。
- `Dir` 固定为本机家目录，界面不显示；`Agent` 固定为 `shell`。
- 远端 CWD 和远端 Agent 会话 ID 绝不能当成本机的用。
- daemon 侧（`engine`、`server`、`remote`、`client`）新增的中文要在 `daemontext/english.go` 补英文，再跑 `go generate ./daemontext`。GUI 的 `tr` / `trf` 文案要在 `i18n_en.go` 补英文。
- 颜色只用 `design_tokens.go` 里的 token。
- 格式化用 `"$(go env GOROOT)/bin/gofmt"`，PATH 里的 gofmt 版本不对。
- 不要用真实 HOME 启动第二个 daemon，会改写正在使用的 hooks shim；手工验证时隔离 HOME。
- 注释和提交说明沿用仓库现有风格。

## 跑测试

各任务只跑自己的测试，用 `-run` 过滤。`engine` 全量串行约 146 秒，需要全量时用下面的脚本分成 3 份并行（Task 1 创建）。`TestControlPlaneOutputInputWaitAndEvents` 对时间敏感，负载高时会误报，所以放在分片结束后单独跑。

## 文件一览

| 文件 | 职责 |
|---|---|
| `scripts/test-engine.sh`（新） | 并行跑 engine 全部测试 |
| `engine/ssh_config.go`（新） | 列出 `~/.ssh/config` 里的主机别名 |
| `engine/ssh_command.go`（新） | 校验主机和目录，生成启动命令 |
| `engine/ssh_workspace.go`（新） | 创建、恢复 SSH 工作区，本机操作的拦截 |
| `engine/workspace.go`、`state_store.go`、`control.go`、`events.go` | 接入新类型，绕开本机逻辑 |
| `server/workspaces.go`、`client/workspaces.go`、`remote/*.go` | 传递字段，拦截 Git 操作 |
| `ssh_ui.go`（新） | GUI 的 SSH 辅助函数、表单、提交 |
| `new_workspace_modal.go`、`main.go`、`terminal_workspace.go` 等 | 接入界面 |

---

### Task 1: 主机列表

**Files:**
- Create: `scripts/test-engine.sh`, `engine/ssh_config.go`
- Test: `engine/ssh_config_test.go`

**Interfaces:**
- Produces: `func SSHConfigHosts() []string`；`func sshConfigHosts(dir string) []string`（`dir` 是 `.ssh` 目录）

- [ ] **Step 1: 写分片测试脚本**

```bash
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
```

Run: `chmod +x scripts/test-engine.sh && scripts/test-engine.sh`
Expected: `engine: ok（76 + 1 个测试）`

- [ ] **Step 2: 写失败的测试**

```go
package engine

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestSSHConfigHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	mkdirAll(t, filepath.Join(dir, "conf.d"))
	writeFile(t, filepath.Join(dir, "config"), `# 注释
Host dev  build-box # 行尾注释
  HostName 10.0.0.2
host=eq
HOST "quoted name" *.corp !skip web?
Include conf.d/*.conf ~/extra
Include config
Include missing
Host dev last
`)
	writeFile(t, filepath.Join(dir, "conf.d", "a.conf"), "Host inc-a\nInclude config\n")
	writeFile(t, filepath.Join(home, "extra"), "Host inc-home\n")

	want := []string{"dev", "build-box", "eq", "quoted name", "inc-a", "inc-home", "last"}
	if got := SSHConfigHosts(); !slices.Equal(got, want) {
		t.Fatalf("SSHConfigHosts() = %q, want %q", got, want)
	}
}

func TestSSHConfigHostsWithoutConfig(t *testing.T) {
	if got := sshConfigHosts(filepath.Join(t.TempDir(), ".ssh")); len(got) != 0 {
		t.Fatalf("没有配置文件时应为空，实际 %q", got)
	}
}
```

同文件加辅助函数（已有 `writeFile`）：

```go
func mkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
```

import 里补上 `"os"`。

- [ ] **Step 3: 确认失败**

Run: `go test ./engine -run TestSSHConfigHosts`
Expected: FAIL，`undefined: SSHConfigHosts`

- [ ] **Step 4: 实现 `engine/ssh_config.go`**

```go
package engine

import (
	"os"
	"path/filepath"
	"strings"
)

// SSHConfigHosts 按出现顺序列出 ~/.ssh/config 里可以直接连接的主机别名（跳过通配和排除项）。
// 只用来给界面提供候选；连接时的其他设置由 ssh 自己读取。
func SSHConfigHosts() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return sshConfigHosts(filepath.Join(home, ".ssh"))
}

func sshConfigHosts(dir string) []string {
	var out []string
	seenHost, seenFile := map[string]bool{}, map[string]bool{}
	var visit func(path string)
	visit = func(path string) {
		path = filepath.Clean(path)
		if seenFile[path] {
			return
		}
		seenFile[path] = true
		raw, err := os.ReadFile(path)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			key, args := parseSSHConfigLine(line)
			switch strings.ToLower(key) {
			case "host":
				for _, h := range args {
					if h == "" || strings.HasPrefix(h, "!") || strings.ContainsAny(h, "*?") || seenHost[h] {
						continue
					}
					seenHost[h] = true
					out = append(out, h)
				}
			case "include":
				for _, pattern := range args {
					pattern = ExpandHomePath(pattern)
					if !filepath.IsAbs(pattern) {
						pattern = filepath.Join(dir, pattern)
					}
					files, _ := filepath.Glob(pattern)
					for _, f := range files {
						visit(f)
					}
				}
			}
		}
	}
	visit(filepath.Join(dir, "config"))
	return out
}

// parseSSHConfigLine 拆出关键字和参数，支持 Key=Value、双引号和行尾注释。
func parseSSHConfigLine(line string) (string, []string) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", nil
	}
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return line, nil
	}
	key := line[:i]
	rest := strings.TrimLeft(line[i:], " \t")
	rest = strings.TrimLeft(strings.TrimPrefix(rest, "="), " \t")
	var args []string
	for rest != "" && rest[0] != '#' {
		var arg string
		if rest[0] == '"' {
			arg, rest, _ = strings.Cut(rest[1:], `"`)
		} else if end := strings.IndexAny(rest, " \t"); end >= 0 {
			arg, rest = rest[:end], rest[end:]
		} else {
			arg, rest = rest, ""
		}
		args = append(args, arg)
		rest = strings.TrimLeft(rest, " \t")
	}
	return key, args
}
```

- [ ] **Step 5: 确认通过并提交**

Run: `go test ./engine -run TestSSHConfigHosts`
Expected: PASS

```bash
git add scripts/test-engine.sh engine/ssh_config.go engine/ssh_config_test.go
git commit -m "feat(engine): list hosts from the SSH config"
```

---

### Task 2: 启动命令

**Files:**
- Create: `engine/ssh_command.go`
- Modify: `daemontext/english.go`, `daemontext/daemontext_test.go`（`notShownText`）, `remote/web/daemon_texts.js`（生成）
- Test: `engine/ssh_command_test.go`

**Interfaces:**
- Produces: `var sshBin = "ssh"`（测试替换）；`func buildSSHCommand(host, remoteDir string) ([]string, error)`；`func quoteRemoteArg(s string) string`；`func remoteShellCommand(dir string) string`

- [ ] **Step 1: 写失败的测试**

```go
package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// useFakeSSH 把 ssh 换成一段脚本。-G 查询统一回答没有配置保活。
func useFakeSSH(t *testing.T, body string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "ssh")
	writeExecutableScript(t, bin, "#!/bin/sh\nif [ \"$1\" = -G ]; then echo 'serveraliveinterval 0'; exit 0; fi\n"+body+"\n")
	prev := sshBin
	sshBin = bin
	t.Cleanup(func() { sshBin = prev })
}

func TestParseSSHHost(t *testing.T) {
	for in, want := range map[string]sshTarget{
		"dev":              {dest: "dev"},
		" me@10.0.0.2 ":    {dest: "me@10.0.0.2"},
		"dev:2222":         {dest: "dev", port: "2222"},
		"me@dev:2222":      {dest: "me@dev", port: "2222"},
		"[fe80::1]:22":     {dest: "fe80::1", port: "22"},
		"me@[fe80::1]":     {dest: "me@fe80::1"},
		"fe80::1":          {dest: "fe80::1"},
		"a@corp.com@jump":  {dest: "a@corp.com@jump"},
	} {
		got, err := parseSSHHost(in)
		if err != nil || got != want {
			t.Errorf("parseSSHHost(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", " ", "-oProxyCommand=touch", "me@-oX", "-l@dev", "@dev", "me@", "a b", "a\nb",
		"dev:", "dev:0", "dev:65536", "dev:x", "[fe80::1", "[fe80::1]x", "[]:22",
	} {
		if got, err := parseSSHHost(in); err == nil {
			t.Errorf("parseSSHHost(%q) 应报错，实际 %+v", in, got)
		}
	}
}

func TestBuildSSHCommand(t *testing.T) {
	useFakeSSH(t, "exit 0")
	argv, err := buildSSHCommand("me@dev:2222", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{sshBin, "-t", "-o", "ServerAliveInterval=30", "-p", "2222", "--", "me@dev"}
	if got := argv[4:]; !slices.Equal(got, want) {
		t.Fatalf("ssh 参数 = %q, want %q", got, want)
	}
	argv, err = buildSSHCommand("dev", "~/work")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(argv, " "); !strings.Contains(got, "-o RemoteCommand=none") || !strings.HasPrefix(argv[len(argv)-1], "exec sh -c ") {
		t.Fatalf("带远端目录的命令异常: %q", argv)
	}
	if _, err := buildSSHCommand("dev", "a\nb"); err == nil {
		t.Fatal("含控制字符的目录应报错")
	}
}

func TestRemoteShellCommandEntersDirWithoutInjection(t *testing.T) {
	home := t.TempDir()
	home, _ = filepath.EvalSymlinks(home)
	login := filepath.Join(home, "login")
	writeExecutableScript(t, login, "#!/bin/sh\npwd\n")
	weird := `a b'c"d\e$(touch pwned);` + "`touch pwned`"
	mkdirAll(t, filepath.Join(home, weird))

	for _, sh := range []string{"sh", "bash", "zsh", "tcsh", "fish"} {
		bin, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		for dir, want := range map[string]string{
			"~":                         home,
			"~/" + weird:                filepath.Join(home, weird),
			filepath.Join(home, weird):  filepath.Join(home, weird),
			"~/nope":                    home,
			`~/x\'; touch pwned; '`:     home,
		} {
			cmd := exec.Command(bin, "-c", remoteShellCommand(dir))
			cmd.Dir = home
			cmd.Env = append(os.Environ(), "HOME="+home, "SHELL="+login)
			out, err := cmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Errorf("%s 进入 %q: %q, %v; want %q", sh, dir, out, err, want)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(home, "pwned")); err == nil {
		t.Fatal("目录里的内容被当成命令执行了")
	}
}

func TestSSHWrapperReconnectsOnlyAfter255(t *testing.T) {
	count := filepath.Join(t.TempDir(), "n")
	t.Setenv("COUNT_FILE", count)
	useFakeSSH(t, `echo x >> "$COUNT_FILE"
[ "$(wc -l < "$COUNT_FILE")" -lt 3 ] && exit 255
exit 7`)
	argv, err := buildSSHCommand("dev", "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("\n\n")
	out, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Fatalf("退出码 = %d, want 7；输出 %q", code, out)
	}
	if n := strings.Count(string(out), "按回车重连"); n != 2 {
		t.Fatalf("应提示重连 2 次，实际 %d：%q", n, out)
	}
}
```

- [ ] **Step 2: 确认失败**

Run: `go test ./engine -run 'TestParseSSHHost|TestBuildSSHCommand|TestRemoteShellCommand|TestSSHWrapper'`
Expected: FAIL，`undefined: sshBin`

- [ ] **Step 3: 实现 `engine/ssh_command.go`**

> 注：实现时把保活探测（`sshLacksKeepAlive`）挪进了包装脚本，因为放在 Go 里会拖慢 daemon 的启动。下面的代码是最初的草稿，以 `engine/ssh_command.go` 和 `docs/superpowers/specs/2026-12-22-ssh-terminal-design.md` 为准，它们才是最新的。

```go
package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// sshBin 是系统的 ssh；测试里换成假的。
var sshBin = "ssh"

type sshTarget struct {
	dest string // host 或 user@host
	port string // 空表示由 ssh 配置决定
}

// parseSSHHost 解析用户填的主机：host、user@host、host:port、user@host:port、[IPv6]:port。
func parseSSHHost(raw string) (sshTarget, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sshTarget{}, errors.New("请填写 SSH 主机")
	}
	invalid := fmt.Errorf("SSH 主机 %q 无效", raw)
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return sshTarget{}, invalid
	}
	user, host, port, hasPort := "", raw, "", false
	if i := strings.LastIndex(raw, "@"); i >= 0 {
		user, host = raw[:i], raw[i+1:]
		if user == "" || user[0] == '-' {
			return sshTarget{}, invalid
		}
	}
	if strings.HasPrefix(host, "[") {
		inner, rest, ok := strings.Cut(host[1:], "]")
		if !ok || (rest != "" && rest[0] != ':') {
			return sshTarget{}, invalid
		}
		host = inner
		if rest != "" {
			port, hasPort = rest[1:], true
		}
	} else if strings.Count(host, ":") == 1 {
		host, port, hasPort = strings.Cut(host, ":")
	}
	if host == "" || host[0] == '-' {
		return sshTarget{}, invalid
	}
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return sshTarget{}, invalid
		}
		port = strconv.Itoa(n)
	}
	if user != "" {
		host = user + "@" + host
	}
	return sshTarget{dest: host, port: port}, nil
}

// buildSSHCommand 返回 SSH 终端的启动命令：本地 sh 脚本包着 ssh，断线后等回车重连。
func buildSSHCommand(host, remoteDir string) ([]string, error) {
	target, err := parseSSHHost(host)
	if err != nil {
		return nil, err
	}
	remoteDir = strings.TrimSpace(remoteDir)
	if strings.ContainsFunc(remoteDir, unicode.IsControl) {
		return nil, fmt.Errorf("远端目录 %q 不能包含控制字符", remoteDir)
	}
	dest := []string{"--", target.dest}
	if target.port != "" {
		dest = append([]string{"-p", target.port}, dest...)
	}
	argv := []string{"/bin/sh", "-c", sshWrapperScript(), "hivetty-ssh", sshBin, "-t"}
	if sshLacksKeepAlive(dest) {
		argv = append(argv, "-o", "ServerAliveInterval=30")
	}
	if remoteDir != "" {
		argv = append(argv, "-o", "RemoteCommand=none")
	}
	argv = append(argv, dest...)
	if remoteDir != "" {
		argv = append(argv, remoteShellCommand(remoteDir))
	}
	return argv, nil
}

// sshLacksKeepAlive 判断用户的配置对这台主机有没有开保活；查不出来就当作有，不去覆盖。
func sshLacksKeepAlive(dest []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshBin, append([]string{"-G"}, dest...)...)
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "serveraliveinterval 0" {
			return true
		}
	}
	return false
}

// quoteRemoteArg 给远端登录 shell 加引号。fish 的单引号里反斜杠有特殊含义，
// 所以单引号和反斜杠都挪到双引号里，sh、zsh、fish、tcsh 读出来一致。
func quoteRemoteArg(s string) string {
	return "'" + strings.NewReplacer(`'`, `'"'"'`, `\`, `'"\\"'`).Replace(s) + "'"
}

// 这段脚本里不能有单引号和反斜杠。
const remoteDirScript = `d=$1; case $d in "~") d=$HOME ;; "~/"*) d=$HOME/${d#"~/"} ;; esac; CDPATH= cd -- "$d" 2>/dev/null || echo "$2" >&2; exec "${SHELL:-/bin/sh}" -l`

// remoteShellCommand 是在远端执行的命令：进入目录（进不去就提示并留在家目录），再启动登录 shell。
func remoteShellCommand(dir string) string {
	note := "[SSH 进不去远端目录，已留在家目录]"
	if englishUI() {
		note = "[SSH could not enter the remote folder; staying in the home folder]"
	}
	return "exec sh -c " + quoteRemoteArg(remoteDirScript) + " hivetty " + quoteRemoteArg(dir) + " " + quoteRemoteArg(note)
}

func sshWrapperScript() string {
	note := "[SSH 连接已断开，按回车重连，Ctrl-C 结束]"
	if englishUI() {
		note = "[SSH disconnected. Press Enter to reconnect, Ctrl-C to quit]"
	}
	return strings.Replace(sshWrapperTemplate, "{{note}}", note, 1)
}

// ssh 自己出错（连不上、断线）时退出码是 255，其余是远端 shell 的退出码。
const sshWrapperTemplate = `trap ':' INT
while :; do
  "$@"
  ec=$?
  [ "$ec" -eq 255 ] || exit "$ec"
  stty sane 2>/dev/null
  printf '\033[?9;1000;1002;1003;1004;1005;1006;1015;1016;1049;2004l\033[=0;1u\033[>4;0m\033[?25h\r\n\033[2m{{note}}\033[0m\r\n'
  trap - INT
  IFS= read -r _ || exit 255
  trap ':' INT
done`
```

- [ ] **Step 4: 补翻译**

`daemontext/daemontext_test.go` 的 `notShownText` 前缀列表末尾加 `"[SSH "`（这两句按界面语言直接写进终端）。

`daemontext/english.go` 在「未知工作区类型」一行后加：

```go
	"请填写 SSH 主机":           "Enter an SSH host",
	"SSH 主机 %q 无效":         "Invalid SSH host %q",
	"远端目录 %q 不能包含控制字符": "The remote folder %q can't contain control characters",
```

- [ ] **Step 5: 确认通过并提交**

```bash
"$(go env GOROOT)/bin/gofmt" -w engine daemontext && go generate ./daemontext
go test ./daemontext & go test ./engine -run 'SSH|TestRemoteShellCommand' & wait
git add engine/ssh_command.go engine/ssh_command_test.go daemontext remote/web/daemon_texts.js
git commit -m "feat(engine): build the SSH terminal command"
```

Expected: 两个包都 `ok`

---

### Task 3: engine 生命周期与路径隔离

**Files:**
- Create: `engine/ssh_workspace.go`
- Modify: `engine/workspace.go`, `engine/state_store.go`, `engine/control.go`, `engine/events.go`, `daemontext/english.go`, `remote/web/daemon_texts.js`（生成）
- Test: `engine/ssh_workspace_test.go`

**Interfaces:**
- Consumes: `buildSSHCommand`, `useFakeSSH`（测试）, `mkdirAll`（测试）
- Produces: `WorkspaceKindSSH = "ssh"`；`Workspace`、`WorkspaceInfo`、`CreateWorkspaceRequest`、`PersistedWorkspace` 的 `SSHHost`、`RemoteDir string`；`var ErrSSHUnsupported error`；`func (s *Workspace) RequireLocal() error`

- [ ] **Step 1: 写失败的测试**

```go
package engine

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newSSHTestManager 的假 ssh 上报一个本机真实存在的 git 目录和一个 Claude 会话 ID，然后变成交互 shell。
func newSSHTestManager(t *testing.T) (*WorkspaceManager, string) {
	t.Helper()
	repo := newGitRepoForSessions(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FAKE_REMOTE_DIR", repo)
	useFakeSSH(t, `printf '\033]7;file://localhost%s\007' "$FAKE_REMOTE_DIR"
echo "claude --resume 9c3a7d1e-4422-4a9b-8e1f-001122334455"
echo "ARGS=$*"
exec /bin/sh`)
	return newWorkspaceTestManager(t, repo), repo
}

func createSSH(t *testing.T, m *WorkspaceManager) *Workspace {
	t.Helper()
	w, err := m.Create(CreateWorkspaceRequest{Agent: "shell", Kind: WorkspaceKindSSH, SSHHost: "me@dev", RemoteDir: "~/work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, w.PTY())
	return w
}

func waitForSSH(t *testing.T, ps interface{ Scrollback() []byte }) {
	t.Helper()
	waitFor(t, 5*time.Second, "假 ssh 启动", func() bool { return strings.Contains(string(ps.Scrollback()), "ARGS=") })
}

func TestSSHWorkspaceIgnoresRemotePathsAndSessions(t *testing.T) {
	m, repo := newSSHTestManager(t)
	w := createSSH(t, m)
	waitFor(t, 5*time.Second, "收到远端 CWD", func() bool { return w.PTY().Cwd() == repo })

	info := w.Info()
	if info.Name != "me@dev" || info.SSHHost != "me@dev" || info.RemoteDir != "~/work" || info.Agent != "shell" {
		t.Fatalf("字段异常: %+v", info)
	}
	if info.Cwd == repo || info.Terminals[0].Cwd == repo || info.Branch != "" || len(info.DirEntries) != 0 || len(info.Ports) != 0 {
		t.Fatalf("远端路径被当成了本机的: %+v", info)
	}
	if st := m.snapshotState().Workspaces[0]; st.AgentSessionID != "" || st.Cwd == repo || st.Terminals[0].Dir == repo || st.Terminals[0].AgentSessionID != "" {
		t.Fatalf("持久化了远端路径或会话: %+v", st)
	}
	if _, err := m.Diff(w.ID); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("Diff 应拒绝，实际 %v", err)
	}
	if err := m.Input(w.ID, "", InputRequest{Images: []string{"/tmp/a.png"}}); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("图片应拒绝，实际 %v", err)
	}
	if _, err := w.PTY().Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	<-w.PTY().Done()
	waitFor(t, 5*time.Second, "退出处理完", func() bool { return w.Info().AgentState == AgentStateExited })
	if sid := w.Info().AgentSessionID; sid != "" {
		t.Fatalf("退出时记下了远端会话 %q", sid)
	}
}

func TestSSHWorkspaceTerminalsAndRestart(t *testing.T) {
	m, repo := newSSHTestManager(t)
	w := createSSH(t, m)
	aux, err := m.AddTerminalSplit(w.ID, "shell", "", "", "right", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, aux.PTY)
	if _, err := m.AddTerminalSplit(w.ID, "shell", "", repo, "", nil); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("指定本机目录应拒绝，实际 %v", err)
	}
	if _, err := m.AddTerminalSplit(w.ID, "shell", "", "", "", []string{"ls"}); !errors.Is(err, ErrSSHUnsupported) {
		t.Fatalf("自定义命令应拒绝，实际 %v", err)
	}
	if _, err := m.RestartWithOptions(w.ID, RestartOptions{Resume: true}); err != nil {
		t.Fatal(err)
	}
	waitForSSH(t, w.PTY())
	if info := w.Info(); info.Resumed || info.AgentSessionID != "" {
		t.Fatalf("SSH 工作区不应续接本机会话: %+v", info)
	}
	if err := m.Archive(w.ID); err != nil {
		t.Fatal(err)
	}
}

func TestSSHWorkspaceRejectsLocalOptions(t *testing.T) {
	m, repo := newSSHTestManager(t)
	for _, req := range []CreateWorkspaceRequest{
		{SSHHost: ""}, {SSHHost: "-oX"}, {SSHHost: "dev", Agent: "claude"}, {SSHHost: "dev", Dir: repo},
		{SSHHost: "dev", Branch: "b"}, {SSHHost: "dev", BaseBranch: "b"}, {SSHHost: "dev", Prompt: "p"},
		{SSHHost: "dev", PromptImages: []string{"a"}}, {SSHHost: "dev", ResumeSessionID: "s"},
	} {
		req.Kind = WorkspaceKindSSH
		if _, err := m.Create(req); err == nil {
			t.Errorf("应拒绝 %+v", req)
		}
	}
	if len(m.List()) != 0 {
		t.Fatal("被拒绝的请求不应留下工作区")
	}
}

func TestSSHWorkspaceColdRestore(t *testing.T) {
	m, repo := newSSHTestManager(t)
	state := filepath.Join(t.TempDir(), "state.json")
	m.SetStatePath(state)
	w := createSSH(t, m)
	aux, err := m.AddTerminalSplit(w.ID, "shell", "第二个", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SaveState(); err != nil {
		t.Fatal(err)
	}

	next := newWorkspaceTestManager(t, repo)
	next.SetStatePath(state)
	if n, err := next.Restore(); err != nil || n != 1 {
		t.Fatalf("Restore = %d, %v", n, err)
	}
	got, err := next.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != WorkspaceKindSSH || got.SSHHost != "me@dev" || got.RemoteDir != "~/work" {
		t.Fatalf("恢复的字段异常: %+v", got.Info())
	}
	term, err := got.Terminal(aux.ID)
	if err != nil || term.Title != "第二个" {
		t.Fatalf("辅助终端没恢复: %+v, %v", term, err)
	}
	waitForSSH(t, got.PTY())
	waitForSSH(t, term.PTY)
}

func TestSSHWorkspaceHandoffKeepsConnection(t *testing.T) {
	m, repo := newSSHTestManager(t)
	w := createSSH(t, m)
	pid := w.PTY().Pid()
	h, err := m.PrepareHandoff()
	if err != nil {
		t.Fatal(err)
	}
	next := newWorkspaceTestManager(t, repo)
	restored, adopted, err := next.RestoreHandoff(crossExec(t, h))
	if err != nil || restored != 1 || adopted != 1 {
		t.Fatalf("RestoreHandoff = %d, %d, %v", restored, adopted, err)
	}
	got, err := next.Get(w.ID)
	if err != nil || got.Kind != WorkspaceKindSSH || got.PTY().Pid() != pid {
		t.Fatalf("升级后 ssh 进程被换掉了: %v", err)
	}
}
```

- [ ] **Step 2: 确认失败**

Run: `go test ./engine -run TestSSHWorkspace`
Expected: FAIL，`undefined: WorkspaceKindSSH`

- [ ] **Step 3: 加字段**

`engine/workspace.go`，常量块加：

```go
	WorkspaceKindSSH      = "ssh"      // 终端里跑 ssh，内容都在远端，不涉及本机目录
```

`WorkspaceInfo`（`Terminals` 前）、`Workspace`（`Agent` 后）、`CreateWorkspaceRequest`（`ResumeAgent` 后）各加：

```go
	SSHHost   string // 仅 ssh 工作区：用户填的主机
	RemoteDir string // 仅 ssh 工作区：远端目录，可空
```

`engine/state_store.go` 的 `PersistedWorkspace`（`Agent` 后）加：

```go
	SSHHost        string              `json:"ssh_host,omitempty"`
	RemoteDir      string              `json:"remote_dir,omitempty"`
```

- [ ] **Step 4: 实现 `engine/ssh_workspace.go`**

```go
package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/echoVic/hivetty/engine/pty"
)

// ErrSSHUnsupported 表示这个操作需要本机目录，SSH 工作区没有。
var ErrSSHUnsupported = errors.New("SSH 工作区不支持此操作")

// RequireLocal 在操作需要本机目录、而这是 SSH 工作区时返回 ErrSSHUnsupported。
func (s *Workspace) RequireLocal() error {
	if s.Kind == WorkspaceKindSSH {
		return ErrSSHUnsupported
	}
	return nil
}

func (m *WorkspaceManager) createSSH(req CreateWorkspaceRequest) (*Workspace, error) {
	if (req.Agent != "" && req.Agent != "shell") || req.Dir != "" || req.Branch != "" || req.BaseBranch != "" ||
		req.Prompt != "" || len(req.PromptImages) > 0 || req.ResumeSessionID != "" || req.ResumeAgent != "" {
		return nil, errors.New("SSH 工作区只接受主机、远端目录和名称")
	}
	host, remoteDir := strings.TrimSpace(req.SSHHost), strings.TrimSpace(req.RemoteDir)
	argv, err := buildSSHCommand(host, remoteDir)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	id := NewTaskID("ws")
	ps, err := pty.Spawn(home, m.workspaceEnv(nil, id, MainTerminalID, 1), defaultCols, defaultRows, argv)
	if err != nil {
		return nil, fmt.Errorf("启动终端: %w", err)
	}
	name := strings.TrimSpace(req.Name)
	custom := name != ""
	if !custom {
		name = host
	}
	now := time.Now()
	// orch 留空：分支状态等 Git 查询都会因此跳过。
	w := &Workspace{
		ID: id, Name: name, Kind: WorkspaceKindSSH, Dir: home, Agent: "shell", SSHHost: host, RemoteDir: remoteDir,
		CreatedAt: now, customName: custom, Epoch: 1, ReviewState: ReviewNone, argv: argv,
		terminals: []*WorkspaceTerminal{{
			ID: MainTerminalID, Role: "agent", Title: "shell", InitialDir: home, PTY: ps,
			lastState: AgentStateIdle, CreatedAt: now,
		}},
	}
	m.mu.Lock()
	m.workspaces[id] = w
	m.mu.Unlock()
	m.watchTerminalExit(w, w.main())
	m.ensureWatcher()
	m.saveStateBestEffort()
	m.PublishEvent(Event{
		Type: EventWorkspaceCreated, WorkspaceID: id, TerminalID: MainTerminalID, State: AgentStateIdle, At: now,
		Data: map[string]any{"name": name, "agent": w.Agent, "kind": w.Kind, "dir": w.Dir},
	})
	return w, nil
}

// restoreSSH 重建一个 SSH 工作区：升级交接里有的终端接回原进程，其余的重新连接。
func (m *WorkspaceManager) restoreSSH(pw PersistedWorkspace, adopt *adoption) bool {
	argv, err := buildSSHCommand(pw.SSHHost, pw.RemoteDir)
	if err != nil {
		log.Printf("hivettyd: 恢复 SSH 工作区 %s 失败: %v", pw.ID, err)
		return false
	}
	w := &Workspace{
		ID: pw.ID, Name: pw.Name, Kind: WorkspaceKindSSH, Dir: pw.Dir, Agent: "shell",
		SSHHost: pw.SSHHost, RemoteDir: pw.RemoteDir, CreatedAt: pw.CreatedAt,
		customName: pw.CustomName, statusText: pw.StatusText, Epoch: max(pw.Epoch, 1), ReviewState: ReviewNone, argv: argv,
	}
	mainPT := PersistedTerminal{ID: MainTerminalID, Title: "shell", CreatedAt: pw.CreatedAt}
	var rest []PersistedTerminal
	for _, pt := range pw.Terminals {
		if pt.ID == MainTerminalID {
			mainPT = pt
		} else if pt.ID != "" {
			rest = append(rest, pt)
		}
	}
	mainPT.Role = "agent"
	for i, pt := range append([]PersistedTerminal{mainPT}, rest...) {
		ps, ht, err := adopt.sessionFor(pw.ID, pt.ID, func() (*pty.Session, error) {
			return pty.Spawn(pw.Dir, m.workspaceEnv(nil, pw.ID, pt.ID, w.Epoch), defaultCols, defaultRows, argv)
		})
		if err != nil {
			log.Printf("hivettyd: 恢复终端 %s/%s 失败: %v", pw.ID, pt.ID, err)
			if i == 0 {
				return false
			}
			continue
		}
		role := pt.Role
		if role != "agent" {
			role = "shell"
		}
		term := &WorkspaceTerminal{
			ID: pt.ID, Role: role, Title: pt.Title, InitialDir: pw.Dir, PTY: ps,
			lastState: AgentStateIdle, CreatedAt: pt.CreatedAt,
		}
		ht.applyTo(term)
		w.terminals = append(w.terminals, term)
	}
	adopt.applyWorkspace(w)
	m.mu.Lock()
	m.workspaces[w.ID] = w
	m.mu.Unlock()
	for _, t := range w.terminals {
		m.watchTerminalExit(w, t)
	}
	return true
}
```

- [ ] **Step 5: 接入现有代码**

`engine/workspace.go`：

1. `Create` 函数体第一行：

```go
	if req.Kind == WorkspaceKindSSH {
		return m.createSSH(req)
	}
```

2. `Info`：`tCwd := t.PTY.Cwd()` 换成：

```go
		tCwd := ""
		if s.Kind != WorkspaceKindSSH { // 远端路径不能当本机的用
			tCwd = t.PTY.Cwd()
		}
```

3. `Info`：`hasAlive := false` 之后的 `for i, ti := range termInfos {` 循环体开头加：

```go
		if s.Kind == WorkspaceKindSSH {
			break
		}
```

4. `Info`：刷新端口的条件 `} else if !s.portsRefreshing && (` 改为 `} else if s.Kind != WorkspaceKindSSH && !s.portsRefreshing && (`。
5. `Info`：`WorkspaceInfo{` 字面量里 `Agent: s.Agent,` 后加 `SSHHost: s.SSHHost, RemoteDir: s.RemoteDir,`。
6. `AddTerminalSplit`：角色校验之后加：

```go
	if s.Kind == WorkspaceKindSSH {
		if strings.TrimSpace(dir) != "" || len(cmd) > 0 {
			return nil, ErrSSHUnsupported
		}
		cmd = append([]string(nil), s.argv...)
	}
```

7. `Diff` 和 `Merge`：取到 `s` 之后加：

```go
	if err := s.RequireLocal(); err != nil {
		return DiffResult{}, err // Merge 里是 return "", err
	}
```

`engine/state_store.go`：

8. `snapshotState` 的 `PersistedWorkspace` 字面量加 `SSHHost: s.SSHHost,` 和 `RemoteDir: s.RemoteDir,`；其中读 `t.PTY.Cwd()` 和 `ExtractAgentSessionID` 的两个条件分别改为 `if t.PTY != nil && s.Kind != WorkspaceKindSSH {` 和 `if sid == "" && t.PTY != nil && s.Kind != WorkspaceKindSSH {`。
9. `restoreState` 的 `if dup { continue }` 之后加：

```go
		if pw.Kind == WorkspaceKindSSH {
			if m.restoreSSH(pw, adopt) {
				restored++
			}
			continue
		}
```

`engine/control.go`：

10. `Input` 取到 `s` 之后加：

```go
	if len(req.Images) > 0 { // 图片是本机路径，远端读不到
		if err := s.RequireLocal(); err != nil {
			return err
		}
	}
```

11. `RestartWithOptions` 取到 `s` 之后加：

```go
	if s.Kind == WorkspaceKindSSH {
		opts = RestartOptions{} // 会话在远端，不能在本机续接
	}
```

`engine/events.go`：

12. `watchTerminalExit` 里的 `ag, sid := ExtractAgentSessionID(scroll)` 换成：

```go
		var ag, sid string
		if w.Kind != WorkspaceKindSSH {
			ag, sid = ExtractAgentSessionID(scroll)
		}
```

`daemontext/english.go` 加：

```go
	"SSH 工作区不支持此操作":         "SSH workspaces don't support this",
	"SSH 工作区只接受主机、远端目录和名称": "An SSH workspace only takes a host, a remote folder and a name",
```

- [ ] **Step 6: 确认通过并提交**

```bash
"$(go env GOROOT)/bin/gofmt" -w engine daemontext && go generate ./daemontext && go vet ./engine
go test ./engine -run TestSSH && scripts/test-engine.sh && go test ./daemontext
git add engine daemontext remote/web/daemon_texts.js
git commit -m "feat(engine): add SSH workspaces"
```

Expected: 全部通过

---

### Task 4: 接口与手机端

**Files:**
- Modify: `server/workspaces.go`, `client/workspaces.go`, `remote/git.go`, `remote/engine_backend.go`
- Test: `server/ssh_workspace_test.go`（新）, `remote/ssh_workspace_test.go`（新）

**Interfaces:**
- Consumes: Task 3 的字段与 `RequireLocal`
- Produces: `client.Workspace` 与 `client.CreateWorkspaceRequest` 的 `SSHHost`（`ssh_host`）、`RemoteDir`（`remote_dir`）

- [ ] **Step 1: 写失败的测试**

server 是外部包，换不了 `engine.sshBin`，因此把假的 `ssh` 放进 PATH。

```go
package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/echoVic/hivetty/engine"
)

func TestSSHWorkspaceOverHTTP(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n[ \"$1\" = -G ] && exit 0\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	orch, err := engine.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wm := engine.NewWorkspaceManager(orch, []engine.Agent{{Name: "shell", Bin: "/bin/sh"}})
	t.Cleanup(wm.CloseAll)
	mux := http.NewServeMux()
	AddWorkspaceRoutes(mux, wm)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cli := client.New(strings.TrimPrefix(srv.URL, "http://"))
	ws, err := cli.CreateWorkspace(client.CreateWorkspaceRequest{Agent: "shell", Kind: "ssh", SSHHost: "me@dev", RemoteDir: "~/w"})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Kind != "ssh" || ws.SSHHost != "me@dev" || ws.RemoteDir != "~/w" {
		t.Fatalf("返回的工作区异常: %+v", ws)
	}
	base := srv.URL + "/api/v1/workspaces/" + ws.ID
	for _, c := range []struct{ method, path string }{
		{"GET", "/diff"}, {"POST", "/diff/revert-hunk"}, {"POST", "/git/commit"}, {"GET", "/git/pr"}, {"POST", "/git/pr"}, {"POST", "/merge"},
	} {
		req, _ := http.NewRequest(c.method, base+c.path, strings.NewReader("{}"))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusConflict {
			t.Errorf("%s %s = %d, want 409", c.method, c.path, res.StatusCode)
		}
	}
}
```

`remote/ssh_workspace_test.go`：

```go
package remote

import (
	"context"
	"testing"

	"github.com/echoVic/hivetty/engine"
)

func TestSSHWorkspaceHasNoGitOnPhone(t *testing.T) {
	// Dir 指向一个真实仓库（当前包所在的仓库），仍然不能当作它的 Git。
	ws := &engine.Workspace{Kind: engine.WorkspaceKindSSH, Dir: ".", SSHHost: "dev"}
	if got := inspectGitTarget(context.Background(), ws); got != nil {
		t.Fatalf("SSH 工作区不应有 Git: %+v", got)
	}
	if got := summaryRepo(engine.WorkspaceInfo{Kind: engine.WorkspaceKindSSH, Dir: "/Users/me", SSHHost: "me@dev"}); got != "SSH · me@dev" {
		t.Fatalf("summaryRepo = %q", got)
	}
}
```

- [ ] **Step 2: 确认失败**

Run: `go test ./server ./remote -run TestSSHWorkspace`
Expected: 编译失败，`unknown field SSHHost`、`undefined: summaryRepo`

- [ ] **Step 3: 实现**

`server/workspaces.go` 的 `WorkspaceJSON` 与 `client/workspaces.go` 的 `Workspace` 都加：

```go
	SSHHost        string                 `json:"ssh_host,omitempty"`
	RemoteDir      string                 `json:"remote_dir,omitempty"`
```

`ToWorkspaceJSON` 的字面量加 `SSHHost: info.SSHHost, RemoteDir: info.RemoteDir,`。

创建接口的 body 结构与 `client.CreateWorkspaceRequest` 都加：

```go
	SSHHost         string `json:"ssh_host,omitempty"`
	RemoteDir       string `json:"remote_dir,omitempty"`
```

调用 `wm.Create` 时加 `SSHHost: body.SSHHost, RemoteDir: body.RemoteDir,`。

`server/workspaces.go` 里 `AddWorkspaceRoutes` 的 `workspace` 闭包之后加：

```go
	// localWorkspace 与 workspace 相同，但拒绝没有本机目录的 SSH 工作区。
	localWorkspace := func(w http.ResponseWriter, r *http.Request) (*engine.Workspace, bool) {
		ws, ok := workspace(w, r)
		if !ok {
			return nil, false
		}
		if err := ws.RequireLocal(); err != nil {
			writeErr(w, http.StatusConflict, err)
			return nil, false
		}
		return ws, true
	}
```

`GET /diff`、`POST /merge`、`POST /diff/revert-hunk`、`POST /git/commit`、`GET /git/pr`、`POST /git/pr` 这 6 个处理函数里的 `workspace(w, r)` 改为 `localWorkspace(w, r)`。

`remote/git.go` 的 `inspectGitTarget` 开头加：

```go
	if ws.RequireLocal() != nil {
		return nil
	}
```

`remote/engine_backend.go`：`summarize` 里删掉计算 `repo` 的 4 行，`Repo: filepath.Base(repo)` 改为 `Repo: summaryRepo(info)`，并加：

```go
// summaryRepo 是手机上显示的仓库名；SSH 工作区显示主机。
func summaryRepo(info engine.WorkspaceInfo) string {
	if info.Kind == engine.WorkspaceKindSSH {
		return "SSH · " + info.SSHHost
	}
	if info.RepoRoot != "" {
		return filepath.Base(info.RepoRoot)
	}
	return filepath.Base(info.Dir)
}
```

`Diff` 在 `b.get(wid)` 之后加，让手机看到空的 Diff 页而不是报错：

```go
	if ws.RequireLocal() != nil {
		return DiffView{Files: []DiffFileView{}}, nil
	}
```

- [ ] **Step 4: 确认通过并提交**

```bash
"$(go env GOROOT)/bin/gofmt" -w server client remote
go vet ./server ./client ./remote
go test ./server ./client ./remote ./daemontext
git add server client remote
git commit -m "feat(server): expose SSH workspaces and refuse local Git actions on them"
```

---

### Task 5: GUI 路径隔离与展示

**Files:**
- Create: `ssh_ui.go`
- Modify: `main.go`, `terminal_workspace.go`, `panel_tabs.go`, `palette_and_notify.go`, `sidebar_and_theme.go`, `session_restore.go`, `layout_state.go`, `agent_settings.go`, `i18n_en.go`
- Test: `ssh_ui_test.go`

**Interfaces:**
- Consumes: `client.Workspace.SSHHost/RemoteDir`
- Produces: `func isSSHWorkspace(s *client.Workspace) bool`；`func sshWorkspaceLabel(s *client.Workspace) string`；`func (a *app) refuseSSH(wid, message string) bool`

- [ ] **Step 1: 写失败的测试**

```go
package main

import (
	"strings"
	"testing"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func newSSHTestWorkbench() *app {
	a := newTestWorkbench()
	a.workspaces = append(a.workspaces, client.Workspace{
		ID: "s-ssh", Name: "box", Kind: "ssh", Dir: "/tmp/demo-repo", Cwd: "/tmp/demo-repo", Agent: "shell", Alive: true,
		SSHHost: "me@dev", RemoteDir: "~/work",
		Terminals: []client.WorkspaceTerminal{{ID: "agent", Role: "agent", Title: "shell", Cwd: "/tmp/demo-repo", Alive: true}},
	})
	a.selID = "s-ssh"
	return a
}

func TestSSHWorkspaceHasNoLocalDir(t *testing.T) {
	a := newSSHTestWorkbench()
	s := a.findWorkspace("s-ssh")
	if d := liveWorkspaceDir(s); d != "" {
		t.Errorf("liveWorkspaceDir = %q", d)
	}
	if d := a.paneLiveDir(s, ""); d != "" {
		t.Errorf("paneLiveDir = %q", d)
	}
	if key, label := workspaceRepoGroup(s); key != "ssh:me@dev" || label != "SSH · me@dev" {
		t.Errorf("分组 = %q %q", key, label)
	}
	a.openDiffTab("s-ssh")
	a.openDiffTabInPane("s-ssh", "")
	if a.panelTab("s-ssh", diffPanelTabID) != nil {
		t.Error("SSH 工作区不应打开 Diff")
	}
	snap := a.captureSessionSnapshots()
	if got := snap[len(snap)-1]; got.SSHHost != "me@dev" || got.RemoteDir != "~/work" || got.Kind != "ssh" {
		t.Errorf("会话快照异常: %+v", got)
	}
}

func TestSSHWorkspaceSidebarShowsHost(t *testing.T) {
	a := newSSHTestWorkbench()
	attachFakeTerm(t, a, "s-ssh", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1240, 760)
	if !tt.HasText("SSH · me@dev · ~/work") {
		t.Fatalf("侧栏没有显示主机: %q", tt.Texts())
	}
}

func TestSSHWorkspaceRefusesLocalFilePaste(t *testing.T) {
	files, err := transfer.FileData("/tmp/a.png")
	if err != nil {
		t.Fatal(err)
	}
	png := transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, []byte("PNG"))))
	text := transfer.New(transfer.NewItem(transfer.Bytes(transfer.Text, []byte("hi"))))
	if !pasteNeedsLocalFile(files) || !pasteNeedsLocalFile(png) || pasteNeedsLocalFile(text) {
		t.Fatal("只应拦下文件和纯图片")
	}
}

func TestMatchRestoredSSHWorkspacesByHost(t *testing.T) {
	saved := []persistedSessionWorkspace{
		{ID: "old-a", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "a"},
		{ID: "old-b", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "b"},
	}
	live := []client.Workspace{
		{ID: "new-b", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "b"},
		{ID: "new-a", Name: "x", Kind: "ssh", Dir: "/h", SSHHost: "a"},
	}
	got := matchRestoredWorkspaceIDs(saved, live)
	if got["old-a"] != "new-a" || got["old-b"] != "new-b" {
		t.Fatalf("匹配错了主机: %v", got)
	}
}

func TestAgentInstallTargetSkipsSSH(t *testing.T) {
	a := newSSHTestWorkbench()
	if a.agentInstallWorkspace() != nil {
		t.Fatal("安装命令不能发到远端")
	}
	a.selID = "s-1"
	if ws := a.agentInstallWorkspace(); ws == nil || !strings.EqualFold(ws.ID, "s-1") {
		t.Fatalf("本地工作区应可用: %+v", ws)
	}
}
```

- [ ] **Step 2: 确认失败**

Run: `go test . -run 'SSH'`
Expected: 编译失败，`undefined: pasteNeedsLocalFile`

- [ ] **Step 3: 实现 `ssh_ui.go`**

```go
package main

import (
	"bytes"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/transfer"
)

func isSSHWorkspace(s *client.Workspace) bool { return s != nil && s.Kind == "ssh" }

// sshWorkspaceLabel 是侧栏等处显示的位置：主机，加上远端目录（如果填了）。
func sshWorkspaceLabel(s *client.Workspace) string {
	label := "SSH · " + s.SSHHost
	if s.RemoteDir != "" {
		label += " · " + s.RemoteDir
	}
	return label
}

// refuseSSH 在 wid 是 SSH 工作区时弹出提示并返回 true。
func (a *app) refuseSSH(wid, message string) bool {
	if !isSSHWorkspace(a.findWorkspace(wid)) {
		return false
	}
	a.notify(message)
	return true
}

// pasteNeedsLocalFile 判断这次粘贴会不会插入本机文件路径（规则与 handleTerminalPaste 一致）。
func pasteNeedsLocalFile(d transfer.Data) bool {
	if files, err := d.Files(); err == nil && len(files) > 0 {
		return true
	}
	if text, err := d.Read(transfer.Text); err == nil && len(bytes.TrimSpace(text)) > 0 {
		return false
	}
	png, err := d.Read(transfer.PNG)
	return err == nil && len(png) > 0
}

// agentInstallWorkspace 是承载 Agent 安装、升级命令的工作区。命令针对这台 Mac，
// 所以选中 SSH 工作区时返回 nil，由调用方新建本地工作区。
func (a *app) agentInstallWorkspace() *client.Workspace {
	if s := a.selWorkspace(); !isSSHWorkspace(s) {
		return s
	}
	return nil
}
```

- [ ] **Step 4: 接入现有代码**

1. `main.go` `liveWorkspaceDir`：`if s == nil {` 改为 `if s == nil || isSSHWorkspace(s) {`。
2. `terminal_workspace.go` `terminalLiveDir`：`if s == nil || tid == "" {` 改为 `if s == nil || tid == "" || isSSHWorkspace(s) {`。
3. `terminal_workspace.go` 终端标签标题里 `dir := tm.Cwd` 之前加：

```go
	if isSSHWorkspace(s) {
		return s.SSHHost
	}
```

4. `terminal_workspace.go` `dialTermEntry`：`OnPaste` 回调开头加下面的判断，并在 `OnPaste` 之后新增 `OnDrop`：

```go
				if pasteNeedsLocalFile(d) && a.refuseSSH(sid, tr("SSH 工作区暂不支持粘贴图片或文件")) {
					return true
				}
```

```go
			OnDrop: func([]string) bool {
				return a.refuseSSH(sid, tr("SSH 工作区暂不支持粘贴图片或文件"))
			},
```

5. 同函数 `OpenLink` 回调开头加（返回 true 表示已处理，避免框架按本机路径打开）：

```go
				if !isExternalLink(link) && isSSHWorkspace(a.findWorkspace(sid)) {
					return true
				}
```

6. `terminal_workspace.go` 悬停预览：`if hover.link == "" {` 改为 `if hover.link == "" || (hover.path && isSSHWorkspace(a.findWorkspace(wid))) {`。
7. `terminal_workspace.go` `termExitedBar`：`resumeCmd := extractClaudeResumeCmd(...)` 之后加：

```go
		if isSSHWorkspace(a.findWorkspace(wid)) {
			resumeCmd = "" // 会话在远端，本机续接不了
		}
```

8. `panel_tabs.go`：`openDiffTab` 和 `openDiffTabInPane` 的 `if wid == "" {` 都改为 `if wid == "" || a.refuseSSH(wid, tr("SSH 工作区暂不支持 Diff")) {`。
9. `main.go` 侧栏卡片：`dirs := s.DirEntries` 到 `if len(dirs) == 0 {` 改为：

```go
	dirs := s.DirEntries
	if isSSHWorkspace(s) {
		dirs = nil
	} else if len(dirs) == 0 {
```

并在 `for idx, ent := range dirs {` 之前加：

```go
			if isSSHWorkspace(s) {
				ui.Text(sshWorkspaceLabel(s)).Style(style.FontSize(11), style.TextColor(subCol), style.SingleLine(true))
			}
```

同一卡片右键菜单的「查看 Diff 评审」一项用 `if !isSSHWorkspace(s) { … }` 包起来。

10. `sidebar_and_theme.go` `workspaceRepoGroup` 的 nil 判断后加：

```go
	if isSSHWorkspace(ws) {
		return "ssh:" + ws.SSHHost, "SSH · " + ws.SSHHost
	}
```

11. `palette_and_notify.go` `paletteItems`：`if dir != "" {…}` 之后加 `if isSSHWorkspace(s) { subParts = append(subParts, sshWorkspaceLabel(s)) }`；`haystack` 的列表加上 `s.SSHHost, s.RemoteDir`。
12. `agent_settings.go`：`if s := a.selWorkspace(); s != nil {`（安装流程那处，后面紧跟 `sid := s.ID` 和 `cwd := a.paneLiveDir(s, "")`）改为 `if s := a.agentInstallWorkspace(); s != nil {`。
13. `layout_state.go` `persistedSessionWorkspace` 加：

```go
	SSHHost        string                     `json:"ssh_host,omitempty"`
	RemoteDir      string                     `json:"remote_dir,omitempty"`
```

14. `session_restore.go`：
   - `captureSessionSnapshots` 的字面量加 `SSHHost: s.SSHHost, RemoteDir: s.RemoteDir,`。
   - `if kind != "worktree" && kind != "local" {` 改为 `if kind != "worktree" && kind != "local" && kind != "ssh" {`。
   - `req := client.CreateWorkspaceRequest{…}` 之后加：

```go
			if kind == "ssh" {
				req = client.CreateWorkspaceRequest{
					Name: saved.Name, Agent: "shell", Kind: kind, SSHHost: saved.SSHHost, RemoteDir: saved.RemoteDir,
				}
			}
```

   - 辅助终端的 `if tDir == "" { tDir = dir }` 之后加 `if kind == "ssh" { tDir = "" }`。
   - `matchRestoredWorkspaceIDs` 第二轮的条件加一项：`candidate.SSHHost != ws.SSHHost || candidate.RemoteDir != ws.RemoteDir ||`。

15. `i18n_en.go` 加：

```go
	"SSH 工作区暂不支持粘贴图片或文件": "SSH workspaces can't take pasted images or files yet",
	"SSH 工作区暂不支持 Diff":   "SSH workspaces don't support diffs yet",
```

- [ ] **Step 5: 确认通过并提交**

```bash
"$(go env GOROOT)/bin/gofmt" -w *.go && go vet . && go test .
git add *.go
git commit -m "feat(ui): show SSH workspaces without local paths"
```

---

### Task 6: 新建弹窗

**Files:**
- Modify: `ssh_ui.go`, `new_workspace_modal.go`, `main.go`（`app` 字段）, `layout_state.go`, `i18n_en.go`
- Test: `ssh_ui_test.go`

**Interfaces:**
- Consumes: `engine.SSHConfigHosts()`, `client.CreateWorkspaceRequest`
- Produces: `app` 字段 `fSSHHost, fRemoteDir string`、`sshConfigHosts, sshRecentHosts []string`；`fKind == 2` 表示 SSH

- [ ] **Step 1: 写失败的测试**

追加到 `ssh_ui_test.go`，import 补 `encoding/json`、`net/http`、`net/http/httptest`、`path/filepath`、`slices`、`time`：

```go
func TestSSHHostSuggestions(t *testing.T) {
	a := newTestWorkbench()
	a.sshRecentHosts = []string{"me@old", "dev"}
	a.sshConfigHosts = []string{"dev", "build", "b1", "b2", "b3", "b4", "b5", "b6"}
	if got := a.sshHostSuggestions(""); len(got) != 8 || got[0] != "me@old" || got[1] != "dev" || got[2] != "build" {
		t.Errorf("空输入: %q", got)
	}
	if got := a.sshHostSuggestions(" BUI "); !slices.Equal(got, []string{"build"}) {
		t.Errorf("过滤: %q", got)
	}
}

func TestRememberSSHHostPersists(t *testing.T) {
	a := newTestWorkbench()
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	for _, h := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "5"} {
		a.rememberSSHHost(h)
	}
	b := newTestWorkbench()
	b.layoutPath = a.layoutPath
	b.loadLayoutState()
	want := []string{"5", "11", "10", "9", "8", "7", "6", "4", "3", "2"}
	if !slices.Equal(b.sshRecentHosts, want) {
		t.Fatalf("最近主机 = %q, want %q", b.sshRecentHosts, want)
	}
}

func TestCreateSSHWorkspaceFromModal(t *testing.T) {
	got := make(chan client.CreateWorkspaceRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req client.CreateWorkspaceRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got <- req
		_ = json.NewEncoder(w).Encode(client.Workspace{ID: "s-new", Name: "dev", Kind: "ssh", SSHHost: req.SSHHost, Agent: "shell"})
	}))
	t.Cleanup(srv.Close)
	a := newTestWorkbench()
	a.cli = client.New(strings.TrimPrefix(srv.URL, "http://"))
	a.sshConfigHosts = []string{"dev"}
	attachFakeTerm(t, a, "s-1", "agent", "ready\n")
	tt := ui.NewTester(a.view, 1100, 760)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	tt.Click("SSH 主机")
	tt.Frame()
	if a.fKind != 2 || !tt.HasText("远端目录（可选）") || tt.HasText("项目目录") || tt.HasText("初始 Prompt（可选）") {
		t.Fatalf("SSH 表单异常: kind=%d %q", a.fKind, tt.Texts())
	}
	tt.Click("dev")
	a.fRemoteDir = " ~/work "
	a.submitNewWorkspace()

	select {
	case req := <-got:
		if req.Kind != "ssh" || req.Agent != "shell" || req.SSHHost != "dev" || req.RemoteDir != "~/work" || req.Dir != "" {
			t.Fatalf("请求异常: %+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有发出创建请求")
	}
	for i := 0; i < 100 && a.createOpen; i++ {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if a.createOpen || a.selID != "s-new" || !slices.Equal(a.sshRecentHosts, []string{"dev"}) {
		t.Fatalf("创建后状态异常: open=%v sel=%q recent=%q", a.createOpen, a.selID, a.sshRecentHosts)
	}
}
```

- [ ] **Step 2: 确认失败**

Run: `go test . -run 'SSH'`
Expected: 编译失败，`a.sshRecentHosts undefined`

- [ ] **Step 3: 加字段和持久化**

`main.go` 的 `app` 里，`fDirBranches` 之后加：

```go
	fSSHHost       string
	fRemoteDir     string
	sshConfigHosts []string // ~/.ssh/config 里的主机，每次打开弹窗时重新读
	sshRecentHosts []string // 最近成功创建过工作区的主机，新的在前
```

`layout_state.go`：`persistedLayout` 加 `SSHRecentHosts []string` （tag `json:"ssh_recent_hosts,omitempty"`）；`snapshotLayout` 的字面量加 `SSHRecentHosts: slices.Clone(a.sshRecentHosts),`；`loadLayoutState` 在 `if st.DiffTreeView != nil` 之前加 `a.sshRecentHosts = slices.Clone(st.SSHRecentHosts)`。

- [ ] **Step 4: 表单与提交**

追加到 `ssh_ui.go`，import 补 `slices`、`strings`、`github.com/echoVic/hivetty/engine`、`s "github.com/egoist/mygo/style"`、`github.com/egoist/mygo/ui`（用到 `s` 作包名的函数里不要再用 `s` 作变量）：

```go
const (
	createKindSSH      = 2
	maxSSHSuggestions  = 8
	maxSSHRecentHosts  = 10
)

func (a *app) loadSSHConfigHosts() {
	if a.skipDial {
		return
	}
	go func() {
		hosts := engine.SSHConfigHosts()
		a.update(func() { a.sshConfigHosts = hosts })
	}()
}

// sshHostSuggestions 列出匹配输入的主机，最近用过的在前。
func (a *app) sshHostSuggestions(typed string) []string {
	typed = strings.ToLower(strings.TrimSpace(typed))
	var out []string
	for _, list := range [][]string{a.sshRecentHosts, a.sshConfigHosts} {
		for _, h := range list {
			if len(out) < maxSSHSuggestions && strings.Contains(strings.ToLower(h), typed) && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

func (a *app) rememberSSHHost(host string) {
	hosts := []string{host}
	for _, h := range a.sshRecentHosts {
		if h != host && len(hosts) < maxSSHRecentHosts {
			hosts = append(hosts, h)
		}
	}
	a.sshRecentHosts = hosts
	a.saveLayoutIfChanged()
}

func (a *app) submitSSHWorkspace() {
	host := strings.TrimSpace(a.fSSHHost)
	if host == "" {
		a.fErr = tr("请填写 SSH 主机")
		return
	}
	a.fErr = ""
	req := client.CreateWorkspaceRequest{
		Name: strings.TrimSpace(a.fName), Agent: "shell", Kind: "ssh",
		SSHHost: host, RemoteDir: strings.TrimSpace(a.fRemoteDir),
	}
	cli, dialog := a.cli, a.createDialogGeneration
	go func() {
		ws, err := cli.CreateWorkspace(req)
		a.update(func() {
			current := a.createOpen && a.createDialogGeneration == dialog
			if err != nil {
				if current {
					a.fErr = trErr(err)
				}
				a.notifyErr(tr("创建工作区失败"), err)
				return
			}
			if current {
				a.createOpen = false
				a.fName, a.fSSHHost, a.fRemoteDir = "", "", ""
			}
			a.rememberSSHHost(host)
			a.upsertWorkspace(ws)
			a.selectWorkspace(ws.ID)
			a.notify(trf("已创建工作区：%s", ws.Name))
		})
	}()
}

func (a *app) sshWorkspaceFields(host, remoteDir *ui.Signal[string]) {
	reactiveField(a.localeText("主机"), func(caption ui.Element) {
		ui.TextInput(host).Placeholder(a.localeText("~/.ssh/config 里的主机，或 user@host:port")).
			Key("ns-ssh-host").LabelledBy(caption).Style(s.Width(s.Fill))
	})
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
		ui.For(func() []string {
			a.observe()
			return a.sshHostSuggestions(host.Get())
		}, func(h string) string { return h }, func(h string) {
			ui.Button(h).Key("ns-ssh-chip-"+h).Style(s.Height(24), s.Padding(0, 8), s.Radius(radiusSm), s.FontSize(12)).
				OnClick(onUI(a, func() { a.fSSHHost = h }))
		})
	})
	reactiveField(a.localeText("远端目录（可选）"), func(caption ui.Element) {
		ui.TextInput(remoteDir).Placeholder(a.localeText("留空进入远端家目录")).
			Key("ns-ssh-dir").LabelledBy(caption).Style(s.Width(s.Fill))
	})
}
```

`new_workspace_modal.go`：

1. `openCreate` 末尾加 `a.loadSSHConfigHosts()`。
2. `submitNewWorkspace` 开头加：

```go
	if a.fKind == createKindSSH {
		a.submitSSHWorkspace()
		return
	}
```

3. `newWorkspaceModal` 的 binding 区加 `sshHost := binding(a, &a.fSSHHost)`、`remoteDir := binding(a, &a.fRemoteDir)` 和 `isSSH := func() bool { return kind.Get() == createKindSSH }`。
4. `reactiveSegmented(...)` 的选项末尾加 `a.localeText("SSH 主机")`。
5. 内容列里，「项目目录」那个 `ui.Column()` 和 `a.workspaceAgentChips(agent)` 一起放进：

```go
			ui.Show(isSSH, func() { a.sshWorkspaceFields(sshHost, remoteDir) }, func() {
				// 原来的「项目目录」Column 和 a.workspaceAgentChips(agent)，内容不变
			})
```

6. 「初始 Prompt」的 `reactiveField(...)` 用 `ui.Show(func() bool { return !isSSH() }, func() { … })` 包起来，内容不变。
7. 名称的 Placeholder 函数里，`return tr("留空按目录自动命名")` 之前加 `if isSSH() { return tr("留空用主机名") }`。
8. 底部说明函数里，`if kind.Get() != 0 {` 之前加 `if isSSH() { return tr("用系统 ssh 连接，密码等在终端里输入") }`。
9. 提交按钮 `Disabled` 函数的 `a.observe()` 之后加 `if isSSH() { return strings.TrimSpace(sshHost.Get()) == "" }`。

`ui.Show` 的分支如果不继承父列的间距，就在两个分支里各套一层 `ui.Column().Style(s.Width(s.Fill), s.Gap(12))`。

`i18n_en.go` 加：

```go
	"SSH 主机":     "SSH host",
	"请填写 SSH 主机": "Enter an SSH host",
	"主机":         "Host",
	"~/.ssh/config 里的主机，或 user@host:port": "A host from ~/.ssh/config, or user@host:port",
	"远端目录（可选）":                "Remote folder (optional)",
	"留空进入远端家目录":               "Leave empty for the remote home folder",
	"留空用主机名":                  "Leave empty to use the host name",
	"用系统 ssh 连接，密码等在终端里输入": "Connects with the system ssh; enter passwords in the terminal",
```

- [ ] **Step 5: 确认通过并提交**

```bash
"$(go env GOROOT)/bin/gofmt" -w *.go && go vet . && go tool mygo vet . && go test .
git add *.go
git commit -m "feat(ui): create SSH workspaces from the new workspace dialog"
```

---

### Task 7: 文档与整体验证

**Files:**
- Modify: `README.md`, `CHANGELOG.md`

- [ ] **Step 1: 文档**

`README.md` 的「Workspace 工作区与多仓库分组」一条之后加：

```markdown
- **SSH 终端**：`⇧⌘N` 选「SSH 主机」，从 `~/.ssh/config` 选一台或直接填 `user@host:port`，即可登录开发机或虚拟机；新标签和分屏连同一台主机，断线后按回车重连。认证交给系统 `ssh`，密钥、Kerberos、跳板机配置照常生效，Hivetty 不保存密码。
```

`CHANGELOG.md` 在 `## [0.5.2] - 2026-12-19` 之前加：

```markdown
## [Unreleased]

### Added

- **SSH 终端工作区**：`⇧⌘N` 新增「SSH 主机」，可以选 `~/.ssh/config` 里的主机，也可以直接填 `user@host:port`，并可指定远端目录。新标签和分屏连同一台主机；断线后按回车重连。只重启界面或升级 daemon 不会断开连接；daemon 完全重启后会重新登录，远端原来的进程不会恢复，需要的话请在远端用 tmux。这类工作区暂不支持 Diff、端口、远端 Agent 状态，以及粘贴图片和文件。退回 0.5.2 或更早的版本后，SSH 工作区会变成 Mac 家目录下的本机终端。
```

- [ ] **Step 2: 自动检查**

互不依赖的检查一起跑；engine 单独跑，避免和其他测试抢 CPU 造成误报：

```bash
test -z "$(git ls-files -z '*.go' | xargs -0 "$(go env GOROOT)/bin/gofmt" -l)" && echo gofmt ok
go vet ./... & go tool mygo vet . & wait
go test -count=1 $(go list ./... | grep -v '/hivetty/engine$')
scripts/test-engine.sh
```

Expected: 全部通过。某个测试失败时单独重跑它，并如实记录两次的结果；单独跑仍失败就要修。

- [ ] **Step 3: 在应用里验证**

用隔离的 HOME 和单独的端口启动，把用户的 `~/.ssh` 以只读方式提供给它前先征得用户同意。请用户给一台可以登录的开发机，逐项确认：

1. 弹窗能列出主机，登录成功，侧栏显示 `SSH · 主机`。
2. 填了远端目录时进入该目录；填不存在的目录时有提示并留在家目录。
3. `⌘D` 分屏连到同一台主机。
4. 断网后出现重连提示，按回车恢复。
5. `exit` 正常结束，不出现重连提示。
6. 粘贴截图有提示，远端没有收到本机路径。

- [ ] **Step 4: 提交**

```bash
git add README.md CHANGELOG.md
git commit -m "docs: describe SSH terminal workspaces"
```

不推送、不合并、不发版，由用户决定。
