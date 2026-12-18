package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/echoVic/hivetty/engine"
)

// ── daemon 不中断会话的升级 ──
//
// 应用更新后磁盘上是新程序，而 daemon 进程还是旧的。升级时 daemon 不退出，
// 而是冻结所有终端、把状态写进一个交接文件，然后原地 exec 成磁盘上的新程序：
// 进程号不变（launchd 任务照旧），PTY 和监听端口的 fd 留给新程序，终端里的进程不受影响。
// 新程序启动时发现交接文件，就把终端接回来而不是重新启动它们（见 engine.DaemonHandoff）。
//
// 换成哪个程序由界面决定：界面在请求里带上它自己的程序路径。daemon 可能是从另一份 Hivetty
// 启动的（开发构建、挪过位置的应用），换回自己启动时的那一份就永远到不了界面的版本。
// 旧界面不带路径，这时换成 daemon 自己启动时的那一份。
//
// exec 之前的每一步失败都会撤销，daemon 照常运行；exec 之后新程序起不来才会丢会话，
// 所以 exec 之前先让新程序自报一次它认的交接格式。

// exeIdentity 记着 daemon 启动时磁盘上那个程序文件是哪一个。
//
// 程序文件在 daemon 运行期间被换掉（应用更新、重新构建）之后，macOS 过几分钟就不再认这个进程：
// 它启动的终端在「文稿」「桌面」「下载」里做访问检查会被拒绝（git 报 Operation not permitted，
// Homebrew 报当前目录不可读），读写文件本身倒还正常。原地 exec 成磁盘上的程序之后恢复，
// 已经开着的终端也一起恢复。所以 daemon 自己报告「程序文件变了」，界面据此尽快升级它。
type exeIdentity struct {
	path string
	info os.FileInfo
}

func statOwnExecutable() exeIdentity {
	path, err := os.Executable()
	if err != nil {
		return exeIdentity{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return exeIdentity{}
	}
	return exeIdentity{path: path, info: info}
}

// changed 报告磁盘上那个路径现在是不是另一个文件了（被替换或删除）。启动时没取到就无从判断，报 false。
func (e exeIdentity) changed() bool {
	if e.info == nil {
		return false
	}
	now, err := os.Stat(e.path)
	if err != nil {
		return true
	}
	return !os.SameFile(e.info, now) || !now.ModTime().Equal(e.info.ModTime()) || now.Size() != e.info.Size()
}

// daemonHandoffFileEnv 是交给新程序的环境变量，值为交接文件的路径。
const daemonHandoffFileEnv = "HIVETTY_HANDOFF_FILE"

// daemonHandoffFile 是交接文件的内容。
type daemonHandoffFile struct {
	// PID 是写文件的进程号。exec 不换进程号，新程序据此认出这份文件是留给自己的，
	// 而不是别的进程残留下来的。
	PID         int                   `json:"pid"`
	ListenAddr  string                `json:"listen_addr"`
	ListenerFD  int                   `json:"listener_fd"`
	FromVersion string                `json:"from_version"`
	Engine      *engine.DaemonHandoff `json:"engine"`
}

// daemonHandoffCheckLine 是 `-daemon-handoff-check` 的输出：本程序认的交接格式版本和自己的版本号。
func daemonHandoffCheckLine() string {
	return fmt.Sprintf("hivetty-handoff %d %s", engine.HandoffVersion, applicationVersion())
}

// daemonUpgradeRequest 是一次升级请求。exe 是要换成的程序，空表示 daemon 自己启动时的那一份。
type daemonUpgradeRequest struct {
	exe   string
	reply chan error
}

// daemonUpgradeRoute 挂上本机的升级入口。请求在交接失败时返回原因；
// 交接成功时进程已被替换，连接直接断开。
func daemonUpgradeRoute(upgrades chan<- daemonUpgradeRequest) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/daemon/upgrade", func(w http.ResponseWriter, r *http.Request) {
			// 浏览器发起的跨站请求一定带 Origin，本机的界面不带：网页不能让 daemon 换程序。
			if r.Header.Get("Origin") != "" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			var body struct {
				Exe string `json:"exe"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "升级请求不是 JSON: "+err.Error(), http.StatusBadRequest)
				return
			}
			if body.Exe != "" && !filepath.IsAbs(body.Exe) {
				http.Error(w, "升级请求里的程序路径必须是绝对路径", http.StatusBadRequest)
				return
			}
			req := daemonUpgradeRequest{exe: body.Exe, reply: make(chan error, 1)}
			select {
			case upgrades <- req:
			case <-r.Context().Done():
				return
			}
			if err := <-req.reply; err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		})
	}
}

// daemonUpgradeTarget 决定升级换成哪个程序：请求指定了就用它（必须是绝对路径），否则用本进程的程序。
func daemonUpgradeTarget(exe string) (string, error) {
	if exe == "" {
		own, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("找不到程序自身的路径: %w", err)
		}
		return own, nil
	}
	if !filepath.IsAbs(exe) {
		return "", fmt.Errorf("升级的目标程序必须是绝对路径: %s", exe)
	}
	return filepath.Clean(exe), nil
}

// execNewDaemon 把本进程原地换成 target 那个程序（空表示本进程自己的程序），终端和监听端口交给它。
// 只在失败时返回。
func execNewDaemon(wm *engine.WorkspaceManager, ln net.Listener, listenAddr, target string) error {
	exe, err := daemonUpgradeTarget(target)
	if err != nil {
		return err
	}
	if err := checkNewDaemon(exe); err != nil {
		return err
	}
	statePath := wm.StatePath()
	if statePath == "" {
		return fmt.Errorf("daemon 没有状态文件，无法交接")
	}
	path := statePath + ".handoff"

	tcp, ok := ln.(*net.TCPListener)
	if !ok {
		return fmt.Errorf("监听端口不是 TCP，无法交接")
	}
	lf, err := tcp.File() // 同一个监听端口的另一个 fd；exec 之后连接在它的队列里等新程序来接
	if err != nil {
		return fmt.Errorf("取不到监听端口的 fd: %w", err)
	}

	h, err := wm.PrepareHandoff()
	if err != nil {
		_ = lf.Close()
		return err
	}
	undo := func() {
		os.Unsetenv(daemonHandoffFileEnv)
		_ = os.Remove(path)
		_ = lf.Close()
		wm.AbortHandoff()
	}

	lfd := int(lf.Fd())
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(lfd), syscall.F_SETFD, 0); e != 0 {
		undo()
		return fmt.Errorf("监听端口的 fd 设不成 exec 后保留: %v", e)
	}
	raw, err := json.Marshal(daemonHandoffFile{
		PID: os.Getpid(), ListenAddr: listenAddr, ListenerFD: lfd, FromVersion: applicationVersion(), Engine: h,
	})
	if err == nil {
		err = os.WriteFile(path, raw, 0o600)
	}
	if err != nil {
		undo()
		return fmt.Errorf("写交接文件失败: %w", err)
	}

	log.Printf("hivettyd: 升级交接：%d 个终端交给 %s", len(h.Terminals), exe)
	// 改掉而不是追加：同名环境变量出现两次时取到的是前一个。
	os.Setenv(daemonHandoffFileEnv, path)
	args := append([]string{exe}, os.Args[1:]...)
	err = syscall.Exec(exe, args, os.Environ())
	undo()
	return fmt.Errorf("exec %s 失败: %w", exe, err)
}

// checkNewDaemon 让磁盘上的程序自报它认的交接格式，和本进程不一致就不交接。
func checkNewDaemon(exe string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "-daemon-handoff-check").Output()
	if err != nil {
		return fmt.Errorf("目标程序不支持升级交接（%s）: %v", exe, err)
	}
	fields := strings.Fields(string(out))
	want := fmt.Sprint(engine.HandoffVersion)
	if len(fields) < 2 || fields[0] != "hivetty-handoff" || fields[1] != want {
		return fmt.Errorf("目标程序认的交接格式是 %q，本进程是 %s，需要重启 daemon 才能升级", strings.TrimSpace(string(out)), want)
	}
	return nil
}

// takeDaemonHandoff 取出上一个 daemon 留给本进程的交接内容；没有或不是留给本进程的返回 nil。
// 交接文件只用一次，读完就删；环境变量也清掉，免得被终端里的进程继承。
func takeDaemonHandoff(listenAddr string) *daemonHandoffFile {
	path := os.Getenv(daemonHandoffFileEnv)
	if path == "" {
		return nil
	}
	os.Unsetenv(daemonHandoffFileEnv)
	raw, err := os.ReadFile(path)
	_ = os.Remove(path)
	if err != nil {
		log.Printf("hivettyd: 读不到交接文件 %s: %v", path, err)
		return nil
	}
	var hf daemonHandoffFile
	if err := json.Unmarshal(raw, &hf); err != nil {
		log.Printf("hivettyd: 交接文件 %s 解析失败: %v", filepath.Base(path), err)
		return nil
	}
	if hf.PID != os.Getpid() || hf.ListenAddr != listenAddr || hf.Engine == nil {
		log.Printf("hivettyd: 交接文件不是留给本进程的（pid %d，地址 %s），忽略", hf.PID, hf.ListenAddr)
		return nil
	}
	log.Printf("hivettyd: 接手 %s 版 daemon 的 %d 个终端", hf.FromVersion, len(hf.Engine.Terminals))
	return &hf
}

// daemonListener 返回 daemon 的监听端口：升级交接时接过上一个进程留下的，否则新开。
func daemonListener(listenAddr string, taken *daemonHandoffFile) (net.Listener, error) {
	if taken != nil && taken.ListenerFD > 2 {
		syscall.CloseOnExec(taken.ListenerFD)
		f := os.NewFile(uintptr(taken.ListenerFD), "listener")
		ln, err := net.FileListener(f)
		_ = f.Close() // FileListener 自己复制了一份
		if err == nil {
			return ln, nil
		}
		log.Printf("hivettyd: 接不过上一个进程的监听端口，重新监听: %v", err)
	}
	return net.Listen("tcp", listenAddr)
}
