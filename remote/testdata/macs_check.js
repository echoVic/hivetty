'use strict';
// 由 TestWebMacListKeepsEachMacSeparate 启动：检查网页端保存多台 Mac 的逻辑（remote/web/macs.js）。
// 用法：node macs_check.js <macs.js 的路径>；全部通过时输出一行 OK。
const assert = require('assert');
require(process.argv[2]);

function fakeStore(init) {
  const data = new Map(Object.entries(init || {}));
  return {
    getItem: (k) => (data.has(k) ? data.get(k) : null),
    setItem: (k, v) => data.set(k, String(v)),
    removeItem: (k) => data.delete(k),
    keys: () => [...data.keys()].sort(),
  };
}

// 两台 Mac 经同一个中继配对：各自的 token 互不覆盖。
{
  const store = fakeStore();
  let macs = HVMacs.open(store);
  assert.strictEqual(macs.current(), null);
  macs.enroll('room-office', 'pk-office');
  macs.update({ token: 'tok-office', device: 'dev-1', name: '公司的 MacBook Pro' });
  macs.enroll('room-home', 'pk-home');
  assert.strictEqual(macs.current().id, 'room-home');
  assert.strictEqual(macs.current().token, '', '新登记的 Mac 不应带着别的 Mac 的 token');
  macs.update({ token: 'tok-home', device: 'dev-2', name: '家里的 Mac mini' });

  macs = HVMacs.open(store); // 重新打开页面
  assert.deepStrictEqual(macs.all().map((m) => [m.id, m.pk, m.token, m.name]), [
    ['room-office', 'pk-office', 'tok-office', '公司的 MacBook Pro'],
    ['room-home', 'pk-home', 'tok-home', '家里的 Mac mini'],
  ]);
  assert.strictEqual(macs.current().id, 'room-home', '应记住上次用的是哪一台');

  assert.strictEqual(macs.select('room-office'), true);
  assert.strictEqual(macs.current().token, 'tok-office');
  assert.strictEqual(macs.select('room-nope'), false);
  assert.strictEqual(macs.current().id, 'room-office');

  // 同一台 Mac 重新扫码：记录和 token 都留着。
  macs.enroll('room-office', 'pk-office');
  assert.strictEqual(macs.current().token, 'tok-office');
  assert.strictEqual(macs.all().length, 2);

  // 同一个房间号、公钥却变了：不是原来那台，旧 token 不能再发出去。
  macs.enroll('room-home', 'pk-someone-else');
  assert.strictEqual(macs.current().token, '');
  assert.strictEqual(macs.current().pk, 'pk-someone-else');
  assert.strictEqual(macs.all().find((m) => m.id === 'room-office').token, 'tok-office');

  // 删掉当前这台，换到剩下的那台。
  macs.remove('room-home');
  assert.strictEqual(macs.current().id, 'room-office');
  macs.remove('room-office');
  assert.strictEqual(macs.current(), null);
}

// 旧版本只存一份配对信息：升级后接过来，旧的键清掉。
{
  const store = fakeStore({ 'hv.room': 'room-old', 'hv.pk': 'pk-old', 'hv.token': 'tok-old', 'hv.device': 'dev-old' });
  const macs = HVMacs.open(store);
  assert.deepStrictEqual(macs.current(), { id: 'room-old', room: 'room-old', pk: 'pk-old', token: 'tok-old', device: 'dev-old', name: '' });
  macs.update({ name: 'Mac' });
  assert.deepStrictEqual(store.keys(), ['hv.cur', 'hv.macs']);
}
// 旧版本的直连配对（没有房间号）。
{
  const macs = HVMacs.open(fakeStore({ 'hv.token': 'tok-direct', 'hv.pk': 'pk-d' }));
  assert.strictEqual(macs.current().id, HVMacs.DIRECT);
  assert.strictEqual(macs.current().room, '');
  assert.strictEqual(macs.label(macs.current()), 'Hivetty', '只有一台且没报名字时沿用原来的标题');
}
// 存的东西坏了也不能让页面起不来；名字过长要截断。
{
  const macs = HVMacs.open(fakeStore({ 'hv.macs': '{not json', 'hv.cur': 'x' }));
  assert.strictEqual(macs.current(), null);
  macs.enroll('', 'pk');
  macs.update({ name: 'n'.repeat(500), token: 't' });
  const again = HVMacs.open(fakeStore({ 'hv.macs': JSON.stringify([{ id: 'a', name: 'n'.repeat(500) }, null, { nope: 1 }]) }));
  assert.strictEqual(again.all().length, 1);
  assert.strictEqual(again.all()[0].name.length, 80);
  const two = HVMacs.open(fakeStore({ 'hv.macs': JSON.stringify([{ id: 'a' }, { id: 'b', name: '家里' }]) }));
  assert.deepStrictEqual(two.all().map((m) => two.label(m)), ['Mac 1', '家里']);
}
console.log('OK');
