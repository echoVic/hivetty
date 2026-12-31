#!/usr/bin/env python3
"""发版前的真实应用冒烟测试：python3 scripts/smoke.py <Hivetty.app 的路径>

把打包好的应用复制到一个临时目录，用独立的 HOME 和端口像用户那样启动它（open -n），
然后检查单元测试覆盖不到的那些事：daemon 是否交给了 launchd、终端能不能跑命令、
daemon 原地升级后终端里的进程是否还在且输出不断、应用被替换后界面是否会自动升级 daemon、
退出界面后 daemon 是否存活。全程不碰本机正在使用的 Hivetty（默认 HOME、18080 端口）。

只用标准库。任何一步失败都以非零状态退出，并保留现场目录供排查。
"""
import argparse
import ctypes
import json
import os
import plistlib
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request


class Failure(Exception):
    pass


class Smoke:
    def __init__(self, app, port, keep):
        self.src = os.path.abspath(app)
        self.port = port
        self.keep = keep
        self.root = os.path.realpath(tempfile.mkdtemp(prefix="hivetty-smoke-", dir="/tmp"))
        self.app = os.path.join(self.root, "Hivetty.app")
        self.exe = os.path.join(self.app, "Contents", "MacOS", "Hivetty")
        self.home = os.path.join(self.root, "home")
        self.proj = os.path.join(self.root, "proj")
        self.base = "http://127.0.0.1:%d" % port
        self.label = "dev.hivetty.daemon.127.0.0.1-%d" % port
        self.target = "gui/%d/%s" % (os.getuid(), self.label)
        self.failed = False
        self.reported = False  # 失败原因是否已经打印过

    # ---------- 小工具 ----------

    def http(self, method, path, body=None, timeout=20):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method,
                                     headers={"Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
        return json.loads(raw) if raw.strip() else None

    def health(self):
        try:
            return self.http("GET", "/healthz", timeout=2)
        except (urllib.error.URLError, OSError, ValueError):
            return None

    def wait(self, what, cond, timeout=30, every=0.2):
        deadline = time.time() + timeout
        while True:
            value = cond()
            if value:
                return value
            if time.time() > deadline:
                raise Failure("等了 %d 秒：%s" % (timeout, what))
            time.sleep(every)

    def ps(self):
        out = subprocess.run(["ps", "-axo", "pid=,ppid=,command="], capture_output=True, text=True).stdout
        rows = []
        for line in out.splitlines():
            parts = line.split(None, 2)
            if len(parts) == 3:
                rows.append((int(parts[0]), int(parts[1]), parts[2]))
        return rows

    def gui_pids(self):
        return [pid for pid, _, cmd in self.ps() if cmd.startswith(self.exe + " ") and " -daemon " not in cmd]

    def daemon_pid(self):
        return next((pid for pid, _, cmd in self.ps() if cmd.startswith(self.exe + " -daemon ")), 0)

    def program_file(self, pid):
        """系统查得到的程序文件路径；文件已经被删掉时查不到，返回空。macOS 的权限服务认进程时就是这么查的。"""
        buf = ctypes.create_string_buffer(4096)
        n = ctypes.CDLL("/usr/lib/libproc.dylib").proc_pidpath(pid, buf, len(buf))
        return buf.value.decode() if n > 0 else ""

    def children(self, parent):
        return [(pid, cmd) for pid, ppid, cmd in self.ps() if ppid == parent]

    def launch_gui(self):
        env = {"HOME": self.home, "USER": os.environ.get("USER", ""), "LOGNAME": os.environ.get("USER", ""),
               "SHELL": "/bin/zsh", "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
               "TMPDIR": os.path.join(self.root, "tmp") + "/", "HIVETTY_SKIP_SHELL_PATH": "1"}
        subprocess.run(["/usr/bin/open", "-n", self.app, "--args", "-addr", "127.0.0.1:%d" % self.port,
                        "-repo", self.proj], env=env, check=True)
        return self.wait("界面进程启动", lambda: self.gui_pids(), 20)[0]

    def quit_gui(self):
        for pid in self.gui_pids():
            os.kill(pid, signal.SIGTERM)
        self.wait("界面进程退出", lambda: not self.gui_pids(), 15)

    def replace_bundle(self):
        """像应用更新那样把磁盘上的应用换成另一份文件（内容相同，文件是新的）。"""
        old = self.app + ".old"
        os.rename(self.app, old)
        shutil.copytree(self.src, self.app, symlinks=True)
        shutil.rmtree(old)

    def run_in_terminal(self, wid, shell_cmd, timeout=20):
        res = self.http("POST", "/api/v1/workspaces/%s/run" % wid,
                        {"shell_cmd": shell_cmd, "title": "smoke", "wait": True,
                         "timeout_seconds": timeout, "tail_lines": 40}, timeout=timeout + 10)
        return (res.get("output") or res.get("tail") or ""), res.get("exit_code")

    def counter_lines(self, wid):
        text = self.http("GET", "/api/v1/workspaces/%s/output?raw=1&bytes=400000" % wid)["text"]
        return [int(n) for n in re.findall(r"line (\d+)\r?\n", text)]

    # ---------- 步骤 ----------

    def step(self, title, fn):
        sys.stdout.write("· %s … " % title)
        sys.stdout.flush()
        try:
            detail = fn()
        except Failure as e:
            self.failed = self.reported = True
            print("失败\n    %s" % e)
            raise
        print("通过" + ("（%s）" % detail if detail else ""))

    def run(self):
        for d in (self.home, self.proj, os.path.join(self.root, "tmp")):
            os.makedirs(d)
        shutil.copytree(self.src, self.app, symlinks=True)
        with open(os.path.join(self.app, "Contents", "Info.plist"), "rb") as f:
            self.version = plistlib.load(f).get("CFBundleShortVersionString", "")
        print("应用 %s（v%s），现场目录 %s，端口 %d" % (self.src, self.version, self.root, self.port))
        if self.health():
            raise Failure("端口 %d 上已经有 daemon 在运行，换一个 --port" % self.port)

        state = {}

        def start():
            state["gui"] = self.launch_gui()
            h = self.wait("daemon 就绪", self.health, 90)
            if h.get("version") != self.version:
                raise Failure("daemon 报的版本是 %r，应用是 %r" % (h.get("version"), self.version))
            if not h.get("handoff"):
                raise Failure("daemon 没有报告支持不中断升级")
            state["daemon"] = h["pid"]
            return "daemon pid %d" % h["pid"]
        self.step("启动应用，daemon 就绪且版本一致", start)

        def launchd_owned():
            ppid = next((pp for pid, pp, _ in self.ps() if pid == state["daemon"]), -1)
            out = subprocess.run(["/bin/launchctl", "print", self.target], capture_output=True, text=True).stdout
            if ppid != 1 or "state = running" not in out:
                raise Failure("daemon 应由 launchd 托管：父进程是 %d，launchctl 输出里%s运行状态"
                              % (ppid, "有" if "state = running" in out else "没有"))
        self.step("daemon 由 launchd 托管，不是界面的子进程", launchd_owned)

        def workspace():
            ws = self.wait("界面自动开出默认工作区", lambda: self.http("GET", "/api/v1/workspaces"), 20)
            state["wid"] = ws[0]["id"]
            out, code = self.run_in_terminal(state["wid"], "echo smoke-$((6*7))")
            if "smoke-42" not in out or code != 0:
                raise Failure("终端里跑命令的输出不对：exit=%r output=%r" % (code, out[-200:]))
        self.step("默认工作区可用，终端能跑命令", workspace)

        def upgrade_in_place():
            wid = state["wid"]
            cmd = 'i=0; while :; do echo "line $i"; i=$((i+1)); sleep 0.01; done'
            self.http("POST", "/api/v1/workspaces/%s/input" % wid,
                      {"data": cmd + "\n", "text": cmd, "enter": True, "submit": True})
            before = self.wait("终端开始输出", lambda: len(self.counter_lines(wid)) >= 20 and self.counter_lines(wid), 15)
            shells = {pid for pid, _ in self.children(state["daemon"])}
            try:
                self.http("POST", "/api/v1/daemon/upgrade", {}, timeout=20)
            except (urllib.error.URLError, OSError, ValueError):
                pass  # 成功时 daemon 进程被替换，这次请求的连接会断
            h = self.wait("升级后 daemon 回来", self.health, 30)
            if h["pid"] != state["daemon"]:
                raise Failure("原地升级后 daemon 的进程号变了：%d → %d" % (state["daemon"], h["pid"]))
            gone = shells - {pid for pid, _ in self.children(state["daemon"])}
            if gone:
                raise Failure("升级后终端里的进程不见了：%s" % sorted(gone))
            after = self.wait("升级后终端继续输出",
                              lambda: (lambda n: n and n[-1] > before[-1] + 50 and n)(self.counter_lines(wid)), 20)
            gaps = [(a, b) for a, b in zip(after, after[1:]) if b != a + 1]
            if gaps:
                raise Failure("升级前后的输出不连续：%s" % gaps[:3])
            self.http("POST", "/api/v1/workspaces/%s/input" % wid, {"data": "\x03", "text": "\x03"})
            return "%d 个终端进程保留，输出连续到第 %d 行" % (len(shells), after[-1])
        self.step("daemon 原地升级：进程号不变，终端进程还在，输出不断", upgrade_in_place)

        def survives_quit():
            self.quit_gui()
            time.sleep(3)
            h = self.health()
            if not h or h["pid"] != state["daemon"]:
                raise Failure("退出界面后 daemon 不在了")
        self.step("退出界面后 daemon 存活", survives_quit)

        def auto_upgrade_after_replace():
            self.replace_bundle()
            if not self.wait("daemon 发现程序文件被换掉", lambda: (self.health() or {}).get("exe_changed"), 10):
                raise Failure("daemon 没有报告程序文件被换掉")
            if not self.program_file(state["daemon"]):
                raise Failure("应用的包被换掉后，系统找不到 daemon 的程序文件了：它的终端过几分钟会读不了「文稿」")
            state["gui"] = self.launch_gui()
            self.wait("界面启动后自动把 daemon 升级到磁盘上的程序",
                      lambda: (lambda h: h and not h.get("exe_changed") and h["pid"] == state["daemon"])(self.health()), 40)
        self.step("应用被替换后重开界面：daemon 自动原地升级", auto_upgrade_after_replace)

        def gui_alive():
            time.sleep(3)
            if state["gui"] not in self.gui_pids():
                raise Failure("界面进程启动后退出了")
            ws = self.http("GET", "/api/v1/workspaces")
            if not ws or ws[0]["id"] != state["wid"] or not ws[0].get("alive"):
                raise Failure("工作区没有保留下来：%r" % [(w["id"], w.get("alive")) for w in ws or []])
        self.step("界面保持运行，原来的工作区还在", gui_alive)

    def cleanup(self):
        try:
            for pid in self.gui_pids():
                os.kill(pid, signal.SIGTERM)
            subprocess.run(["/bin/launchctl", "bootout", self.target], capture_output=True)
            deadline = time.time() + 30
            while (self.health() or self.daemon_pid()) and time.time() < deadline:
                time.sleep(0.3)
            pid = self.daemon_pid()
            if pid:  # 没交给 launchd 的 daemon（这正是冒烟要抓的问题之一）
                os.kill(pid, signal.SIGTERM)
        finally:
            if self.failed or self.keep:
                print("现场保留在 %s" % self.root)
            else:
                shutil.rmtree(self.root, ignore_errors=True)


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("app", help="打包好的 Hivetty.app")
    ap.add_argument("--port", type=int, default=18491, help="测试 daemon 用的端口（默认 18491）")
    ap.add_argument("--keep", action="store_true", help="通过后也保留现场目录")
    args = ap.parse_args()
    if not os.path.isdir(os.path.join(args.app, "Contents", "MacOS")):
        sys.exit("%s 不是一个应用包" % args.app)
    smoke = Smoke(args.app, args.port, args.keep)
    try:
        smoke.run()
    except Failure as e:
        smoke.failed = True
        if not smoke.reported:
            print("失败：%s" % e)
        return 1
    finally:
        smoke.cleanup()
    print("全部通过")
    return 0


if __name__ == "__main__":
    sys.exit(main())
