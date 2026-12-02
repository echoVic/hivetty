'use strict';
// 由 TestRelayWebClientInteroperatesWithDaemon 启动：用网页端的加密通道（remote/web/relay.js）
// 经标准输入输出与 Go 端握手并互发消息。每行一条：「P 十六进制密文包」「D 说明」「E 错误」「U 不支持」。
// 用法：node relay_interop.js <relay.js 的路径> <daemon 公钥> <房间号>
const [, , relayPath, pk, room] = process.argv;
require(relayPath);

const say = (tag, text) => process.stdout.write(tag + ' ' + text + '\n');
const ch = globalThis.HVRelay.channel({
  pk: pk,
  room: room,
  sendPacket: (p) => say('P', Buffer.from(p).toString('hex')),
  onopen: () => ch.send({ hello: '你好', n: 1 }),
  onmessage: (m) => {
    ch.send({ got: m.big.length, tail: m.big.slice(-4), echo: '回'.repeat(50000) }).then(() => say('D', 'sent'));
  },
  onerror: (e) => {
    say(e && e.unsupported ? 'U' : 'E', String(e && e.message));
    process.exit(e && e.unsupported ? 0 : 1);
  },
});

require('readline').createInterface({ input: process.stdin }).on('line', (line) => {
  ch.feed(Uint8Array.from(Buffer.from(line.trim(), 'hex')));
});
ch.start();
