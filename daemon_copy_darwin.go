package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/echoVic/hivetty/engine"
)

// ── daemon 从自己的副本运行 ──
//
// 终端里的进程访问「文稿」「桌面」「下载」时，macOS 看的是 daemon 有没有权限。内核把答案缓存几分钟，
// 过期了再去问权限服务（tccd），tccd 要先找到 daemon 的程序文件才能认出它是谁。应用更新会删掉旧的包，
// 如果 daemon 正从那里运行，tccd 就找不到文件（proc_pidpath 返回 ENOENT），只能当成没有权限：
// git 报 Operation not permitted，Homebrew 报当前目录不可读。这个「没有」也被缓存，
// 而且只要还有终端在访问就一直续着：之后把 daemon 原地换成新程序也没用，得所有终端闲上好几分钟，
// 或者重启 daemon、中断所有会话才行。
//
// 换包到升级 daemon 之间总有空档：短则几秒，更新后没马上打开应用就是几小时。所以不去抢时间，
// 而是让 daemon 从一开始就不依赖应用的包：启动时把整个包复制一份（同一个卷上是 APFS 克隆，不占空间），
// 原地 exec 过去。副本签名完整，macOS 照样认它是 Hivetty，权限不变。
//
// 副本放在「应用程序支持」而不是「缓存」里：缓存会被清理工具删掉，那就又回到了原来的问题。
// 目录名不带 .app，免得系统把它当成另一个 Hivetty 列出来。

// daemonOriginEnv 把应用里那个程序的路径带过 exec，副本一启动就取走，不留给终端。
const daemonOriginEnv = "HIVETTY_DAEMON_ORIGIN"

// runFromOwnCopy 把本进程换成从副本运行，进程号、参数、环境变量和打开的 fd 都不变（升级交接靠它们）。
// 已经在副本里，或者不是从应用包启动的（开发时），什么也不做。失败时返回原因，本进程可以照常往下跑。
func runFromOwnCopy(listenAddr string) error {
	origin := os.Getenv(daemonOriginEnv)
	os.Unsetenv(daemonOriginEnv)
	if runsFromOwnCopy() {
		if origin != "" {
			engine.SetProgramPath(origin)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	bundle, copies := appBundleOf(exe), daemonCopyDir(listenAddr)
	if bundle == "" || copies == "" {
		return nil
	}
	info, err := os.Stat(exe)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(bundle, exe)
	if err != nil {
		return err
	}
	// 系统第一次运行一个新文件时要扫描它，将近一秒。所以应用没变就接着用上次的副本，只有更新后的第一次才慢。
	dst := filepath.Join(copies, copyName(info))
	program := filepath.Join(dst, rel)
	if have, err := os.Stat(program); err != nil || have.Size() != info.Size() || !have.ModTime().Equal(info.ModTime()) {
		_ = os.RemoveAll(dst) // 没有，或者被弄坏了
		if err := copyBundle(bundle, dst); err != nil {
			return err
		}
	}
	// argv[0] 仍写应用里的路径，ps 里看到的和以前一样。
	args := append([]string{exe}, os.Args[1:]...)
	err = syscall.Exec(program, args, append(os.Environ(), daemonOriginEnv+"="+exe))
	return fmt.Errorf("换不到副本 %s: %w", program, err)
}

// copyName 给应用里的程序 info 对应的副本起名：程序文件换过就是另一个名字。
func copyName(info os.FileInfo) string {
	var ino uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	return fmt.Sprintf("%x-%x-%x", ino, info.ModTime().UnixNano(), info.Size())
}

// runsFromOwnCopy 报告本进程是不是正从副本运行。
func runsFromOwnCopy() bool {
	exe, err := os.Executable()
	root := daemonCopyRoot()
	return err == nil && root != "" && strings.HasPrefix(exe, root+string(filepath.Separator))
}

// appBundleOf 返回以 exe 为主程序的应用包，不是应用包里的程序时返回空。
func appBundleOf(exe string) string {
	macOS := filepath.Dir(exe)
	contents := filepath.Dir(macOS)
	bundle := filepath.Dir(contents)
	if filepath.Base(macOS) != "MacOS" || filepath.Base(contents) != "Contents" || filepath.Ext(bundle) != ".app" {
		return ""
	}
	return bundle
}

// copyBundle 把应用包复制成 dst，全部复制好了 dst 才出现。
// 复制到一半应用被更新换掉时重来，免得新旧文件混在一起、签名对不上。
func copyBundle(bundle, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.new-%d", dst, os.Getpid())
	defer os.RemoveAll(tmp)
	for range 3 {
		_ = os.RemoveAll(tmp)
		before, err := os.Stat(bundle)
		if err != nil {
			return err
		}
		// -c 优先用克隆，不支持（不在同一个卷上）时自动改成普通复制。
		if out, err := exec.Command("/bin/cp", "-cpR", bundle, tmp).CombinedOutput(); err != nil {
			return fmt.Errorf("复制 %s 失败: %v: %s", bundle, err, strings.TrimSpace(string(out)))
		}
		if after, err := os.Stat(bundle); err == nil && os.SameFile(before, after) {
			// 应用已经在运行了，不必让系统把副本当成刚下载的东西再问一遍用户。
			_ = exec.Command("/usr/bin/xattr", "-dr", "com.apple.quarantine", tmp).Run()
			return os.Rename(tmp, dst)
		}
	}
	return fmt.Errorf("%s 一直在变", bundle)
}

// daemonCopyRoot 是放所有副本的目录，取不到主目录时为空。
func daemonCopyRoot() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "hivetty", "daemon-program")
}

// daemonCopyDir 是 listenAddr 上的 daemon 放副本的目录。各个地址分开，互不清理。
func daemonCopyDir(listenAddr string) string {
	root := daemonCopyRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, strings.TrimPrefix(launchdDaemonLabel(listenAddr), launchdDaemonLabelPrefix))
}

// removeOldDaemonCopies 删掉 listenAddr 上以前的 daemon 留下的副本，留着 exe 所在的那份。
// 只能在占住端口之后调用：那时才能确定别的副本没有 daemon 在用。
func removeOldDaemonCopies(listenAddr, exe string) {
	dir := daemonCopyDir(listenAddr)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if !strings.HasPrefix(exe, p+string(filepath.Separator)) {
			_ = os.RemoveAll(p)
		}
	}
}
