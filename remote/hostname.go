package remote

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// computerName 返回这台电脑给人看的名字：macOS 上是「系统设置 → 通用 → 关于本机」里的名称
// （比如「小明的 MacBook Pro」），取不到时退回主机名。只发给已经配对的手机。
func computerName() string {
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", "ComputerName").Output(); err == nil {
			if name := cleanComputerName(string(out)); name != "" {
				return name
			}
		}
	}
	host, _ := os.Hostname()
	return cleanComputerName(strings.TrimSuffix(host, ".local"))
}

// cleanComputerName 去掉首尾空白和控制字符，并限制长度。
func cleanComputerName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80])
	}
	return s
}
