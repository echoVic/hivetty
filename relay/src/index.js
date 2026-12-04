// Hivetty 中继：让手机在任何网络下都能连到自己 Mac 上的 Hivetty。
//
// daemon 主动连到一个「房间」，手机打开本站的页面后连进同一个房间，这里在两者之间原样转发。
// 手机和 daemon 之间是端到端加密的（Noise NK），中继只看得到密文，也不保存任何东西。
// daemon 一侧的实现在 remote/relay.go，帧格式和关闭码必须与它保持一致。
import { DurableObject } from "cloudflare:workers";

// daemon 那条连接上的帧：[1 字节类型][4 字节连接号，大端][载荷]
const FRAME_OPEN = 1; // 中继 → daemon：有手机连进来
const FRAME_DATA = 2; // 双向：载荷是手机那条连接上的一个二进制消息
const FRAME_CLOSE = 3; // 双向：这条连接结束
const HEADER = 5;

const MAX_CLIENTS = 16;
const MAX_PACKET = 60000 + 1 + 16; // 一块明文 + 标志字节 + AEAD 标签

const CLOSE_REPLACED = 4000; // 同一个房间来了新的 daemon 连接
const CLOSE_DAEMON_OFFLINE = 4001; // 这台 Mac 现在没连着中继
const CLOSE_BY_DAEMON = 4002; // daemon 主动断开了这台手机
const CLOSE_ROOM_FULL = 4003;

const ROUTE = /^\/v1\/(daemon|client)\/([A-Za-z0-9_-]{43})$/;
const OPEN = 1; // WebSocket.readyState

const encoder = new TextEncoder();

async function sha256(text) {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", encoder.encode(text)));
}

function base64url(bytes) {
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

// 先各自取哈希再比较，长度固定，比较耗时不泄露内容。
async function sameSecret(a, b) {
  const [x, y] = await Promise.all([sha256(a), sha256(b)]);
  return crypto.subtle.timingSafeEqual(x, y);
}

// daemon 要认领房间，必须出示房间密钥：房间号就是它的 SHA-256。手机只知道房间号，冒充不了 daemon。
// 部署时如果设置了 ACCESS_KEY，还要带上它，免得别人拿你的中继给自己用。
async function daemonAllowed(request, env, room) {
  const auth = request.headers.get("Authorization") || "";
  if (!auth.startsWith("Bearer ")) return false;
  if (base64url(await sha256(auth.slice(7))) !== room) return false;
  if (env.ACCESS_KEY) return sameSecret(request.headers.get("X-Relay-Key") || "", env.ACCESS_KEY);
  return true;
}

function withSecurityHeaders(response, url) {
  const out = new Response(response.body, response);
  const ws = (url.protocol === "https:" ? "wss://" : "ws://") + url.host;
  out.headers.set(
    "Content-Security-Policy",
    `default-src 'self'; connect-src 'self' ${ws}; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`,
  );
  out.headers.set("X-Content-Type-Options", "nosniff");
  out.headers.set("Referrer-Policy", "no-referrer");
  out.headers.set("Cache-Control", "no-cache");
  if (url.protocol === "https:") out.headers.set("Strict-Transport-Security", "max-age=31536000");
  return out;
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (request.method === "GET" && url.pathname === "/v1/version") {
      // 一键部署时写入的 Hivetty 版本，daemon 据此判断要不要更新中继。手动部署的没有这个变量，返回空字符串。
      return Response.json({ version: env.HIVETTY_VERSION || "" }, { headers: { "Cache-Control": "no-store" } });
    }
    const route = url.pathname.match(ROUTE);
    if (route) {
      const [, role, room] = route;
      if ((request.headers.get("Upgrade") || "").toLowerCase() !== "websocket") {
        return new Response("需要 WebSocket", { status: 426 });
      }
      if (role === "daemon") {
        if (!(await daemonAllowed(request, env, room))) return new Response("unauthorized", { status: 401 });
      } else {
        // 浏览器发起的连接一定带 Origin：只接受本站页面，别的网站不能借用户的浏览器占用房间。
        const origin = request.headers.get("Origin");
        if (origin && origin !== url.origin) return new Response("forbidden", { status: 403 });
      }
      return env.ROOMS.getByName(room).fetch(request);
    }
    if (url.pathname.startsWith("/v1/")) return new Response("not found", { status: 404 });
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("method not allowed", { status: 405 });
    }
    return withSecurityHeaders(await env.ASSETS.fetch(request), url);
  },
};

function frame(kind, id, payload) {
  const out = new Uint8Array(HEADER + (payload ? payload.byteLength : 0));
  out[0] = kind;
  new DataView(out.buffer).setUint32(1, id);
  if (payload) out.set(new Uint8Array(payload), HEADER);
  return out;
}

function send(ws, data) {
  try {
    ws.send(data);
    return true;
  } catch {
    return false;
  }
}

function close(ws, code, reason) {
  try {
    ws.close(code, reason);
  } catch {
    // 已经关了
  }
}

// Room 是一台 Mac 的房间。它不保存任何状态：谁连着、各自是什么身份，都记在连接自己的标签和
// 附件上，所以空闲时可以休眠（WebSocket Hibernation），连接照样保持，也不计时长。
export class Room extends DurableObject {
  daemon() {
    return this.ctx.getWebSockets("daemon").find((ws) => ws.readyState === OPEN);
  }

  dropClients(code, reason) {
    for (const ws of this.ctx.getWebSockets("client")) {
      ws.serializeAttachment({ ...ws.deserializeAttachment(), quiet: true });
      close(ws, code, reason);
    }
  }

  // 立刻以指定的关闭码拒绝一条连接。先接受再关闭，浏览器才拿得到关闭码。
  refuse(code, reason) {
    const [client, server] = Object.values(new WebSocketPair());
    server.accept();
    server.close(code, reason);
    return new Response(null, { status: 101, webSocket: client });
  }

  async fetch(request) {
    const role = new URL(request.url).pathname.split("/")[2];
    if (role === "daemon") {
      for (const old of this.ctx.getWebSockets("daemon")) close(old, CLOSE_REPLACED, "replaced");
      // 手机上的会话密钥在旧的 daemon 连接那头，换了连接就都作废了，让它们重新握手。
      this.dropClients(CLOSE_DAEMON_OFFLINE, "daemon offline");
      const [client, server] = Object.values(new WebSocketPair());
      this.ctx.acceptWebSocket(server, ["daemon"]);
      server.serializeAttachment({ role: "daemon" });
      return new Response(null, { status: 101, webSocket: client });
    }

    const daemon = this.daemon();
    if (!daemon) return this.refuse(CLOSE_DAEMON_OFFLINE, "daemon offline");
    if (this.ctx.getWebSockets("client").length >= MAX_CLIENTS) return this.refuse(CLOSE_ROOM_FULL, "room full");
    let id;
    do {
      id = crypto.getRandomValues(new Uint32Array(1))[0];
    } while (id === 0 || this.ctx.getWebSockets("c:" + id).length > 0);
    const [client, server] = Object.values(new WebSocketPair());
    this.ctx.acceptWebSocket(server, ["client", "c:" + id]);
    server.serializeAttachment({ role: "client", id });
    send(daemon, frame(FRAME_OPEN, id));
    return new Response(null, { status: 101, webSocket: client });
  }

  webSocketMessage(ws, message) {
    if (typeof message === "string") return; // 协议里只有二进制消息
    const who = ws.deserializeAttachment() || {};
    if (who.role === "client") {
      const daemon = this.daemon();
      if (!daemon) return close(ws, CLOSE_DAEMON_OFFLINE, "daemon offline");
      if (message.byteLength > MAX_PACKET) return close(ws, 1009, "too large");
      send(daemon, frame(FRAME_DATA, who.id, message));
      return;
    }
    if (who.role !== "daemon" || message.byteLength < HEADER) return;
    const view = new DataView(message);
    const [target] = this.ctx.getWebSockets("c:" + view.getUint32(1));
    if (!target) return;
    switch (view.getUint8(0)) {
      case FRAME_DATA:
        send(target, message.slice(HEADER));
        break;
      case FRAME_CLOSE:
        // 是 daemon 要断开它，等它真的断开时不用再回头通知 daemon。
        target.serializeAttachment({ ...target.deserializeAttachment(), quiet: true });
        close(target, CLOSE_BY_DAEMON, "closed by daemon");
        break;
    }
  }

  gone(ws) {
    const who = ws.deserializeAttachment() || {};
    if (who.role === "daemon") {
      // 被新连接顶替的旧连接不算掉线，手机们已经在顶替时处理过了。
      const replaced = this.ctx.getWebSockets("daemon").some((other) => other !== ws && other.readyState === OPEN);
      if (!replaced) this.dropClients(CLOSE_DAEMON_OFFLINE, "daemon offline");
    } else if (who.role === "client" && !who.quiet) {
      const daemon = this.daemon();
      if (daemon) send(daemon, frame(FRAME_CLOSE, who.id));
    }
  }

  webSocketClose(ws, code, reason) {
    this.gone(ws);
    // 回一个 close 帧完成关闭握手；不能原样带回的关闭码（1005、1006 等）就不带。
    if (code >= 1000 && code < 5000 && ![1004, 1005, 1006, 1015].includes(code)) close(ws, code, reason);
    else close(ws);
  }

  webSocketError(ws) {
    this.gone(ws);
    close(ws, 1011, "error");
  }
}
