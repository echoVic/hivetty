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
