'use strict';
// 由 TestWebImageUploadChunks 启动：检查网页端分块上传图片的逻辑（remote/web/images.js）。
// 用法：node images_check.js <images.js 的路径> <协议的参数上限字节数>；全部通过时输出一行 OK。
const assert = require('assert');
require(process.argv[2]);
const maxParams = Number(process.argv[3]);

function sample(n) {
  const b = new Uint8Array(n);
  for (let i = 0; i < n; i++) b[i] = (i * 31 + 7) & 255;
  return b;
}

// base64 与 Node 自带的编码一致，大块数据也不会撑爆参数个数。
{
  const b = sample(200000);
  assert.strictEqual(HVImages.toBase64(b), Buffer.from(b).toString('base64'));
}

// 每一块的参数都在协议上限以内，按顺序拼起来正好是原图。
{
  const img = sample(1234567);
  const parts = HVImages.chunks('u'.repeat(64), img);
  assert.strictEqual(parts.length, Math.ceil(img.length / HVImages.CHUNK));
  let off = 0;
  const back = [];
  for (const p of parts) {
    assert.ok(JSON.stringify(p).length <= maxParams, '一块的参数超过了协议上限：' + JSON.stringify(p).length);
    assert.strictEqual(p.offset, off);
    assert.strictEqual(p.total, img.length);
    const raw = Buffer.from(p.data, 'base64');
    back.push(raw);
    off += raw.length;
  }
  assert.ok(Buffer.concat(back).equals(Buffer.from(img)));
}

(async () => {
  // 图片排队上传，同一时间只有一个请求；被限速的那一块等一会儿重传，进度和图片 id 照常返回。
  const calls = [];
  let inflight = 0, maxInflight = 0, limited = false;
  const slept = [];
  const rpc = (method, params) => {
    calls.push([method, params.upload, params.offset]);
    inflight++;
    maxInflight = Math.max(maxInflight, inflight);
    return new Promise((resolve, reject) => setTimeout(() => {
      inflight--;
      if (params.offset === HVImages.CHUNK && !limited) {
        limited = true;
        reject({ code: 'rate_limited', message: 'slow down' });
        return;
      }
      const received = Math.min(params.offset + HVImages.CHUNK, params.total);
      resolve(received === params.total ? { received: received, id: 'img-' + params.total } : { received: received });
    }, 1));
  };
  const upload = HVImages.uploader(rpc, (ms) => { slept.push(ms); return Promise.resolve(); });
  const progress = [];
  const [a, b] = await Promise.all([
    upload(sample(HVImages.CHUNK * 2 + 10), (p) => progress.push(p)),
    upload(sample(100)),
  ]);
  assert.strictEqual(a, 'img-' + (HVImages.CHUNK * 2 + 10));
  assert.strictEqual(b, 'img-100');
  assert.strictEqual(maxInflight, 1, '同一时间只应有一个上传请求');
  assert.ok(calls.every((c) => c[0] === 'image.upload'));
  // 第一张图的三块（第二块被限速后重传一次）都在第二张图之前。
  assert.deepStrictEqual(calls.map((c) => c[2]), [0, HVImages.CHUNK, HVImages.CHUNK, HVImages.CHUNK * 2, 0]);
  assert.notStrictEqual(calls[0][1], calls[4][1], '每张图应有自己的上传编号');
  assert.ok(slept.includes(1000), '被限速后应等一秒再传');
  assert.deepStrictEqual(progress.map((p) => p.toFixed(2)), [HVImages.CHUNK / (HVImages.CHUNK * 2 + 10), (HVImages.CHUNK * 2) / (HVImages.CHUNK * 2 + 10), 1].map((p) => p.toFixed(2)));

  // 一张失败不影响队列里的下一张。
  const failing = HVImages.uploader((m, p) => (p.total === 5 ? Promise.reject({ code: 'offline', message: 'x' }) : Promise.resolve({ received: p.total, id: 'ok' })), () => Promise.resolve());
  const results = await Promise.allSettled([failing(sample(5)), failing(sample(6))]);
  assert.strictEqual(results[0].status, 'rejected');
  assert.strictEqual(results[0].reason.code, 'offline');
  assert.strictEqual(results[1].value, 'ok');
  console.log('OK');
})().catch((e) => { console.error(e); process.exit(1); });
