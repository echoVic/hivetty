'use strict';
// 经中继连接时的端到端加密通道。手机在配对时拿到 daemon 的公钥，这里用它做 Noise NK 握手
// （Noise_NK_25519_AESGCM_SHA256），之后每条消息都在本机加密，中继只转发密文。
// daemon 一侧的实现在 remote/secure.go，两边的常量必须一致。
(function (root) {
  const subtle = root.crypto && root.crypto.subtle;
  const enc = new TextEncoder();
  const dec = new TextDecoder();
  const NOISE_NAME = 'Noise_NK_25519_AESGCM_SHA256';
  const PROTOCOL = 'hivetty-relay-v1';
  const CHUNK = 60000;                 // 一个密文包里最多放多少明文
  const MAX_MESSAGE = 32 * 1024 * 1024; // 拼起来的一条消息最多多大
  const FINAL = 0, MORE = 1;
  const EMPTY = new Uint8Array(0);

  function concat(...parts) {
    const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
    let at = 0;
    for (const p of parts) { out.set(p, at); at += p.length; }
    return out;
  }

  function fromBase64Url(s) {
    const bin = atob(s.replace(/-/g, '+').replace(/_/g, '/'));
    return Uint8Array.from(bin, (ch) => ch.charCodeAt(0));
  }

  async function sha256(data) { return new Uint8Array(await subtle.digest('SHA-256', data)); }

  async function hmac(key, data) {
    const k = await subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
    return new Uint8Array(await subtle.sign('HMAC', k, data));
  }

  // Noise 的 HKDF，取两段输出。
  async function hkdf2(chainingKey, input) {
    const temp = await hmac(chainingKey, input);
    const out1 = await hmac(temp, Uint8Array.of(1));
    const out2 = await hmac(temp, concat(out1, Uint8Array.of(2)));
    return [out1, out2];
  }

  // AES-GCM 的 nonce：4 个零字节加 8 字节大端计数器，每加密或解密一次加一。
  async function cipherState(keyBytes) {
    const key = await subtle.importKey('raw', keyBytes, 'AES-GCM', false, ['encrypt', 'decrypt']);
    let n = 0;
    const params = (ad) => {
      const iv = new Uint8Array(12);
      new DataView(iv.buffer).setBigUint64(4, BigInt(n++));
      return { name: 'AES-GCM', iv: iv, additionalData: ad };
    };
    return {
      encrypt: async (ad, plain) => new Uint8Array(await subtle.encrypt(params(ad), key, plain)),
      decrypt: async (ad, data) => new Uint8Array(await subtle.decrypt(params(ad), key, data)),
    };
  }

  // initiate 以发起方身份开始 NK 握手：返回要发出的第一个握手包，以及处理对方回复的 finish。
  async function initiate(remoteStatic, prologue) {
    let h = new Uint8Array(32);
    h.set(enc.encode(NOISE_NAME));
    let ck = h;
    const mixHash = async (data) => { h = await sha256(concat(h, data)); };
    let cs = null;
    const mixKey = async (dh) => {
      const [nextCk, k] = await hkdf2(ck, dh);
      ck = nextCk;
      cs = await cipherState(k);
    };

    await mixHash(prologue);
    await mixHash(remoteStatic);
    const eph = await subtle.generateKey({ name: 'X25519' }, false, ['deriveBits']);
    const ephPub = new Uint8Array(await subtle.exportKey('raw', eph.publicKey));
    const dh = async (pub) => {
      const key = await subtle.importKey('raw', pub, { name: 'X25519' }, false, []);
      return new Uint8Array(await subtle.deriveBits({ name: 'X25519', public: key }, eph.privateKey, 256));
    };

    await mixHash(ephPub);
    await mixKey(await dh(remoteStatic));
    const tag = await cs.encrypt(h, EMPTY);
    await mixHash(tag);

    return {
      message: concat(ephPub, tag),
      finish: async (reply) => {
        if (reply.length !== 48) throw new Error('握手回复长度不对');
        const remoteEph = reply.subarray(0, 32);
        await mixHash(remoteEph);
        await mixKey(await dh(remoteEph));
        await cs.decrypt(h, reply.subarray(32));
        const [k1, k2] = await hkdf2(ck, EMPTY);
        return { send: await cipherState(k1), recv: await cipherState(k2) };
      },
    };
  }

  // channel 是与传输无关的加密通道：start() 发出握手包，feed() 喂入收到的每个包，
  // send() 发一条消息。收发各自排队，保证加解密顺序和 nonce 一致。
  function channel(opts) {
    let handshake = null, session = null, dead = false;
    let rx = Promise.resolve(), tx = Promise.resolve();
    let parts = [], size = 0;

    // 页面自己的回调出错不该连累加密通道：照常抛到控制台，通道继续用。
    const callback = (fn, arg) => { try { fn(arg); } catch (e) { setTimeout(() => { throw e; }); } };

    const fail = (err) => {
      if (dead) return;
      dead = true;
      opts.onerror(err);
    };

    async function receive(packet) {
      if (dead) return;
      if (!session) {
        session = await handshake.finish(packet);
        callback(opts.onopen);
        return;
      }
      const plain = await session.recv.decrypt(EMPTY, packet);
      if (plain.length < 1 || plain[0] > MORE) throw new Error('加密帧格式不对');
      parts.push(plain.subarray(1));
      size += plain.length - 1;
      if (size > MAX_MESSAGE) throw new Error('消息过大');
      if (plain[0] === MORE) return;
      const text = dec.decode(concat(...parts));
      parts = [];
      size = 0;
      callback(opts.onmessage, JSON.parse(text));
    }

    async function transmit(obj) {
      if (dead || !session) return;
      const data = enc.encode(JSON.stringify(obj));
      let at = 0;
      do {
        const end = Math.min(at + CHUNK, data.length);
        const flag = end < data.length ? MORE : FINAL;
        opts.sendPacket(await session.send.encrypt(EMPTY, concat(Uint8Array.of(flag), data.subarray(at, end))));
        at = end;
      } while (at < data.length);
    }

    return {
      start() {
        rx = rx.then(async () => {
          if (!subtle) throw Object.assign(new Error('没有 WebCrypto'), { unsupported: true });
          try {
            handshake = await initiate(fromBase64Url(opts.pk), enc.encode(PROTOCOL + ':' + opts.room));
          } catch (e) {
            // 旧浏览器不认识 X25519 时在这里抛错。
            throw Object.assign(new Error('浏览器不支持 X25519'), { unsupported: true });
          }
          opts.sendPacket(handshake.message);
        }).catch(fail);
        return rx;
      },
      feed(packet) { rx = rx.then(() => receive(packet)).catch(fail); return rx; },
      send(obj) { tx = tx.then(() => transmit(obj)).catch(fail); return tx; },
      get open() { return !!session && !dead; },
    };
  }

  // connect 经中继的 WebSocket 建立加密通道。
  // opts: { url, pk, room, onopen(), onmessage(obj), onclose(code), onunsupported() }
  function connect(opts) {
    const ws = new WebSocket(opts.url);
    ws.binaryType = 'arraybuffer';
    const ch = channel({
      pk: opts.pk,
      room: opts.room,
      sendPacket: (p) => { if (ws.readyState === WebSocket.OPEN) ws.send(p); },
      onopen: opts.onopen,
      onmessage: opts.onmessage,
      onerror: (err) => {
        if (err && err.unsupported) opts.onunsupported();
        ws.close(4400, 'crypto');
      },
    });
    ws.onopen = () => ch.start();
    ws.onmessage = (e) => {
      if (typeof e.data === 'string') return;
      ch.feed(new Uint8Array(e.data));
    };
    ws.onclose = (e) => opts.onclose(e.code);
    return {
      send: (obj) => { ch.send(obj); },
      close: () => ws.close(),
      isOpen: () => ws.readyState === WebSocket.OPEN && ch.open,
    };
  }

  root.HVRelay = { connect: connect, channel: channel };
})(typeof globalThis !== 'undefined' ? globalThis : window);
