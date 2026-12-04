'use strict';
// 给 agent 附图：在手机上压缩图片，再分块传给 Mac 上的 daemon（协议方法 image.upload）。
//
// 手机照片通常有好几 MB，而协议一条消息最多 64 KB、每个连接每秒最多 20 个请求，所以：
// - 先在手机上把图缩到长边 2048、转成 JPEG（质量 0.85），通常只剩几百 KB。
//   重新编码顺带去掉了 EXIF（拍摄位置等），不会把这些信息带到 Mac 上。
// - 再按 44 KiB 一块、编码成 base64 上传：一块的参数约 60 KB，在协议上限以内，不用改协议和中继。
//   一块传完再传下一块，相邻两块至少隔 60 ms，给页面的定时刷新留出请求额度。
// daemon 收齐后返回图片 id，发消息、建任务时带上 id，daemon 把图片路径逐张交给 agent。
(function (root) {
  const CHUNK = 44 * 1024;
  const MAX_EDGE = 2048;
  const QUALITY = 0.85;
  const THUMB_EDGE = 160;
  const MIN_GAP_MS = 60;
  const MAX_PER_MESSAGE = 4;

  function toBase64(bytes) {
    let bin = '';
    for (let i = 0; i < bytes.length; i += 0x8000) {
      bin += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
    }
    return btoa(bin);
  }

  // chunks 把一张图切成 image.upload 的参数，按顺序发送。
  function chunks(upload, bytes) {
    const out = [];
    for (let off = 0; off < bytes.length; off += CHUNK) {
      out.push({ upload: upload, offset: off, total: bytes.length, data: toBase64(bytes.subarray(off, off + CHUNK)) });
    }
    return out;
  }

  function newUploadId() {
    const b = new Uint8Array(12);
    root.crypto.getRandomValues(b);
    return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  }

  // decode 把选中的文件解码成图。页面的 CSP 不允许 blob: 图片地址，所以读成 data: 地址交给 <img>；
  // 浏览器画 <img> 时会按 EXIF 摆正方向，手机竖着拍的照片不会躺倒。
  function decode(file) {
    return new Promise((resolve, reject) => {
      const reader = new root.FileReader();
      reader.onerror = () => reject(reader.error);
      reader.onload = () => {
        const img = new root.Image();
        img.onload = () => resolve(img);
        img.onerror = () => reject(new Error('decode'));
        img.src = reader.result;
      };
      reader.readAsDataURL(file);
    });
  }

  function draw(img, w, h) {
    const c = root.document.createElement('canvas');
    c.width = w;
    c.height = h;
    const ctx = c.getContext('2d');
    // 透明的 PNG 转成 JPEG 后底色是白的，不是黑的。
    ctx.fillStyle = '#fff';
    ctx.fillRect(0, 0, w, h);
    ctx.drawImage(img, 0, 0, w, h);
    return c;
  }

  function fit(w, h, edge) {
    const s = Math.min(1, edge / Math.max(w, h));
    return [Math.max(1, Math.round(w * s)), Math.max(1, Math.round(h * s))];
  }

  // prepare 压缩一张图，返回上传用的 JPEG 字节和缩略图（data: 地址）。
  function prepare(file) {
    return decode(file).then((img) => {
      const w = img.naturalWidth || img.width, h = img.naturalHeight || img.height;
      if (!w || !h) throw new Error('decode');
      const thumb = draw(img, ...fit(w, h, THUMB_EDGE)).toDataURL('image/jpeg', 0.7);
      const canvas = draw(img, ...fit(w, h, MAX_EDGE));
      return new Promise((resolve, reject) => {
        canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('encode'))), 'image/jpeg', QUALITY);
      }).then((blob) => blob.arrayBuffer()).then((buf) => ({ bytes: new Uint8Array(buf), thumb: thumb }));
    });
  }

  // uploader 返回 upload(bytes, onProgress)：图片排队，一次只传一块；全部收齐后得到图片 id。
  // rpc(method, params, timeoutMs) 是页面的请求函数，失败时以 {code, message} 拒绝。
  function uploader(rpc, sleep) {
    sleep = sleep || ((ms) => new Promise((resolve) => setTimeout(resolve, ms)));
    let queue = Promise.resolve(), last = 0;
    function send(params, tries) {
      return sleep(Math.max(0, last + MIN_GAP_MS - Date.now()))
        .then(() => { last = Date.now(); return rpc('image.upload', params, 30000); })
        .catch((e) => {
          // 和页面的其它请求挤在同一秒里被限速了：等一秒再传这一块。
          if (e && e.code === 'rate_limited' && tries < 3) return sleep(1000).then(() => send(params, tries + 1));
          throw e;
        });
    }
    return function upload(bytes, onProgress) {
      const run = () => chunks(newUploadId(), bytes).reduce((prev, params) => prev.then(() => send(params, 0).then((r) => {
        if (onProgress) onProgress(r.received / bytes.length);
        return r;
      })), Promise.resolve(null)).then((r) => {
        if (!r || !r.id) throw { code: 'internal', message: '' };
        return r.id;
      });
      const job = queue.then(run, run);
      queue = job.catch(() => {});
      return job;
    };
  }

  root.HVImages = { prepare: prepare, uploader: uploader, chunks: chunks, toBase64: toBase64, CHUNK: CHUNK, MAX_PER_MESSAGE: MAX_PER_MESSAGE };
})(typeof globalThis !== 'undefined' ? globalThis : this);
