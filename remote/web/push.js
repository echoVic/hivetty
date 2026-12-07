'use strict';
// 推送通知在手机这一侧的逻辑（设计见 docs/superpowers/specs/2026-12-05-phone-push-design.md §6、§7）。
//
// 页面和 Service Worker（sw.js）都加载这个文件，所以加载时不碰 window、document：
// 要用浏览器接口的函数都把 window 当参数传进来。前半部分是纯逻辑，remote/testdata/push_check.js 用 node 检查。
(function (root) {
  const ENABLED = 'hv.push', KEYS = 'hv.push.keys', ICON = 'icon-192.png';

  function fromB64(s) {
    const bin = atob(String(s).replace(/-/g, '+').replace(/_/g, '/'));
    return Uint8Array.from(bin, (ch) => ch.charCodeAt(0));
  }

  function toB64(bytes) {
    let bin = '';
    for (const b of bytes) bin += String.fromCharCode(b);
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  const str = (v) => (typeof v === 'string' ? v : '');

  // notification 把 daemon 推来的内容变成一条系统通知。t、td 是 i18n.js 的两个翻译函数。
  // 内容看不懂时也给出一条：浏览器要求每条推送都显示通知。
  function notification(p, t, td) {
    if (!p || typeof p !== 'object' || p.v !== 1 || typeof p.mac !== 'string') {
      return { title: 'Hivetty', options: { body: t('Hivetty 有新动态'), icon: ICON, data: {} } };
    }
    const name = str(p.name) || 'Hivetty', agent = td(str(p.agent)), wid = str(p.wid);
    const fallback = p.kind === 'waiting' ? t('等你确认') : p.kind === 'done' ? t('已完成') : '';
    return {
      title: agent ? name + ' · ' + agent : name,
      // tag 相同的新通知替换旧的：同一个工作区只留最新一条；renotify 让替换时照样提醒。
      options: { body: td(str(p.text)) || fallback, tag: p.mac + ':' + wid, renotify: true, icon: ICON, data: { mac: p.mac, wid: wid } },
    };
  }

  // parsePairLink 解析粘贴进来的配对链接。不是配对链接返回 null；属于别的网址（另一个中继）返回 { other: true }：
  // 配对信息按网址分开存，在这个页面里配不了别的中继上的 Mac。
  function parsePairLink(text, origin) {
    let u;
    try { u = new URL(String(text || '').trim()); } catch (e) { return null; }
    const q = new URLSearchParams(u.hash.slice(1));
    const code = q.get('pair'), pk = q.get('pk');
    if (!code || !pk) return null;
    if (u.origin !== origin) return { other: true };
    return { code: code, pk: pk, room: q.get('room') || '' };
  }

  // 点通知打开的地址：#open=<Mac 的房间号>:<工作区>。房间号是 base64url，里面没有冒号。
  const openHash = (d) => '#open=' + encodeURIComponent(d.mac) + ':' + encodeURIComponent(d.wid || '');

  function parseOpen(hash) {
    const m = /^#open=([^:]+):(.*)$/.exec(hash || '');
    if (!m) return null;
    try { return { mac: decodeURIComponent(m[1]), wid: decodeURIComponent(m[2]) }; } catch (e) { return null; }
  }

  // status 决定设置页「通知」区块显示哪一种情况，env 见下面的 env()。
  function status(env) {
    if (!env.secure || !env.relay) return 'insecure';
    if (env.ios && !env.standalone) return 'ios-install';
    if (!env.supported || !env.feature) return 'unsupported';
    if (env.permission === 'denied') return 'denied';
    return 'ready';
  }

  function enabled(store) {
    try { return store.getItem(ENABLED) === '1'; } catch (e) { return false; }
  }

  function setEnabled(store, on) {
    try { if (on) store.setItem(ENABLED, '1'); else store.removeItem(ENABLED); } catch (e) { /* ignore */ }
  }

  // vapidKeys 把 WebCrypto 导出的 P-256 私钥（JWK）换成 daemon 要的格式：
  // 公钥是 65 字节的未压缩点（0x04 ‖ x ‖ y），私钥是 32 字节的 d，都是 base64url。
  function vapidKeys(jwk) {
    const x = fromB64(jwk.x), y = fromB64(jwk.y), pub = new Uint8Array(65);
    pub[0] = 4;
    pub.set(x, 1);
    pub.set(y, 33);
    return { public: toB64(pub), private: toB64(fromB64(jwk.d)) };
  }

  // ---------- 以下要用浏览器接口 ----------

  // env 收集 status 要看的东西。feature：这台 Mac 声明了 push；relay：当前是经中继连的。
  function env(win, feature, relay) {
    const nav = win.navigator, ua = nav.userAgent || '';
    return {
      secure: !!win.isSecureContext, relay: !!relay, feature: !!feature,
      supported: 'serviceWorker' in nav && 'PushManager' in win && 'Notification' in win,
      // iPadOS 的 Safari 自称 Mac，靠触摸点数认出来。
      ios: /iPhone|iPad|iPod/.test(ua) || (nav.platform === 'MacIntel' && nav.maxTouchPoints > 1),
      standalone: nav.standalone === true || !!(win.matchMedia && win.matchMedia('(display-mode: standalone)').matches),
      permission: 'Notification' in win ? win.Notification.permission : 'default',
    };
  }

  // start 在页面加载时注册 Service Worker。直连（http://IP）不是安全上下文，浏览器不给注册。
  function start(win) {
    if (win.isSecureContext && 'serviceWorker' in win.navigator) win.navigator.serviceWorker.register('sw.js').catch(() => {});
  }

  // keys 取出这部手机的签名密钥，没有就生成一对存起来。所有配对的 Mac 共用这一对：
  // 一个网址只能有一份推送订阅，订阅绑定着签名公钥。
  async function keys(win) {
    const store = win.localStorage;
    let jwk = null;
    try { jwk = JSON.parse(store.getItem(KEYS) || 'null'); } catch (e) { jwk = null; }
    if (!jwk || !jwk.x || !jwk.y || !jwk.d) {
      const pair = await win.crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign']);
      const full = await win.crypto.subtle.exportKey('jwk', pair.privateKey);
      jwk = { kty: full.kty, crv: full.crv, x: full.x, y: full.y, d: full.d };
      store.setItem(KEYS, JSON.stringify(jwk));
    }
    return vapidKeys(jwk);
  }

  // params 给出 push.register 的参数。已有订阅就用它；没有时 create 为真并且用户已经允许通知才新订一份，
  // 否则返回 null。订阅绑定的签名公钥和现在的对不上（比如清过网站数据）时退掉重订。
  async function params(win, create) {
    await win.navigator.serviceWorker.register('sw.js');
    const reg = await win.navigator.serviceWorker.ready;
    const k = await keys(win);
    let sub = await reg.pushManager.getSubscription();
    const bound = sub && sub.options && sub.options.applicationServerKey;
    if (bound && toB64(new Uint8Array(bound)) !== k.public) {
      await sub.unsubscribe();
      sub = null;
    }
    if (!sub) {
      if (!create || win.Notification.permission !== 'granted') return null;
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: fromB64(k.public) });
    }
    const j = sub.toJSON();
    return { endpoint: j.endpoint, p256dh: j.keys.p256dh, auth: j.keys.auth, vapid_public: k.public, vapid_private: k.private };
  }

  async function unsubscribe(win) {
    const reg = await win.navigator.serviceWorker.getRegistration();
    const sub = reg && (await reg.pushManager.getSubscription());
    if (sub) await sub.unsubscribe();
  }

  root.HVPush = {
    notification: notification, parsePairLink: parsePairLink, openHash: openHash, parseOpen: parseOpen,
    status: status, enabled: enabled, setEnabled: setEnabled, vapidKeys: vapidKeys,
    env: env, start: start, params: params, unsubscribe: unsubscribe,
  };
})(typeof globalThis !== 'undefined' ? globalThis : this);
