package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const (
	maxSSHUpload = 50 << 20
	// 手机发消息等 15 秒就报超时，得赶在它之前给出结果。
	sshInputUploadTimeout = 12 * time.Second
	sshOutputMark         = "HIVETTY:" // 登录脚本可能往标准输出打字，只认带这个前缀的行
)

// runSSHScript 在后台连到 host，用 sh 执行 script，返回带 sshOutputMark 前缀的输出行（前缀已去掉）。
// 没有终端可以输密码：优先借用工作区终端登录好的连接，没有就自己免密登录。
// 用户配置里的端口转发和 RemoteCommand 只属于交互会话，这里关掉。
func runSSHScript(ctx context.Context, host, script string) ([]string, error) {
	target, err := parseSSHHost(host)
	if err != nil {
		return nil, err
	}
	dest := target.args()
	args := append([]string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ClearAllForwardings=yes",
		"-o", "RemoteCommand=none", "-o", "ControlMaster=no"}, sshShareOptions(ctx, dest)...)
	args = append(append(args, dest...), "exec sh -s")
	cmd := exec.CommandContext(ctx, sshBin, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("连接 %s 超时或已取消", host)
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 255:
		return nil, sshLoginError(host, stderr.String())
	case err != nil:
		return nil, fmt.Errorf("在 %s 上执行失败：%w", host, errors.Join(err, errors.New(lastLine(stderr.String()))))
	}
	var lines []string
	for _, l := range strings.Split(stdout.String(), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), sshOutputMark); ok {
			lines = append(lines, rest)
		}
	}
	return lines, nil
}

func sshLoginError(host, stderr string) error {
	return fmt.Errorf("后台连不上 %s，先在它的终端里登录，或者用密钥、Kerberos 免密登录：%s", host, lastLine(stderr))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// heredocBase64 把内容写成脚本里的 heredoc 正文。base64 里不会出现结束标记。
func heredocBase64(b []byte) string {
	enc := base64.StdEncoding.EncodeToString(b)
	var sb strings.Builder
	for len(enc) > 76 {
		sb.WriteString(enc[:76] + "\n")
		enc = enc[76:]
	}
	return " <<'HIVETTY_EOF'\n" + sb.String() + enc + "\nHIVETTY_EOF\n"
}

// UploadSSHFiles 把本机文件传到 host 的 ~/.cache/hivetty/uploads，按顺序返回远端绝对路径。
// 顺带清掉一周前传上去的。
func UploadSSHFiles(ctx context.Context, host string, paths []string) ([]string, error) {
	var sb strings.Builder
	sb.WriteString(`set -eu
umask 077
up="$HOME/.cache/hivetty/uploads"
mkdir -p "$up"
find "$up" -mindepth 1 -maxdepth 1 -type d -mtime +7 -exec rm -rf {} + 2>/dev/null || :
`)
	batch := NewTaskID("up")
	total := int64(0)
	for i, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("只能上传文件，%s 不是", filepath.Base(p))
		}
		if total += st.Size(); total > maxSSHUpload {
			return nil, fmt.Errorf("一次最多上传 %d MB", maxSSHUpload>>20)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		name := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, filepath.Base(p))
		// 每个文件一个目录，同名文件不会互相覆盖。
		fmt.Fprintf(&sb, "d=\"$up/%s-%d\"; mkdir \"$d\"; f=\"$d/\"%s\nbase64 -d > \"$f\"%s", batch, i, quoteRemoteArg(name), heredocBase64(data))
		fmt.Fprintf(&sb, "printf '%s%%s\\n' \"$f\"\n", sshOutputMark)
	}
	out, err := runSSHScript(ctx, host, sb.String())
	if err != nil {
		return nil, err
	}
	if len(out) != len(paths) {
		return nil, fmt.Errorf("上传到 %s 没有完成", host)
	}
	return out, nil
}
