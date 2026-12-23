package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// UpstreamStatus 是一条本地分支和它对应的远端分支差多少提交。
type UpstreamStatus struct {
	Upstream string // 如 origin/main；没有对应的远端分支则为空
	Ahead    int    // 本地多出的提交数
	Behind   int    // 远端多出的提交数
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// AheadBehind 数 head 比 base 多几个、少几个提交。
func AheadBehind(dir, base, head string) (ahead, behind int, err error) {
	out, err := gitOutput(dir, "rev-list", "--left-right", "--count", "--end-of-options", base+"..."+head, "--")
	if err != nil {
		return 0, 0, fmt.Errorf("engine: 比较 %s 和 %s 失败: %w", base, head, err)
	}
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return 0, 0, fmt.Errorf("engine: 看不懂 git rev-list 的输出 %q", out)
	}
	if behind, err = strconv.Atoi(fields[0]); err != nil {
		return 0, 0, err
	}
	ahead, err = strconv.Atoi(fields[1])
	return ahead, behind, err
}

// CompareUpstream 比较本地分支 branch 和它的远端分支：优先用它设的 upstream，没设就找同名的 origin 分支。
func CompareUpstream(dir, branch string) UpstreamStatus {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return UpstreamStatus{}
	}
	if _, err := gitOutput(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return UpstreamStatus{}
	}
	ref, _ := gitOutput(dir, "for-each-ref", "--format=%(upstream)", "refs/heads/"+branch)
	name, isRemote := strings.CutPrefix(ref, "refs/remotes/")
	if !isRemote {
		name = "origin/" + branch
	}
	if _, err := gitOutput(dir, "show-ref", "--verify", "--quiet", "refs/remotes/"+name); err != nil {
		return UpstreamStatus{}
	}
	ahead, behind, err := AheadBehind(dir, "refs/remotes/"+name, "refs/heads/"+branch)
	if err != nil {
		return UpstreamStatus{}
	}
	return UpstreamStatus{Upstream: name, Ahead: ahead, Behind: behind}
}

// splitRemoteBranch 把 origin/main 拆成 origin 和 main。ref 不是远端分支（或者有同名的本地分支）时 ok 为 false。
func splitRemoteBranch(dir, ref string) (remote, branch string, ok bool) {
	ref = strings.TrimSpace(ref)
	if !strings.Contains(ref, "/") {
		return "", "", false
	}
	if _, err := gitOutput(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+ref); err == nil {
		return "", "", false
	}
	if _, err := gitOutput(dir, "show-ref", "--verify", "--quiet", "refs/remotes/"+ref); err != nil {
		return "", "", false
	}
	out, _ := gitOutput(dir, "remote")
	for _, name := range strings.Fields(out) {
		if rest, found := strings.CutPrefix(ref, name+"/"); found && rest != "" && len(name) > len(remote) {
			remote, branch, ok = name, rest, true
		}
	}
	return remote, branch, ok
}

// BaseBranchName 返回基准分支在远端仓库里的名字：origin/main 返回 main，其余原样返回。
func BaseBranchName(dir, base string) string {
	if _, branch, ok := splitRemoteBranch(dir, base); ok {
		return branch
	}
	return strings.TrimSpace(base)
}

// fetchRemoteFor 选出新建 Worktree 前要获取哪个远端：branch 对应的那个，否则 origin，再否则唯一的一个。
func fetchRemoteFor(dir, branch string) string {
	out, _ := gitOutput(dir, "remote")
	remotes := strings.Fields(out)
	has := func(name string) bool {
		for _, r := range remotes {
			if r == name {
				return true
			}
		}
		return false
	}
	if remote, _, ok := splitRemoteBranch(dir, branch); ok {
		return remote
	}
	if branch != "" {
		if remote, _ := gitOutput(dir, "config", "--get", "branch."+branch+".remote"); has(remote) {
			return remote
		}
	}
	if has("origin") {
		return "origin"
	}
	if len(remotes) == 1 {
		return remotes[0]
	}
	return ""
}

const fetchTimeout = 30 * time.Second

// FetchForBase 从 branch 对应的远端获取最新提交，返回用的是哪个远端；仓库没有远端时返回空。
// 只更新远端分支的记录，不碰本地分支和文件。全程不弹任何输入框：要密码的远端直接失败。
func FetchForBase(ctx context.Context, dir, branch string) (string, error) {
	remote := fetchRemoteFor(dir, strings.TrimSpace(branch))
	if remote == "" {
		return "", nil
	}
	_, err := askRemote(ctx, dir, "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"fetch", "--quiet", "--no-recurse-submodules", "--end-of-options", remote)
	return remote, err
}

// goneRemoteBranches 问远端还有哪些分支，返回本地还记着、远端已经删掉的那些（如 origin/feat/x）。
// fetch 不清理它们，留给用户自己决定。只问 remote，和有过 branch 的那些远端。
func goneRemoteBranches(ctx context.Context, dir, remote, branch string) ([]string, error) {
	out, _ := gitOutput(dir, "remote")
	var gone []string
	for _, name := range strings.Fields(out) {
		if name != remote {
			if _, err := gitOutput(dir, "show-ref", "--verify", "--quiet", "refs/remotes/"+name+"/"+branch); err != nil {
				continue
			}
		}
		heads, err := askRemote(ctx, dir, "ls-remote", "--quiet", "--heads", "--end-of-options", name)
		if err != nil {
			return nil, err
		}
		there := map[string]bool{"HEAD": true}
		for _, line := range strings.Split(heads, "\n") {
			if _, ref, ok := strings.Cut(line, "\t"); ok {
				there[strings.TrimPrefix(ref, "refs/heads/")] = true
			}
		}
		known, err := gitOutput(dir, "for-each-ref", "--format=%(refname)", "refs/remotes/"+name+"/")
		if err != nil {
			return nil, err
		}
		for _, ref := range strings.Fields(known) {
			if b := strings.TrimPrefix(ref, "refs/remotes/"+name+"/"); !there[b] {
				gone = append(gone, name+"/"+b)
			}
		}
	}
	return gone, nil
}

// askRemote 运行一条要连远端的 git 命令，最多等 fetchTimeout，要输密码的直接失败。
func askRemote(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "GIT_ASKPASS=", "SSH_ASKPASS=")
	if ssh := quietSSHCommand(dir); ssh != "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND="+ssh)
	}
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", errors.New("engine: 连接远端超时")
	}
	if err != nil {
		return "", errors.New(lastErrorLine(stderr.String(), err))
	}
	return stdout.String(), nil
}

// quietSSHCommand 在用户配置的 ssh 命令后面加上不许提问的参数。用户换成了别的程序就不动它。
func quietSSHCommand(dir string) string {
	command := strings.TrimSpace(os.Getenv("GIT_SSH_COMMAND"))
	if command == "" {
		if os.Getenv("GIT_SSH") != "" {
			return ""
		}
		command, _ = gitOutput(dir, "config", "--get", "core.sshCommand")
	}
	if command == "" {
		command = "ssh"
	}
	if filepath.Base(strings.Fields(command)[0]) != "ssh" {
		return ""
	}
	return command + " -o BatchMode=yes -o ConnectTimeout=10"
}

// lastErrorLine 取 git 报错里说明原因的那一行。
func lastErrorLine(out string, err error) string {
	fallback := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "fatal: "); ok {
			// ssh 的真正原因在这句之前。
			if fallback != "" && strings.HasPrefix(rest, "Could not read from remote repository") {
				return fallback
			}
			return rest
		}
		if fallback == "" {
			fallback = line
		}
	}
	if fallback != "" {
		return fallback
	}
	return err.Error()
}
