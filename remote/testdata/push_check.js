'use strict';
// 由 TestWebPushHelpers 启动：检查网页端推送相关的纯逻辑（remote/web/push.js）。
// 用法：node push_check.js <push.js 的路径>；全部通过时输出一行「OK <签名公钥> <签名私钥>」，
// Go 那边再核对这对密钥是 daemon 认的格式。
const assert = require('assert');
const { webcrypto } = require('crypto');
require(process.argv[2]);
const P = globalThis.HVPush;

// t 给文字加上方括号、td 加上尖括号，方便看出哪些文字经过了哪一个。
const t = (s) => '[' + s + ']', td = (s) => (s ? '<' + s + '>' : s);

// 通知的标题是「工作区名 · agent」，正文是 daemon 给的那句话；同一个工作区的通知用同一个 tag，新的替换旧的。
assert.deepStrictEqual(P.notification({ v: 1, mac: 'room1', wid: 'ws-1', name: '修复登录', agent: 'Claude Code', kind: 'waiting', text: '等待权限确认: Bash' }, t, td), {
  title: '修复登录 · <Claude Code>',
  options: { body: '<等待权限确认: Bash>', tag: 'room1:ws-1', renotify: true, icon: 'icon-192.png', data: { mac: 'room1', wid: 'ws-1' } },
});
// 没有正文时按 kind 给一句话；没有 agent 时标题只有名字。
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'waiting', text: '' }, t, td).options.body, '[等你确认]');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'done', text: '' }, t, td).options.body, '[已完成]');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 'w', name: 'n', agent: '', kind: 'notify', text: '' }, t, td).options.body, '');
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: '', name: 'Hivetty', kind: 'notify', text: 'x' }, t, td).title, 'Hivetty');
// 内容看不懂也要显示一条通知：浏览器要求每条推送都显示。
for (const bad of [null, 'x', {}, { v: 2, mac: 'r' }, { v: 1 }]) {
  assert.deepStrictEqual(P.notification(bad, t, td), { title: 'Hivetty', options: { body: '[Hivetty 有新动态]', icon: 'icon-192.png', data: {} } });
}
// 字段类型不对时当作没有，不抛错。
assert.strictEqual(P.notification({ v: 1, mac: 'r', wid: 7, name: {}, agent: [], text: 3 }, t, td).title, 'Hivetty');

// 粘贴的配对链接：只取片段里的 pair、pk、room；必须和当前页面同一个来源。
const origin = 'https://relay.example.com';
assert.deepStrictEqual(P.parsePairLink('  https://relay.example.com/#pair=CODE&pk=PK&room=ROOM \n', origin), { code: 'CODE', pk: 'PK', room: 'ROOM' });
assert.deepStrictEqual(P.parsePairLink('https://relay.example.com/#pair=CODE&pk=PK', origin), { code: 'CODE', pk: 'PK', room: '' });
assert.deepStrictEqual(P.parsePairLink('https://other.example.com/#pair=CODE&pk=PK&room=ROOM', origin), { other: true });
assert.deepStrictEqual(P.parsePairLink('http://relay.example.com/#pair=CODE&pk=PK&room=ROOM', origin), { other: true });
for (const bad of ['', '不是链接', 'https://relay.example.com/', 'https://relay.example.com/#pair=CODE', 'https://relay.example.com/#pk=PK&room=R']) {
  assert.strictEqual(P.parsePairLink(bad, origin), null, bad);
}

// 点通知打开的地址：#open=<Mac>:<工作区>，工作区可以为空（测试通知）。
assert.strictEqual(P.openHash({ mac: 'room-1', wid: 'ws-80ed7d39' }), '#open=room-1:ws-80ed7d39');
assert.deepStrictEqual(P.parseOpen('#open=room-1:ws-80ed7d39'), { mac: 'room-1', wid: 'ws-80ed7d39' });
assert.deepStrictEqual(P.parseOpen(P.openHash({ mac: 'r', wid: '' })), { mac: 'r', wid: '' });
assert.deepStrictEqual(P.parseOpen(P.openHash({ mac: 'r', wid: 'a b/c' })), { mac: 'r', wid: 'a b/c' });
for (const bad of ['', '#/', '#open=', '#open=nocolon', '#pair=x', '#open=%E0%A4%A:x']) assert.strictEqual(P.parseOpen(bad), null, bad);

// 设置页「通知」区块显示哪一种情况（设计 §7.1），从上到下第一个符合的。
const ok = { secure: true, relay: true, supported: true, feature: true, ios: false, standalone: false, permission: 'default' };
const st = (over) => P.status(Object.assign({}, ok, over));
assert.strictEqual(st({}), 'ready');
assert.strictEqual(st({ permission: 'granted' }), 'ready');
assert.strictEqual(st({ secure: false }), 'insecure');
assert.strictEqual(st({ relay: false }), 'insecure', '直连（包括 localhost）不能推送');
assert.strictEqual(st({ ios: true, supported: false }), 'ios-install', 'iPhone 的 Safari 标签页里没有推送接口，要先添加到主屏幕');
assert.strictEqual(st({ ios: true, standalone: true }), 'ready');
assert.strictEqual(st({ ios: true, standalone: true, supported: false }), 'unsupported', '主屏幕应用里还没有推送接口：系统太旧');
assert.strictEqual(st({ supported: false }), 'unsupported');
assert.strictEqual(st({ feature: false }), 'unsupported');
assert.strictEqual(st({ permission: 'denied' }), 'denied');

// 开关存在 localStorage 里。
{
  const data = new Map();
  const store = { getItem: (k) => (data.has(k) ? data.get(k) : null), setItem: (k, v) => data.set(k, String(v)), removeItem: (k) => data.delete(k) };
  assert.strictEqual(P.enabled(store), false);
  P.setEnabled(store, true);
  assert.strictEqual(P.enabled(store), true);
  P.setEnabled(store, false);
  assert.strictEqual(P.enabled(store), false);
  assert.strictEqual(data.size, 0);
}

// 签名密钥：公钥是 65 字节的未压缩点，私钥是 32 字节，都是不带填充的 base64url。
(async () => {
  const pair = await webcrypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign']);
  const jwk = await webcrypto.subtle.exportKey('jwk', pair.privateKey);
  const keys = P.vapidKeys(jwk);
  const raw = Buffer.from(await webcrypto.subtle.exportKey('raw', pair.publicKey));
  assert.strictEqual(raw.length, 65);
  assert.strictEqual(keys.public, raw.toString('base64url'));
  assert.strictEqual(Buffer.from(keys.private, 'base64url').length, 32);
  assert.ok(!/[=+/]/.test(keys.public + keys.private));
  console.log('OK ' + keys.public + ' ' + keys.private);
})().catch((e) => { console.error(e); process.exit(1); });
