# Hivetty 用它托住 SSH 终端：断线后任务接着跑，连回来接着看。只用标准库，Python 3.6 起可用。
#   attach <会话> <找不到旧会话时的提示> <命令…>    接上会话，没有就新开
#   kill <会话>                                      结束会话
import copy
import errno
import fcntl
import os
import pty
import re
import select
import signal
import socket
import stat
import struct
import sys
import termios
import time
import tty

RING = 3 << 18           # 重放的输出量。最多攒到 1.25 倍才裁，加起来要小于本机终端留的 1 MB
QUEUE = 1 << 18          # 连接积压超过这么多就先不读新的输出
STALL = 5                # 连接这么久不收数据，就不再等它
EXPIRE = 7 * 24 * 3600   # 没人连着超过这么久就结束
CANNOT_START = 213       # 退回普通终端

SEQ = re.compile(
    rb"\x1b\[([<-?]?)([0-9;:]*)([ -/]*)([@-~])"
    rb"|\x1b\]([0-9]*)([^\x07\x1b]*)(?:\x07|\x1b\\)"
    rb"|\x1b([P_^X])[^\x1b]*(?:\x1b(?!\\)[^\x1b]*)*\x1b\\"
    rb"|\x1b([c=>])|[\x05\x07]")
PARTIAL = re.compile(rb"\x1b(?:\[[0-?]*[ -/]*|\][^\x07\x1b]*\x1b?|[ -/]+|[P_^X][^\x1b]*(?:\x1b(?!\\)[^\x1b]*)*)?\Z")
ALT = (47, 1047, 1049)


class State:
    """被丢弃的输出留下的终端状态，重放时要补上。"""

    def __init__(self):
        self.reset()
        self.status = {}

    def reset(self):
        self.modes = {}
        self.keys = {False: [0], True: [0]}  # kitty 键盘协议，主屏和全屏各一个栈
        self.misc = {}

    def alt(self):
        return any(self.modes.get(m) for m in ALT)

    def feed(self, data):
        """记下 data 里的状态变化，返回末尾没收完的序列。"""
        for m in SEQ.finditer(data):
            priv, args, inter, final, osc, body, _, esc = m.groups()
            if final:
                self.csi(m.group(), priv, args, inter, final)
            elif osc == b"7501":
                self.report(body[1:])
            elif osc in (b"0", b"2"):
                self.misc["title"] = m.group()
            elif esc == b"c":
                self.reset()
            elif esc:
                self.misc["keypad"] = m.group()
        m = PARTIAL.search(data, max(0, len(data) - 65536))
        return m.group() if m else b""

    def csi(self, seq, priv, args, inter, final):
        nums = [int(n) if n else 0 for n in re.split(b"[;:]", args)]
        if priv == b"?" and final in b"hl" and not inter:
            for n in nums:
                if n != 2026:
                    self.modes.pop(n, None)
                    self.modes[n] = final == b"h"
        elif final == b"u" and priv in (b"<", b">", b"="):
            stack = self.keys[self.alt()]
            if priv == b">":
                stack.append(nums[0])
                del stack[:-32]
            elif priv == b"<":
                del stack[-(nums[0] or 1):]
                if not stack:
                    stack.append(0)
            else:
                how = nums[1] if len(nums) > 1 else 1
                old = stack[-1]
                stack[-1] = old | nums[0] if how == 2 else old & ~nums[0] if how == 3 else nums[0]
        elif final == b"m" and priv == b">":
            self.misc["modkeys"] = seq
        elif final == b"q" and inter == b" ":
            self.misc["cursor"] = seq
        elif final == b"p" and inter == b"!":
            self.reset()

    def report(self, body):
        kv = dict(p.split(b"=", 1) for p in body.split(b":") if b"=" in p)
        sid = kv.get(b"id", b"")
        if kv.get(b"state") == b"clear":
            for k in list(self.status):
                if not sid or k == sid or k.startswith(sid + b"/"):
                    del self.status[k]
        elif b"state" in kv:
            self.status.pop(sid, None)
            self.status[sid] = body

    def restore(self):
        def stack(alt):
            s = self.keys[alt]
            return (b"\x1b[=%d;1u" % s[0] if s[0] else b"") + b"".join(b"\x1b[>%du" % n for n in s[1:])

        out = stack(False)
        for n, on in self.modes.items():
            if n not in ALT:
                out += b"\x1b[?%d%s" % (n, b"h" if on else b"l")
        for n in ALT:
            if self.modes.get(n):
                out += b"\x1b[?%dh" % n + stack(True)
                break
        return out + b"".join(self.misc.values())


def quiet(m):
    """重放时去掉有副作用的序列：终端查询、通知、响铃、剪贴板。状态另外发。"""
    priv, args, inter, final, osc, body, string, esc = m.groups()
    if final:
        query = (final in b"cnx" or inter + final == b"$p" or priv + final in (b">q", b"?u", b"?S")
                 or final == b"t" and args.split(b";")[0] in (b"11", b"13", b"14", b"15", b"16", b"18", b"19", b"20", b"21"))
        return b"" if query else m.group()
    if osc is not None:
        drop = osc in (b"7501", b"9", b"777", b"99", b"52", b"1337") or body.endswith(b"?")
        return b"" if drop else m.group()
    return m.group() if esc else b""


class Server:
    def __init__(self, listener, path, mark, argv, attrs, note):
        self.listener, self.path, self.mark, self.argv, self.attrs = listener, path, mark, argv, attrs
        self.state, self.carry, self.ring, self.cut = State(), b"", bytearray(note), False
        self.pid = self.master = None
        self.code = None
        self.size = None
        self.resize_at = 0
        self.typed = bytearray()
        self.peer = None
        self.detached = time.monotonic()
        self.drop()

    def drop(self):
        if self.peer:
            self.peer.close()
            self.detached = time.monotonic()
        self.peer, self.client, self.hello, self.inbox = None, 0, False, bytearray()
        self.queue, self.queued, self.sent, self.lag, self.moved = [], 0, 0, False, time.monotonic()

    def push(self, kind, data=b""):
        if not self.queue:
            self.moved = time.monotonic()
        for i in range(0, len(data) or 1, 16384):
            part = data[i:i + 16384]
            self.queue.append(kind + struct.pack(">I", len(part)) + bytes(part))
            self.queued += len(part) + 5

    def replay(self):
        now = copy.deepcopy(self.state)
        now.feed(self.carry + bytes(self.ring))
        out = b"\x1bc\x1b[H\x1b[2J\x1b[3J"
        for body in now.status.values():
            out += b"\x1b]7501;" + body + b":replay=1\x07"
        text = self.carry + bytes(self.ring)
        while text and 0x80 <= text[0] < 0xC0:
            text = text[1:]
        self.push(b"o", out + self.state.restore() + SEQ.sub(quiet, text))
        if self.cut and self.size and self.size[0] > 2 and self.code is None:
            # 开头的输出丢掉了，画面可能不全：让程序以为窗口变了一下，自己重画。
            self.winsize((self.size[0] - 1,) + self.size[1:])
            self.resize_at = time.monotonic() + 0.15

    def winsize(self, size):
        if self.master is not None:
            fcntl.ioctl(self.master, termios.TIOCSWINSZ, struct.pack("HHHH", *size))

    def start(self):
        self.pid, self.master = pty.fork()
        if self.pid == 0:
            try:
                for sig in (signal.SIGPIPE, signal.SIGXFSZ, signal.SIGINT, signal.SIGHUP, signal.SIGTERM, signal.SIGCHLD):
                    signal.signal(sig, signal.SIG_DFL)
                termios.tcsetattr(0, termios.TCSANOW, self.attrs)
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", *self.size))
                os.environ["SSH_TTY"] = os.ttyname(0)
                os.execvp(self.argv[0], self.argv)
            finally:
                os._exit(127)
        os.set_blocking(self.master, False)

    def output(self, data):
        self.ring += data
        if len(self.ring) > RING + (RING >> 2):
            n = len(self.ring) - RING
            self.carry = self.state.feed(self.carry + bytes(self.ring[:n]))
            del self.ring[:n]
            self.cut = True
        if self.peer and self.hello and not self.lag:
            self.push(b"o", data)

    def read(self):
        """读一次输出，读不到了返回 False。"""
        if self.master is None:
            return False
        try:
            data = os.read(self.master, 65536)
        except OSError as e:
            if e.errno in (errno.EAGAIN, errno.EINTR):
                return False
            data = b""
        if data:
            self.output(data)
            return True
        os.close(self.master)
        self.master = None
        return False

    def frame(self, kind, data):
        if kind == b"k":
            self.end(True)
        elif kind == b"p":
            self.client = struct.unpack(">I", data)[0]
        elif kind == b"w":
            self.size = struct.unpack("HHHH", data)
            self.resize_at = 0
            if self.pid is None:
                self.start()
            self.winsize(self.size)
            if not self.hello:
                self.hello = True
                if self.ring:
                    self.replay()
                if self.code is not None:
                    self.push(b"x", bytes([self.code]))
        elif kind == b"i":
            self.typed += data

    def end(self, asked=False):
        if self.pid and self.code is None:
            groups = {self.pid}
            try:
                groups.add(os.tcgetpgrp(self.master))
            except (OSError, TypeError):
                pass
            for sig, wait in ((signal.SIGHUP, 3), (signal.SIGKILL, 1)):
                for g in groups:
                    try:
                        os.killpg(g, sig)
                    except OSError:
                        pass
                until = time.monotonic() + wait
                while self.code is None and time.monotonic() < until:
                    self.read()
                    self.reap()
                    time.sleep(0.02)
        self.quit(asked)

    def quit(self, asked=True):
        """asked 为假时（关机、过期）留着 mark，下次连上来能说明旧会话不在了。"""
        for p in (self.path, self.path[:-5] + ".agent") + ((self.mark,) if asked else ()):
            unlink(p)
        self.drop()
        os._exit(0)

    def reap(self):
        if self.pid and self.code is None:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                for _ in range(256):  # 收完剩下的输出；后台进程可能一直在写，不能等它
                    if not self.read():
                        break
                if self.master is not None:
                    os.close(self.master)
                    self.master = None
                self.code = os.WEXITSTATUS(status) if os.WIFEXITED(status) else 128 + os.WTERMSIG(status)
                if self.peer and self.hello:
                    if self.lag:
                        self.lag = False
                        self.replay()
                    self.push(b"x", bytes([self.code]))

    def flush(self):
        try:
            n = self.peer.send(self.queue[0][self.sent:])
        except BlockingIOError:
            return
        except OSError:
            self.drop()
            return
        self.sent += n
        self.queued -= n
        self.moved = time.monotonic()
        if self.sent < len(self.queue[0]):
            return
        kind = self.queue.pop(0)[:1]
        self.sent = 0
        if kind == b"x":
            self.quit()
        if self.lag and not self.queue:
            self.lag = False
            self.replay()

    def receive(self):
        try:
            data = self.peer.recv(65536)
        except BlockingIOError:
            return
        except OSError:
            data = b""
        if not data:
            self.drop()
            return
        self.inbox += data
        while len(self.inbox) >= 5:
            n = struct.unpack(">I", self.inbox[1:5])[0]
            if len(self.inbox) < 5 + n:
                break
            kind, body = bytes(self.inbox[:1]), bytes(self.inbox[5:5 + n])
            del self.inbox[:5 + n]
            self.frame(kind, body)

    def accept(self):
        peer, _ = self.listener.accept()
        if self.peer:
            # 旧客户端多半卡在往断掉的连接里写，等不到它自己退出。连接没断开，进程号就还是它的。
            if self.client:
                try:
                    os.kill(self.client, signal.SIGHUP)
                except OSError:
                    pass
            self.drop()
        peer.setblocking(False)
        self.peer = peer

    def run(self):
        wake, poke = os.pipe()
        os.set_blocking(wake, False)
        os.set_blocking(poke, False)
        signal.set_wakeup_fd(poke)
        signal.signal(signal.SIGCHLD, lambda *_: None)
        signal.signal(signal.SIGHUP, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, lambda *_: self.end())
        touched = time.monotonic()
        while True:
            now = time.monotonic()
            if self.queue and not self.lag and now - self.moved > STALL:
                self.lag = True
                keep = self.queue[:1] if self.sent else []
                self.queue, self.queued = keep, sum(map(len, keep)) - self.sent
            if self.resize_at and now >= self.resize_at:
                self.resize_at = 0
                self.winsize(self.size)
            if not self.peer and now - self.detached > EXPIRE:
                self.end()
            if now - touched > 3600:  # 免得被清理 /tmp 的任务删掉
                touched = now
                for p in (self.path, self.mark):
                    try:
                        os.utime(p)
                    except OSError:
                        pass
            r, w = [self.listener, wake], []
            if self.master is not None and (self.lag or self.queued < QUEUE):
                r.append(self.master)
            if self.typed and self.master is not None:
                w.append(self.master)
            if self.peer:
                if len(self.typed) < QUEUE:
                    r.append(self.peer)
                if self.queue or self.lag:
                    w.append(self.peer)
            wait = 0.05 if self.resize_at else 1 if self.queue else 60
            r, w, _ = select.select(r, w, [], wait)
            if wake in r:
                os.read(wake, 4096)
            self.reap()
            if self.master in r:
                self.read()
            if self.master is not None and self.master in w:
                try:
                    del self.typed[:os.write(self.master, self.typed[:4096])]
                except OSError as e:
                    if e.errno != errno.EAGAIN:
                        self.typed.clear()
            if self.peer in w:
                if self.queue:
                    self.flush()
                else:
                    self.lag = False
                    self.replay()
            if self.peer in r:
                self.receive()
            if self.listener in r:
                self.accept()


def unlink(p):
    try:
        os.unlink(p)
    except OSError:
        pass


def paths(name):
    if not re.match(r"[a-z0-9-]{4,40}\Z", name):
        raise ValueError(name)
    base = "/tmp/hivetty-%d" % os.getuid()
    try:
        os.mkdir(base, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(base)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o77:
        raise PermissionError(base)
    return os.path.join(base, name), os.path.join(os.path.expanduser("~"), ".cache/hivetty/sessions", name)


def connect(base):
    s = socket.socket(socket.AF_UNIX)
    try:
        s.connect(base + ".sock")
        return s
    except OSError:
        s.close()
        return None


def open_session(name, note, argv):
    base, mark = paths(name)
    agent = os.environ.get("SSH_AUTH_SOCK")
    link = base + ".agent"
    if agent and agent != link:  # 每次连上来的 ssh-agent 地址都不一样，用固定的链接指过去
        unlink(link + "~")
        os.symlink(agent, link + "~")
        os.rename(link + "~", link)
        os.environ["SSH_AUTH_SOCK"] = link
    lock = os.open(os.path.join(os.path.dirname(base), ".lock"), os.O_CREAT | os.O_RDWR, 0o600)
    fcntl.flock(lock, fcntl.LOCK_EX)
    peer = connect(base)
    if not peer:
        attrs = termios.tcgetattr(0)
        lost = os.path.exists(mark)
        try:
            os.makedirs(os.path.dirname(mark), 0o700, exist_ok=True)
            for f in os.scandir(os.path.dirname(mark)):
                if time.time() - f.stat().st_mtime > 4 * EXPIRE:
                    unlink(f.path)
            open(mark, "w").close()
        except OSError:
            pass
        unlink(base + ".sock")
        listener = socket.socket(socket.AF_UNIX)
        listener.bind(base + ".sock")
        listener.listen(4)
        if os.fork() == 0:
            try:
                os.close(lock)
                os.setsid()
                null = os.open(os.devnull, os.O_RDWR)
                for fd in (0, 1, 2):
                    os.dup2(null, fd)
                text = b"\x1b[2m" + os.fsencode(note) + b"\x1b[0m\r\n" if lost else b""
                Server(listener, base + ".sock", mark, argv, attrs, text).run()
            finally:
                os._exit(1)
        listener.close()
        peer = connect(base)
    os.close(lock)
    return peer


def attach(peer):
    wake, poke = os.pipe()
    os.set_blocking(poke, False)
    signal.signal(signal.SIGWINCH, lambda *_: os.write(poke, b"w"))
    saved = termios.tcgetattr(0)
    tty.setraw(0, termios.TCSANOW)

    def send(kind, data):
        peer.sendall(kind + struct.pack(">I", len(data)) + data)

    def resized():
        size = fcntl.ioctl(0, termios.TIOCGWINSZ, bytes(8))
        send(b"w", size if any(size[:4]) else struct.pack("HHHH", 24, 80, 0, 0))

    code, buf = 1, bytearray()
    try:
        send(b"p", struct.pack(">I", os.getpid()))
        resized()
        while True:
            r, _, _ = select.select([0, wake, peer], [], [])
            if wake in r:
                os.read(wake, 64)
                resized()
            if 0 in r:
                data = os.read(0, 16384)
                if not data:
                    return 1
                send(b"i", data)
            if peer in r:
                data = peer.recv(16384)
                if not data:
                    return code
                buf += data
                while len(buf) >= 5:
                    n = struct.unpack(">I", buf[1:5])[0]
                    if len(buf) < 5 + n:
                        break
                    kind, body = bytes(buf[:1]), memoryview(bytes(buf[5:5 + n]))
                    del buf[:5 + n]
                    while kind == b"o" and body:
                        body = body[os.write(1, body):]
                    if kind == b"x":
                        return min(body[0], 254)  # 255 是 ssh 自己断线用的
    except OSError:
        return code
    finally:
        try:
            termios.tcsetattr(0, termios.TCSANOW, saved)
        except termios.error:
            pass


def main(args):
    if args[0] == "kill":
        base, mark = paths(args[1])
        peer = connect(base)
        if peer:
            peer.settimeout(8)
            try:
                peer.sendall(b"k\0\0\0\0")
                peer.recv(1)
            except OSError:
                pass
        unlink(mark)
        return 0
    try:
        peer = open_session(args[1], args[2], args[3:])
        if not peer:
            return CANNOT_START
    except (OSError, ValueError, termios.error):
        return CANNOT_START
    return attach(peer)


sys.exit(main(sys.argv[2:]))
