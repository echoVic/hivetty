'use strict';
(function () {
  const $app = document.getElementById('app');
  // macs 是这部手机配对过的 Mac 列表（见 macs.js），当前连的是 macs.current()。
  const macs = window.HVMacs.open(window.localStorage);
  // t 把一条中文界面文字换成这部手机的语言（见 i18n.js）。
  const t = window.HVI18n.t, td = window.HVI18n.td;
  document.documentElement.lang = window.HVI18n.lang === 'zh' ? 'zh-CN' : 'en';
  document.title = t('Hivetty 远程控制台');
  const STATE_LABEL = { working: t('进行中'), blocked: t('等你确认'), done: t('已完成'), idle: t('空闲'), error: t('出错'), exited: t('已退出') };
  const REVIEW_LABEL = { approved: t('已通过'), rejected: t('已打回'), merged: t('已合并') };
  const CONN_LABEL = { online: t('已连接'), connecting: t('连接中…'), offline: t('已断开，重连中…'), away: t('Mac 不在线，重试中…') };
  const KEYS = [['enter', t('↵ 回车')], ['backspace', '⌫', t('退格')], ['up', '↑', t('上')], ['down', '↓', t('下')], ['esc', 'Esc'], ['ctrl-u', t('清行'), t('清空当前输入行')], ['ctrl-c', 'Ctrl+C']];
  // 按键、发消息之后隔多久去取一次屏幕文字（毫秒）。终端重绘通常在一两百毫秒内完成，
  // 取到变化就停；一直没变化（比如历史已经到头）约 3 秒后放弃。
  const WAIT_STEPS = [120, 200, 300, 400, 600, 700, 800];
  const RETRY_DELAYS = [1, 2, 4, 8];

  // features 是 Mac 在握手时声明支持的功能（比如 images），旧版本的 Mac 不声明，页面就不显示对应的入口。
  // attach 是正在编辑的消息附带的图片，键是工作区 wid，新建任务页用 NEW_TASK。
  // newTask 是新建任务页的草稿（去选目录再回来时还在），picker 是浏览 Mac 上文件夹的状态。
  const state = { conn: 'connecting', notice: '', list: [], route: { name: 'list' }, detail: null, diff: null, options: null, drafts: {}, screenOpen: {}, features: [], attach: {}, newTask: newDraft(), picker: newPicker() };
  const pending = new Map();
  // link 是当前的连接：直连时是一条普通 WebSocket，经中继时是 relay.js 的加密通道，对外接口相同。
  // pendingPair 是经中继配对时还没换成 token 的配对码（直连配对走 POST /pair，不用它）。
  // connGen 每次（重新）连接加一：切换 Mac 后，旧连接迟到的回调凭它认出自己已经过期。
  let link = null, pendingPair = null, nextId = 1, retry = 0, retryTimer = null, detailTimer = null, toastTimer = null, connGen = 0;
  let detailJSON = '', renderedRoute = '', pollTick = 0, waitSeq = 0;
  let gitDraft = null, gitResult = null, gitPending = null;

  // h 创建元素。子节点里的字符串一律成为文本节点，daemon 发来的内容不会被当成 HTML 解析。
  function h(tag, attrs, ...kids) {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === 'class') el.className = v;
      else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (v === true) el.setAttribute(k, '');
      else if (v !== false && v != null) el.setAttribute(k, v);
    }
    for (const kid of kids.flat()) {
      if (kid == null || kid === false) continue;
      el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    }
    return el;
  }

  function toast(msg) {
    let el = document.getElementById('toast');
    if (!el) { el = h('div', { id: 'toast', role: 'status' }); document.body.append(el); }
    el.textContent = td(msg);
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), 3000);
  }

  // ---------- 配对与连接 ----------

  async function pairIfNeeded() {
    if (!/^#pair=/.test(location.hash)) return;
    const q = new URLSearchParams(location.hash.slice(1));
    const code = q.get('pair'), pk = q.get('pk'), room = q.get('room');
    if (!code || !pk) return;
    // 立刻把配对码从地址栏拿掉，避免留在历史记录里。
    history.replaceState(null, '', location.pathname);
    pendingPair = await pairWith(code, pk, room);
  }

  // pairWith 用配对码配对一台 Mac。经中继时返回还没完成的配对（{ code, name }），要在加密通道里换成 token；
  // 直连时当场完成，返回 null，失败的原因写在 state.notice 里。
  async function pairWith(code, pk, room) {
    const ua = navigator.userAgent;
    const name = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? t('Android 手机') : t('浏览器');
    if (room) {
      // 经中继配对：这个页面来自中继，配对码不能交给它。先登记这台 Mac（房间和 daemon 公钥），
      // 等加密通道建好后在通道里把配对码换成 token（见 connect）。
      // 别的 Mac 的记录原样留着；同一个房间的公钥变了，登记时会把旧 token 作废，
      // 免得配对失败后把它发给链接里的那一方。
      macs.enroll(room, pk);
      return { code: code, name: name };
    }
    const res = await fetch('pair', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code: code, device_name: name }),
    });
    if (!res.ok) {
      state.notice = res.status === 429 ? t('尝试次数过多，请一分钟后再试。') : t('配对码无效或已过期，请在 Mac 上重新生成。');
      return null;
    }
    const body = await res.json();
    macs.enroll('', pk);
    macs.update({ token: body.token, device: body.device_id });
    return null;
  }

  // pairFromLink 用粘贴进来的配对链接配对：主屏幕应用里扫不了码（扫码打开的是 Safari），靠它把 Mac 加进来。
  function pairFromLink(text) {
    const link = window.HVPush.parsePairLink(text, location.origin);
    if (!link) { toast(t('这不是 Hivetty 的配对链接')); return; }
    if (link.other) { toast(t('这条链接属于另一个中继，请用手机直接打开它')); return; }
    state.notice = '';
    pairWith(link.code, link.pk, link.room).then((pair) => {
      if (state.notice) { toast(state.notice); state.notice = ''; return; }
      reconnectFresh(pair);
    }).catch(() => toast(t('配对失败，请检查网络后在 Mac 上重新生成二维码。')));
  }

  // switchMac 切到另一台已配对的 Mac：断开当前连接，清掉上一台的数据，回到列表页重新连。
  function switchMac(id) {
    const cur = macs.current();
    if ((cur && cur.id === id) || !macs.select(id)) return;
    reconnectFresh();
  }

  // forgetMac 把当前这台 Mac 从列表里删掉（比如它已经把这部手机移除了），换到剩下的第一台。
  function forgetMac() {
    const cur = macs.current();
    if (!cur) return;
    macs.remove(cur.id);
    reconnectFresh();
  }

  // reconnectFresh 丢掉当前连接和上一台 Mac 的数据，回到列表页重新连。pair 是要在新连接里完成的配对（见 pairWith）。
  function reconnectFresh(pair) {
    connGen++;
    folderSeq++;
    pendingPair = pair || null;
    clearTimeout(retryTimer);
    retry = 0;
    for (const p of pending.values()) { clearTimeout(p.timer); p.reject({ code: 'offline', message: t('已切换到另一台 Mac') }); }
    pending.clear();
    const old = link;
    link = null;
    if (old) old.close();
    Object.assign(state, { notice: '', list: [], detail: null, diff: null, options: null, drafts: {}, screenOpen: {}, features: [], attach: {}, newTask: newDraft(), picker: newPicker() });
    gitDraft = gitResult = gitPending = null;
    detailJSON = '';
    if (location.hash && location.hash !== '#/') history.replaceState(null, '', location.pathname);
    state.route = parseRoute();
    connect();
  }

  function directLink(url, on) {
    const ws = new WebSocket(url);
    ws.onopen = on.onopen;
    ws.onmessage = (e) => on.onmessage(JSON.parse(e.data));
    ws.onclose = (e) => on.onclose(e.code);
    return {
      send: (obj) => ws.send(JSON.stringify(obj)),
      close: () => ws.close(),
      isOpen: () => ws.readyState === WebSocket.OPEN,
    };
  }

  const sendHello = () => link.send({ type: 'hello', v: 1, token: (macs.current() || {}).token || '', features: [] });

  function connect() {
    const mac = macs.current(), room = mac ? mac.room : '';
    const gen = ++connGen;
    if (!(mac && mac.token) && !(room && pendingPair)) { state.conn = 'unpaired'; render(); return; }
    state.conn = 'connecting';
    render();
    const scheme = location.protocol === 'https:' ? 'wss://' : 'ws://';
    const on = {
      onopen: () => {
        if (gen !== connGen) return;
        if (pendingPair) link.send({ type: 'pair', code: pendingPair.code, device_name: pendingPair.name });
        else sendHello();
      },
      onmessage: (m) => { if (gen === connGen) onMessage(m); },
      onclose: (code) => {
        if (gen !== connGen) return;
        for (const p of pending.values()) { clearTimeout(p.timer); p.reject({ code: 'offline', message: t('连接已断开') }); }
        pending.clear();
        if (state.conn === 'unpaired' || state.conn === 'outdated' || state.conn === 'unsupported') return;
        // 4001 是中继在说：这台 Mac 现在没连着中继（没开机、没联网或 Hivetty 没在运行）。
        state.conn = code === 4001 ? 'away' : 'offline';
        render();
        const delay = retry < RETRY_DELAYS.length ? RETRY_DELAYS[retry] : 15;
        retry++;
        clearTimeout(retryTimer);
        retryTimer = setTimeout(connect, delay * 1000);
      },
    };
    if (!room) { link = directLink(scheme + location.host + '/ws', on); return; }
    link = window.HVRelay.connect(Object.assign(on, {
      url: scheme + location.host + '/v1/client/' + encodeURIComponent(room),
      pk: mac.pk,
      room: room,
      onunsupported: () => {
        state.conn = 'unsupported';
        state.notice = t('这个浏览器不支持所需的加密功能，请把浏览器或系统升级到较新的版本。');
        render();
      },
    }));
  }

  function onMessage(m) {
    if (m.type === 'ready') {
      retry = 0;
      state.conn = 'online';
      state.features = Array.isArray(m.features) ? m.features : [];
      state.route = parseRoute();
      // Mac 在握手里报上自己的名字，记下来用于标题和切换列表。
      if (m.server && typeof m.server.name === 'string' && m.server.name) macs.update({ name: m.server.name });
      refreshAll();
      syncPush();
      return;
    }
    if (m.type === 'paired') {
      pendingPair = null;
      macs.update({ token: m.token, device: m.device_id });
      sendHello();
      return;
    }
    if (m.type === 'error') {
      if (pendingPair) {
        pendingPair = null;
        state.conn = 'unpaired';
        state.notice = m.code === 'rate_limited' ? t('尝试次数过多，请一分钟后再试。') : t('配对码无效或已过期，请在 Mac 上重新生成。');
      } else if (m.code === 'unauthorized') {
        macs.update({ token: '', device: '' });
        state.conn = 'unpaired';
        state.notice = t('此设备已被移除，请重新配对。');
      } else if (m.code === 'version_unsupported') {
        state.conn = 'outdated';
        state.notice = t('页面版本与 Hivetty 不匹配，请刷新页面。');
      }
      render();
      return;
    }
    if (m.id) {
      const p = pending.get(m.id);
      if (!p) return;
      pending.delete(m.id);
      clearTimeout(p.timer);
      if (m.error) p.reject(m.error); else p.resolve(m.result);
      return;
    }
    if (m.event) onEvent(m.event, m.data);
  }

  function rpc(method, params, timeoutMs) {
    return new Promise((resolve, reject) => {
      if (!link || !link.isOpen() || state.conn !== 'online') {
        reject({ code: 'offline', message: t('未连接，请稍后再试') });
        return;
      }
      const id = nextId++;
      const timer = setTimeout(() => { pending.delete(id); reject({ code: 'timeout', message: t('请求超时，请重试') }); }, timeoutMs || 15000);
      pending.set(id, { resolve, reject, timer });
      link.send({ id: id, method: method, params: params || {} });
    });
  }

  // act 执行一个操作并统一提示结果。
  function act(promise, okMsg) {
    promise.then(() => { if (okMsg) toast(okMsg); }).catch((e) => {
      toast((e && e.message) || t('操作失败'));
      if (e && e.code === 'stale') loadDetail();
      if (e && e.code === 'not_found') location.hash = '#/';
    });
  }

  // ---------- 选目录 ----------

  // newDraft 是空的新建任务草稿。sel 是选中的目录：最近仓库是 { repo: id }，浏览选的是 { dir: 路径 }，
  // 都另带 name、display（~/… 的写法，最近仓库没有）和 git。worktree 为 null 时按目录是不是 git 仓库决定。
  function newDraft() { return { sel: null, agent: '', worktree: null, prompt: '', submitting: false }; }
  function newPicker() { return { list: null, loading: false, error: '' }; }
  const repoSel = (r) => ({ repo: r.id, name: r.name, display: '', git: !!r.git });
  const dirSel = (path, name, display, git) => ({ dir: path, name: name, display: display, git: !!git });
  const canBrowse = () => state.features.indexOf('fs') >= 0;
  const folderKey = () => window.HVFolders.lastKey((macs.current() || {}).id);
  let folderSeq = 0;

  function lastFolder() {
    try { return window.localStorage.getItem(folderKey()) || ''; } catch (e) { return ''; }
  }

  // loadFolders 读 Mac 上的一个文件夹。first 为真时是刚打开浏览页：上次的位置读不到就从家目录开始。
  function loadFolders(path, first) {
    const seq = ++folderSeq;
    state.picker.loading = true;
    state.picker.error = '';
    render();
    rpc('fs.list', { path: path || '' }).then((list) => {
      if (seq !== folderSeq) return;
      state.picker = { list: list, loading: false, error: '' };
      try { window.localStorage.setItem(folderKey(), list.path); } catch (e) { /* ignore */ }
      render();
      const main = $app.querySelector('main');
      if (main) main.scrollTop = 0;
    }).catch((e) => {
      if (seq !== folderSeq) return;
      if (first && path) {
        try { window.localStorage.removeItem(folderKey()); } catch (_) { /* ignore */ }
        loadFolders('', false);
        return;
      }
      state.picker.loading = false;
      state.picker.error = (e && e.message) || t('加载失败');
      render();
    });
  }

  // choose 选定新任务的目录，回到新建任务页。换了目录，worktree 开关回到默认。
  function choose(sel) {
    state.newTask.sel = sel;
    state.newTask.worktree = null;
    location.hash = '#/new';
  }

  // ---------- 通知 ----------

  // 推送只在经中继访问时可用（页面要是 HTTPS），订阅和签名密钥见 push.js。开关按网址存，所有 Mac 共用。
  const canPush = () => state.features.indexOf('push') >= 0;
  const pushOn = () => window.HVPush.enabled(window.localStorage);
  const pushStatus = () => window.HVPush.status(window.HVPush.env(window, canPush(), !!(macs.current() || {}).room));

  // reportVisible 告诉 Mac 这个页面是不是在前台：在前台时它不给这部手机推送。
  function reportVisible() {
    if (state.conn === 'online' && canPush()) rpc('client.visibility', { visible: !document.hidden }).catch(() => {});
  }

  // syncPush 在每次连上一台 Mac 后调用：通知开着就把订阅再注册一遍（幂等）。
  // 后来配对的 Mac、浏览器换了订阅、Mac 上的订阅被删掉，都靠这一步补上。
  function syncPush() {
    reportVisible();
    if (!pushOn() || pushStatus() !== 'ready') return;
    window.HVPush.params(window, true).then((p) => (p ? rpc('push.register', p) : null)).catch(() => {});
  }

  // registerOthers 临时连一下列表里的其他 Mac，各注册一次订阅后断开。连不上的跳过：下次连上它时 syncPush 会补。
  function registerOthers(params) {
    const cur = macs.current();
    const scheme = location.protocol === 'https:' ? 'wss://' : 'ws://';
    for (const m of macs.all()) {
      if (!m.room || !m.token || (cur && m.id === cur.id)) continue;
      let conn = null;
      const done = () => { clearTimeout(timer); if (conn) conn.close(); };
      const timer = setTimeout(done, 10000);
      conn = window.HVRelay.connect({
        url: scheme + location.host + '/v1/client/' + encodeURIComponent(m.room),
        pk: m.pk,
        room: m.room,
        onopen: () => conn.send({ type: 'hello', v: 1, token: m.token, features: [] }),
        onmessage: (msg) => {
          if (msg.type === 'ready' && Array.isArray(msg.features) && msg.features.indexOf('push') >= 0) {
            conn.send({ id: 1, method: 'push.register', params: params });
          } else if (msg.type === 'ready' || msg.type === 'error' || msg.id === 1) {
            done();
          }
        },
        onclose: () => clearTimeout(timer),
        onunsupported: done,
      });
    }
  }

  // enablePush 由用户点开关触发：申请通知权限必须发生在点按里（iPhone 的要求），所以第一步不能放到别的回调之后。
  // 向浏览器订阅第一次可能要十来秒，这期间开关保持打开并禁用（pushBusy），免得看起来没反应又被点一次。
  let pushBusy = false;
  function enablePush() {
    const done = () => { pushBusy = false; render(); };
    const asked = window.Notification.requestPermission();
    pushBusy = true;
    render();
    asked.then((perm) => {
      if (perm !== 'granted') { done(); return null; }
      return window.HVPush.params(window, true).then((p) => rpc('push.register', p).then(() => {
        window.HVPush.setEnabled(window.localStorage, true);
        registerOthers(p);
        toast(t('通知已开启'));
        done();
      }));
    }).catch((e) => { toast((e && e.message) || t('开启通知失败')); done(); });
  }

  // disablePush 退掉订阅并告诉当前这台 Mac；别的 Mac 下次推送时会被推送服务告知订阅已失效，自己删掉。
  function disablePush() {
    window.HVPush.setEnabled(window.localStorage, false);
    rpc('push.unregister').catch(() => {});
    window.HVPush.unsubscribe(window).catch(() => {}).then(render);
  }

  // openWorkspace 打开某台 Mac 的某个工作区：点通知时用。那台 Mac 不在列表里就不理会；wid 为空只切到那台 Mac。
  function openWorkspace(o) {
    if (!o || !macs.all().some((m) => m.id === o.mac)) return;
    const cur = macs.current();
    if (!cur || cur.id !== o.mac) { macs.select(o.mac); reconnectFresh(); }
    location.hash = o.wid ? widHash(o.wid) : '#/';
  }

  // ---------- 附图 ----------

  const NEW_TASK = '#new';
  const upload = window.HVImages.uploader(rpc);
  const canAttach = () => state.features.indexOf('images') >= 0;
  const attached = (key) => state.attach[key] || (state.attach[key] = []);

  // 每张图依次经历：preparing（在手机上压缩）→ uploading → done；上传失败是 failed，点一下重传。
  // item.promise 在图片传完时给出图片 id，发送时等所有图片都传完再发。
  function uploadItem(key, item) {
    item.status = 'uploading';
    item.progress = 0;
    paintAttach(key);
    return upload(item.bytes, (p) => { item.progress = p; paintAttach(key); }).then((id) => {
      item.id = id;
      item.status = 'done';
      paintAttach(key);
      return id;
    }, (e) => {
      item.status = 'failed';
      paintAttach(key);
      toast((e && e.message) || t('图片上传失败'));
      throw e;
    });
  }

  function addImages(key, files) {
    const list = attached(key);
    const room = window.HVImages.MAX_PER_MESSAGE - list.length;
    if (files.length > room) toast(t('一条消息最多附 4 张图片'));
    for (const file of Array.from(files).slice(0, Math.max(0, room))) {
      const item = { status: 'preparing', progress: 0, thumb: '', bytes: null, id: '', promise: null };
      list.push(item);
      item.promise = window.HVImages.prepare(file).then((r) => {
        item.bytes = r.bytes;
        item.thumb = r.thumb;
        return uploadItem(key, item);
      }, (e) => {
        removeImage(key, item);
        toast(t('无法读取这张图片'));
        throw e;
      });
      item.promise.catch(() => {});
    }
    paintAttach(key);
  }

  function retryImage(key, item) {
    item.promise = uploadItem(key, item);
    item.promise.catch(() => {});
  }

  function removeImage(key, item) {
    const list = attached(key), i = list.indexOf(item);
    if (i >= 0) list.splice(i, 1);
    paintAttach(key);
  }

  // imagesReady 等这条消息的图片都传完，给出图片 id；有失败的就提示，不发送。
  function imagesReady(key) {
    const items = canAttach() ? attached(key).slice() : [];
    if (items.some((a) => a.status === 'failed')) return Promise.reject({ code: 'image', message: t('有图片没传上去：点它重传，或者删掉') });
    return Promise.all(items.map((a) => a.promise)).catch(() => {
      throw { code: 'image', message: t('有图片没传上去：点它重传，或者删掉') };
    });
  }

  function fillAttach(strip, key) {
    const list = attached(key);
    strip.hidden = !list.length;
    strip.replaceChildren(...list.map((item) => {
      let mark = null;
      if (item.status === 'failed') mark = h('button', { class: 'mark', 'aria-label': t('重新上传'), onclick: () => retryImage(key, item) }, '↻');
      else if (item.status !== 'done') mark = h('span', { class: 'mark' }, item.status === 'uploading' ? Math.round(item.progress * 100) + '%' : '…');
      return h('div', { class: 'thumb thumb-' + item.status },
        item.thumb ? h('img', { src: item.thumb, alt: '' }) : null,
        mark,
        h('button', { class: 'x', 'aria-label': t('移除图片'), onclick: () => removeImage(key, item) }, '×'));
    }));
  }

  // paintAttach 只重画缩略图那一行：重画整页会让输入框失去焦点、收起键盘。
  function paintAttach(key) {
    const strip = document.getElementById('attach');
    if (strip && strip.getAttribute('data-key') === key) fillAttach(strip, key);
  }

  // attachControls 返回缩略图行、「添加图片」按钮和它打开的文件选择框（隐藏，放在页面里任意位置）。
  function attachControls(key, label) {
    const strip = h('div', { id: 'attach', class: 'attach', 'data-key': key });
    fillAttach(strip, key);
    const input = h('input', { type: 'file', accept: 'image/*', multiple: true, hidden: true });
    input.addEventListener('change', () => { addImages(key, input.files); input.value = ''; });
    const button = h('button', { class: 'attach-btn', 'aria-label': t('添加图片'), title: t('添加图片'), onclick: () => input.click() }, label);
    return { strip: strip, button: button, input: input };
  }

  // ---------- 数据 ----------

  function refreshAll() {
    rpc('workspaces.list').then((list) => { state.list = list || []; render(); loadRoute(); })
      .catch((e) => toast(e.message || t('加载失败')));
  }

  function refreshList() {
    rpc('workspaces.list').then((list) => {
      const fresh = JSON.stringify(list || []);
      if (fresh === JSON.stringify(state.list)) return;
      state.list = list || [];
      if (state.route.name === 'list') render();
    }).catch(() => {});
  }

  function onEvent(name, data) {
    if (name === 'workspace.removed') {
      state.list = state.list.filter((w) => w.wid !== data.wid);
      if (state.route.wid === data.wid) { toast(t('这个工作区已被归档')); location.hash = '#/'; return; }
    } else if (name === 'workspace.changed' || name === 'workspace.added') {
      const i = state.list.findIndex((w) => w.wid === data.wid);
      if (i >= 0) state.list[i] = data; else state.list.push(data);
      // 屏幕文字不随事件推送：停在这个工作区的详情页时，最多每秒重新拉取一次。
      if (state.route.name === 'detail' && state.route.wid === data.wid && !detailTimer) {
        detailTimer = setTimeout(() => { detailTimer = null; loadDetail(); }, 1000);
      }
    }
    if (state.route.name === 'list') render();
  }

  // loadDetail 取一次详情并按需更新页面；返回的 Promise 总会完成，方便调用方接着做事。
  function loadDetail() {
    const wid = state.route.wid;
    if (state.route.name !== 'detail') return Promise.resolve();
    return rpc('workspace.detail', { wid: wid }).then((d) => {
      if (state.route.name !== 'detail' || state.route.wid !== wid) return;
      const fresh = JSON.stringify(d);
      const body = document.getElementById('detail-body');
      // 定时刷新时内容通常没变：不动 DOM，避免打断阅读、选中和滚动。
      if (body && state.detail && fresh === detailJSON) return;
      detailJSON = fresh;
      state.detail = d;
      if (!body) { render(); return; }
      const old = body.querySelector('.screen');
      const left = old ? old.scrollLeft : 0;
      body.replaceChildren(...detailBody());
      const screen = body.querySelector('.screen');
      if (screen) screen.scrollLeft = left;
    }).catch((e) => {
      toast(e.message || t('加载失败'));
      if (e.code === 'not_found') location.hash = '#/';
    });
  }

  function setWaiting(on) { document.body.classList.toggle('waiting', on); }

  // awaitScreen 在按键或发消息之后调用：显示等待提示，并密集地取屏幕文字，
  // 直到内容变了或超时。否则要等下一次定时刷新，按了 ↑ 好几秒看不到结果。
  function awaitScreen(wid) {
    const seq = ++waitSeq;
    const before = state.detail ? state.detail.screen_text : null;
    let i = 0;
    setWaiting(true);
    const step = () => {
      if (seq !== waitSeq) return;
      if (state.route.name !== 'detail' || state.route.wid !== wid) { setWaiting(false); return; }
      loadDetail().then(() => {
        if (seq !== waitSeq) return;
        const now = state.detail ? state.detail.screen_text : null;
        if (now !== before || i >= WAIT_STEPS.length) { setWaiting(false); return; }
        setTimeout(step, WAIT_STEPS[i++]);
      });
    };
    setTimeout(step, WAIT_STEPS[i++]);
  }

  function loadRoute() {
    if (state.conn !== 'online') return;
    const r = state.route;
    if (r.name === 'detail') loadDetail();
    else if (r.name === 'diff' || r.name === 'commit' || r.name === 'pr') loadDiff(r);
    else if (r.name === 'new' || r.name === 'pick') rpc('options.get').then((o) => { state.options = o; render(); }).catch((e) => toast(e.message || t('加载失败')));
    else if (r.name === 'browse') loadFolders(lastFolder(), true);
  }

  function loadDiff(route) {
    return rpc('workspace.diff', { wid: route.wid }).then((d) => {
      if (state.route !== route) return;
      state.diff = d;
      render();
    }).catch((e) => {
      if (state.route !== route) return;
      if (e.code === 'not_found') { location.hash = '#/'; return; }
      state.diff = { files: [], err: td(e.message || t('加载失败')) };
      render();
    });
  }

  // ---------- 路由 ----------

  function parseRoute() {
    const hash = location.hash || '#/';
    let m;
    if ((m = hash.match(/^#\/w\/([^/]+)\/diff\/(commit|pr)$/))) return { name: m[2], wid: decodeURIComponent(m[1]) };
    if ((m = hash.match(/^#\/w\/([^/]+)\/diff$/))) return { name: 'diff', wid: decodeURIComponent(m[1]) };
    if ((m = hash.match(/^#\/w\/([^/]+)$/))) return { name: 'detail', wid: decodeURIComponent(m[1]) };
    if (hash === '#/new') return { name: 'new' };
    if (hash === '#/new/pick' || hash === '#/new/browse') {
      if (state.conn === 'online' && !canBrowse()) {
        history.replaceState(null, '', '#/new');
        return { name: 'new' };
      }
      return { name: hash === '#/new/pick' ? 'pick' : 'browse' };
    }
    if (hash === '#/settings') return { name: 'settings' };
    return { name: 'list' };
  }

  window.addEventListener('hashchange', () => {
    if (state.route.name === 'browse') {
      folderSeq++;
      state.picker = newPicker();
    }
    const prev = state.route;
    state.route = parseRoute();
    const target = prev.name === 'diff' && prev.wid === state.route.wid && state.diff && state.diff.git;
    gitDraft = (state.route.name === 'commit' || state.route.name === 'pr') ? { expected: target && target.target } : null;
    state.detail = null;
    detailJSON = '';
    state.diff = null;
    render();
    loadRoute();
  });

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && (state.conn === 'offline' || state.conn === 'away')) { clearTimeout(retryTimer); retry = 0; connect(); }
    reportVisible();
  });

  // 页面已经开着时点了通知：Service Worker 发消息过来，切到那个工作区。
  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.addEventListener('message', (e) => { if (e.data && e.data.open) openWorkspace(e.data.open); });
  }

  // daemon 只在状态变化时发事件。agent 持续输出时状态一直是「进行中」，没有事件，
  // 屏幕文字和靠输出推断的状态都要靠页面自己定时拉取：详情页每 3 秒，列表页每 6 秒；页面不可见时不拉。
  setInterval(() => {
    if (document.hidden || state.conn !== 'online') return;
    pollTick++;
    if (state.route.name === 'detail') loadDetail();
    else if (state.route.name === 'list') { if (pollTick % 2 === 0) refreshList(); }
    // 别的页面不拉数据：隔 6 秒报一次在前台，免得 Mac 以为页面被挂起了而开始推送。
    else if (pollTick % 2 === 0) reportVisible();
  }, 3000);

  // ---------- 视图 ----------

  const widHash = (wid) => '#/w/' + encodeURIComponent(wid);
  const summaryOf = (wid) => state.list.find((w) => w.wid === wid);
  const connBadge = () => h('span', { class: 'conn conn-' + state.conn }, CONN_LABEL[state.conn] || '');
  const badge = (w) => h('span', { class: 'badge st-' + w.state }, STATE_LABEL[w.state] || w.state || '');
  const agentChip = (w) => (w.agent_label ? h('span', { class: 'agent', title: t('正在这个工作区里干活的 agent') }, td(w.agent_label)) : null);
  const metaLine = (w) => [w.repo, w.branch].filter(Boolean).join(' · ');

  function since(at) {
    const ts = Date.parse(at);
    if (!ts) return '';
    const mins = Math.floor((Date.now() - ts) / 60000);
    if (mins < 1) return t('刚刚');
    if (mins < 60) return mins + t(' 分钟前');
    if (mins < 1440) return Math.floor(mins / 60) + t(' 小时前');
    return Math.floor(mins / 1440) + t(' 天前');
  }

  function groupOf(w) {
    if (w.state === 'blocked' || w.state === 'error') return 0;
    if (w.state === 'done' && (w.diff_add + w.diff_del) > 0 && w.review_state === 'none') return 1;
    if (w.state === 'working') return 2;
    return 3;
  }

  function page(title, backHref, main, footer, action) {
    return h('div', { class: 'page' },
      h('header', { class: 'bar' },
        backHref ? h('a', { class: 'back', href: backHref, 'aria-label': t('返回') }, '←') : null,
        h('h1', null, title), connBadge(), action),
      main, footer);
  }

  // macTitle 是列表页的标题：当前这台 Mac 的名字；配对过不止一台时是一个下拉框，用来切换。
  function macTitle() {
    const cur = macs.current(), all = macs.all();
    if (!cur) return 'Hivetty';
    if (all.length < 2) return macs.label(cur);
    const sel = h('select', { class: 'macs', 'aria-label': t('切换 Mac'), onchange: (e) => switchMac(e.target.value) },
      all.map((m) => h('option', { value: m.id, selected: m.id === cur.id }, macs.label(m))));
    sel.value = cur.id;
    return sel;
  }

  function viewNotice() {
    const cur = macs.current(), others = macs.all().length > 1;
    return page(macTitle(), null, h('main', null,
      state.notice ? h('p', { class: 'warn' }, state.notice) : null,
      state.conn === 'unpaired' ? h('p', { class: 'empty' }, t('请在 Mac 上打开 Hivetty → 设置 → 远程访问 → 添加设备，然后用这部手机扫码。')) : null,
      state.conn === 'unpaired' ? pairBox() : null,
      // 这台配不上了、但还配对着别的 Mac：可以把它从列表里拿掉，上面的下拉框可以切到别的。
      state.conn === 'unpaired' && cur && others
        ? h('p', null, h('button', { onclick: forgetMac }, t('从列表里移除「{name}」').replace('{name}', macs.label(cur)))) : null));
  }

  function viewList() {
    const groups = [[t('等你处理'), []], [t('做完待评审'), []], [t('进行中'), []], [t('其他'), []]];
    state.list.slice().sort((a, b) => (Date.parse(b.state_at) || 0) - (Date.parse(a.state_at) || 0))
      .forEach((w) => groups[groupOf(w)][1].push(w));
    const body = [];
    for (const [title, items] of groups) {
      if (!items.length) continue;
      body.push(h('h2', { class: 'group' }, title + ' · ' + items.length));
      for (const w of items) {
        body.push(h('a', { class: 'card', href: widHash(w.wid) },
          h('div', { class: 'row' }, h('strong', { class: 'name' }, w.name || w.wid), agentChip(w), badge(w)),
          h('div', { class: 'meta' }, metaLine(w)),
          w.last_line ? h('div', { class: 'last' }, w.last_line) : null,
          (w.diff_add || w.diff_del) ? h('div', { class: 'stat' },
            h('span', { class: 'add' }, '+' + w.diff_add), ' ', h('span', { class: 'del' }, '−' + w.diff_del),
            REVIEW_LABEL[w.review_state] ? ' · ' + REVIEW_LABEL[w.review_state] : '') : null));
      }
    }
    if (!state.list.length) body.push(h('p', { class: 'empty' }, state.conn === 'online' ? t('还没有工作区，点右上角新建任务。') : t('正在连接…')));
    return page(macTitle(), null, h('main', null, body), null, [
      h('a', { class: 'icon', href: '#/settings', 'aria-label': t('设置') }, '⚙'),
      h('button', { class: 'primary', onclick: () => { location.hash = '#/new'; } }, t('新建任务'))]);
  }

  // pairBox 是「粘贴配对链接」的输入框：未配对页和设置页都有。
  function pairBox() {
    const input = h('textarea', { id: 'f-pair', name: 'pair', rows: '2', placeholder: t('粘贴配对链接'), 'aria-label': t('粘贴配对链接'), autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false' });
    return h('div', { class: 'pairbox' },
      h('p', { class: 'meta' }, t('在 Mac 的「添加设备」里复制链接，粘贴到这里。')),
      input,
      h('button', { onclick: () => pairFromLink(input.value) }, t('配对')));
  }

  const PUSH_HINT = {
    insecure: t('经中继访问时才能开启通知'),
    unsupported: t('这个浏览器或 Mac 上的 Hivetty 不支持通知'),
    'ios-install': t('先把这个页面添加到主屏幕：点分享按钮 → 添加到主屏幕，然后从主屏幕打开'),
    denied: t('通知被关掉了，到系统设置里允许 Hivetty 的通知'),
  };

  function viewSettings() {
    const st = pushStatus(), on = st === 'ready' && pushOn();
    const body = [h('h2', { class: 'group' }, t('通知'))];
    if (st !== 'ready') {
      body.push(h('p', { class: 'meta' }, PUSH_HINT[st]));
    } else {
      body.push(h('label', { class: 'check' },
        h('input', { type: 'checkbox', checked: on || pushBusy, disabled: pushBusy, onchange: (e) => { if (e.target.checked) enablePush(); else disablePush(); } }),
        t('agent 等你确认或做完时通知这部手机')));
      if (on) body.push(h('button', { onclick: () => act(rpc('push.test'), t('已发送，几秒内应收到通知')) }, t('发送测试通知')));
    }
    body.push(h('h2', { class: 'group' }, t('添加 Mac')), pairBox());
    return page(t('设置'), '#/', h('main', null, body));
  }

  function detailBody() {
    const d = state.detail, wid = state.route.wid;
    if (!d) return [h('p', { class: 'empty' }, t('加载中…'))];
    const out = [h('section', { class: 'status' }, agentChip(d), badge(d),
      h('span', { class: 'meta' }, [td(d.state_detail), since(d.state_at)].filter(Boolean).join(' · ')),
      h('span', { class: 'meta' }, metaLine(d)))];
    const p = d.permission;
    if (p) {
      const decide = (key, okMsg) => act(rpc('workspace.key', { wid: wid, key: key, permission_seq: p.seq }).then(() => awaitScreen(wid)), okMsg);
      out.push(h('section', { class: 'perm' },
        h('h2', null, t('想执行 ') + p.tool),
        p.input ? h('pre', null, p.input) : null,
        p.can_decide
          ? h('div', { class: 'row' },
            h('button', { class: 'primary', onclick: () => decide('allow', t('已允许')) }, t('允许')),
            h('button', { class: 'danger', onclick: () => decide('deny', t('已拒绝')) }, t('拒绝')))
          : h('p', { class: 'meta' }, t('这个 agent 不支持直接应答，请对照下面的屏幕文字，用底部的按键操作。'))));
    }
    if (d.last_message) out.push(h('section', null, h('h2', null, t('最新回复')), h('div', { class: 'reply' }, d.last_message)));
    const open = wid in state.screenOpen ? state.screenOpen[wid] : !d.last_message;
    const screen = h('details', open ? { open: true } : null,
      h('summary', null, t('屏幕文字'), h('span', { class: 'wait' }, t(' · 等待终端…'))), h('pre', { class: 'screen' }, d.screen_text || t('（空）')));
    screen.addEventListener('toggle', () => { state.screenOpen[wid] = screen.open; });
    out.push(screen);
    // 远端改动数不会主动去取，不显示成 +0 −0。
    if ((d.repo || '').startsWith('SSH · ')) out.push(h('a', { class: 'button wide', href: widHash(wid) + '/diff' }, t('查看远端改动')));
    else out.push(h('a', { class: 'button wide', href: widHash(wid) + '/diff' }, t('查看改动  +') + d.diff_add + ' −' + d.diff_del));
    return out;
  }

  function viewDetail() {
    const wid = state.route.wid;
    const s = state.detail || summaryOf(wid) || { name: wid };
    const input = h('textarea', { name: 'message', rows: '2', placeholder: t('给 agent 发一段话…'), 'aria-label': t('给 agent 发一段话') });
    input.value = state.drafts[wid] || '';
    input.addEventListener('input', () => { state.drafts[wid] = input.value; });
    // 纯终端的工作区里没有 agent 来看图，不显示附图入口。
    const att = canAttach() && s.agent && s.agent !== 'shell' ? attachControls(wid, '+') : null;
    const send = h('button', { class: 'primary', onclick: () => {
      const text = input.value.trim();
      if (!text && !(att && attached(wid).length)) return;
      send.disabled = true;
      const done = imagesReady(wid).then((ids) => rpc('workspace.send', ids.length ? { wid: wid, text: text, images: ids } : { wid: wid, text: text }))
        .then(() => { input.value = ''; state.drafts[wid] = ''; state.attach[wid] = []; paintAttach(wid); awaitScreen(wid); });
      act(done, t('已发送'));
      done.catch(() => {}).then(() => { send.disabled = false; });
    } }, t('发送'));
    // 按键的结果只能在屏幕文字里看到：按下时展开屏幕文字，并等终端重绘。
    const press = (key) => {
      state.screenOpen[wid] = true;
      const screen = document.querySelector('#detail-body details');
      if (screen) screen.open = true;
      act(rpc('workspace.key', { wid: wid, key: key }).then(() => awaitScreen(wid)));
    };
    const keys = KEYS.map(([key, label, name]) => h('button', { 'aria-label': name || null, onclick: () => press(key) }, label));
    return page(s.name || wid, '#/', h('main', { id: 'detail-body' }, detailBody()),
      h('footer', { class: 'composer' }, h('div', { class: 'keys' }, keys), att ? [att.strip, att.input] : null,
        h('div', { class: 'row' }, att ? att.button : null, input, send)));
  }

  function fileBlock(f) {
    const pre = h('pre', { class: 'diff' });
    const block = h('details', { class: 'file' },
      h('summary', null, f.path, ' ', h('span', { class: 'add' }, '+' + f.add), ' ', h('span', { class: 'del' }, '−' + f.del)),
      pre,
      f.truncated ? h('p', { class: 'warn' }, t('这个文件的改动太大，只显示了开头，完整内容请在 Mac 上查看。')) : null);
    // 展开时才生成各行，避免大 diff 一次性创建上万个节点。
    block.addEventListener('toggle', () => {
      if (!block.open || pre.childNodes.length) return;
      for (const line of f.text.split('\n')) {
        let cls = '';
        if (line.startsWith('+') && !line.startsWith('+++')) cls = 'add';
        else if (line.startsWith('-') && !line.startsWith('---')) cls = 'del';
        else if (line.startsWith('@@')) cls = 'hunk';
        pre.append(h('span', cls ? { class: cls } : null, line + '\n'));
      }
    });
    return block;
  }

  function viewDiff() {
    const wid = state.route.wid, d = state.diff;
    const body = [];
    if (!d) body.push(h('p', { class: 'empty' }, t('加载中…')));
    else {
      if (d.err) body.push(h('p', { class: 'warn' }, td(d.err)));
      if (gitResult && gitResult.wid === wid) body.push(gitStatus(gitResult));
      if (state.features.includes('git') && d.git) {
        const path = widHash(wid) + '/diff/';
        body.push(h('section', { class: 'git-card', 'aria-label': 'Git' }, gitTargetLine(d.git),
          h('div', { class: 'row' },
            d.git.can_commit ? h('a', { class: 'button', href: path + 'commit' }, t('提交改动')) : null,
            d.git.can_pr ? h('a', { class: 'button', href: path + 'pr' }, t('创建草稿 PR')) : null)));
      }
      if (!d.err && !d.files.length) body.push(h('p', { class: 'empty' }, t('没有改动。')));
      for (const f of d.files) body.push(fileBlock(f));
    }
    const done = () => { location.hash = widHash(wid); };
    const note = h('textarea', { name: 'note', rows: '3', placeholder: t('写清楚要改什么，会直接发给 agent'), 'aria-label': t('打回说明'), hidden: true });
    const reject = h('button', { class: 'danger', onclick: () => {
      if (note.hidden) { note.hidden = false; note.focus(); reject.textContent = t('发送打回意见'); return; }
      const text = note.value.trim();
      if (!text) { toast(t('请写明要改什么')); return; }
      act(rpc('workspace.review', { wid: wid, verdict: 'rejected', note: text }).then(done), t('已打回，意见已发给 agent'));
    } }, t('打回'));
    const approve = h('button', { class: 'primary', onclick: () => {
      act(rpc('workspace.review', { wid: wid, verdict: 'approved', note: '' }).then(done), d && d.no_merge ? t('已通过') : t('已通过，合并请在 Mac 上操作'));
    } }, t('通过'));
    const s = summaryOf(wid) || {};
    // 还没加载完时不知道能不能评审，先不显示按钮；SSH 工作区没连上时也不显示。
    if (!d || d.read_only) return page(t('改动 · ') + (s.name || wid), widHash(wid), h('main', null, body));
    return page(t('改动 · ') + (s.name || wid), widHash(wid), h('main', null, body),
      h('footer', { class: 'composer' }, note, h('div', { class: 'row' }, approve, reject)));
  }

  function gitTargetLine(git, pr) {
    return h('p', { class: 'git-target' }, h('strong', null, pr ? git.github : git.repo),
      h('code', null, git.branch || t('游离 HEAD')));
  }

  function gitStatus(result) {
    const children = [result.message];
    if (/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/\d+$/.test(result.url || '')) {
      children.push(' ', h('a', { href: result.url, target: '_blank', rel: 'noopener noreferrer' }, t('打开 PR')));
    }
    return h('p', { class: result.error ? 'warn' : 'git-result', role: 'status' }, children);
  }

  function viewGitAction() {
    const { wid, name } = state.route, back = widHash(wid) + '/diff';
    const commit = name === 'commit', label = commit ? t('提交改动') : t('创建草稿 PR');
    const target = state.features.includes('git') && state.diff && state.diff.git;
    const s = summaryOf(wid) || {};
    if (!state.diff) return page(label, back, h('main', null, h('p', { class: 'empty' }, t('加载中…'))));
    if (!target || !(commit ? target.can_commit : target.can_pr)) {
      return page(label, back, h('main', null, h('p', { class: 'warn' }, state.diff.err || t('当前工作区无法执行这项 Git 操作'))));
    }

    if (!gitDraft || gitDraft.message === undefined) {
      const expected = (gitDraft && gitDraft.expected) || target.target;
      gitDraft = { expected, message: '', title: s.name || '', body: '', base: target.base, error: '', submitting: false, stale: false };
    }
    const d = gitDraft;
    if (d.expected !== target.target && !d.stale) {
      d.stale = true;
      d.error = [d.error, t('Git 目标已变化，请刷新改动后重试')].filter(Boolean).join(' ');
    }
    const field = (key, title, max, rows = 0) => {
      const id = 'git-' + key;
      const input = h(rows ? 'textarea' : 'input', { id: id, name: key, rows: rows || null, maxlength: max,
        required: key !== 'body', oninput: () => { d[key] = input.value; } });
      input.value = d[key];
      return [h('label', { for: id }, title), input];
    };
    const fields = commit ? field('message', t('提交说明'), 8192, 3) : [
      ...field('title', t('PR 标题'), 256), ...field('base', t('目标分支'), 256), ...field('body', t('PR 描述（选填）'), 32768, 4),
    ];
    const hint = commit ? t('本次会暂存并提交这个工作区的全部本地改动，包括未跟踪文件。')
      : t('推送当前分支中已提交的改动到 origin，然后在 GitHub 创建草稿 PR。');
    const submit = h('button', { class: 'primary', type: 'submit', disabled: !!gitPending || d.stale || state.conn !== 'online' },
      d.submitting ? t('正在执行…') : label);
    const error = h('p', { class: 'warn', role: 'alert', hidden: !d.error }, d.error);
    const cancel = h('a', { class: 'button', href: back }, d.stale || d.submitting ? t('返回改动') : t('取消'));
    const form = h('form', { class: 'git-card git-form', onsubmit: (e) => {
      e.preventDefault();
      if (gitPending || d.stale || state.conn !== 'online') return;
      if (!(commit ? d.message : d.title).trim()) {
        error.textContent = commit ? t('提交说明不能为空') : t('PR 标题不能为空');
        error.hidden = false;
        return;
      }
      d.error = '';
      error.hidden = true;
      d.submitting = submit.disabled = true;
      submit.textContent = t('正在执行…');
      cancel.textContent = t('返回改动');
      const operation = gitPending = { wid };
      const params = commit ? { message: d.message } : { title: d.title, base: d.base, body: d.body };
      rpc('workspace.' + name, { wid: wid, target: d.expected, ...params }, 80000).then((result) => {
        if (gitPending !== operation) return;
        gitPending = null;
        gitResult = commit ? { wid: wid, message: t('已提交') + (result.hash ? ' ' + result.hash : '') }
          : { wid: wid, url: result.url, message: result.existing ? t('这个分支已有一个打开的 PR') : t('草稿 PR 已创建') };
        refreshList();
        if (gitDraft === d) location.hash = back;
        else if (state.route.wid === wid && state.route.name === 'diff') loadDiff(state.route);
        else { toast(gitResult.message); render(); }
      }).catch((e) => {
        if (gitPending !== operation) return;
        d.error = td(e.message || t('操作失败'));
        if (gitDraft !== d) {
          gitPending = null;
          gitResult = { wid, message: d.error, error: true };
          toast(d.error);
          if (state.route.wid === wid && state.route.name === 'diff') loadDiff(state.route);
          else render();
          return;
        }
        d.stale = e.code === 'stale' || e.code === 'timeout' || e.code === 'offline';
        // A failed commit can still have staged files. Refresh the target before another attempt.
        const refresh = !d.stale && state.conn === 'online' && e.code !== 'not_found' ? loadDiff(state.route) : Promise.resolve();
        refresh.finally(() => {
          if (gitPending !== operation) return;
          gitPending = null;
          d.submitting = false;
          if (e.code === 'not_found' && gitDraft === d) location.hash = '#/';
          else render();
        });
      });
    } }, gitTargetLine(target, !commit), h('p', { class: 'meta' }, hint), fields, error,
      h('div', { class: 'row git-actions' }, submit, cancel));
    return page(label, back, h('main', null, form));
  }

  function viewNew() {
    const o = state.options, d = state.newTask;
    if (!o) return page(t('新建任务'), '#/', h('main', null, h('p', { class: 'empty' }, t('加载中…'))));
    if (!o.agents.length || (!o.repos.length && !canBrowse())) {
      return page(t('新建任务'), '#/', h('main', null, h('p', { class: 'empty' }, t('没有可用的仓库或 agent，请先在 Mac 上创建一个工作区。'))));
    }
    // 没选过，或者选的这台 Mac 用不了（切换了 Mac、旧版本不能浏览、仓库不在列表里了）：默认第一个最近仓库。
    const usable = d.sel && (d.sel.dir ? canBrowse() : o.repos.some((r) => r.id === d.sel.repo));
    if (!usable) d.sel = o.repos.length ? repoSel(o.repos[0]) : null;
    const worktree = h('input', { type: 'checkbox', id: 'f-wt', name: 'worktree', onchange: () => { d.worktree = worktree.checked; } });
    const syncWorktree = () => {
      const git = !!(d.sel && d.sel.git);
      worktree.disabled = !git;
      worktree.checked = git && d.worktree !== false;
    };
    let where;
    if (canBrowse()) {
      // 「目录」一栏点开是选择器：最近仓库，或者浏览 Mac 上的文件夹。
      where = h('a', { id: 'f-dir', class: 'field', href: '#/new/pick', 'aria-labelledby': 'l-dir f-dir' }, d.sel
        ? [h('strong', null, d.sel.name), d.sel.git ? h('span', { class: 'tag' }, 'git') : null, d.sel.display ? h('span', { class: 'meta' }, d.sel.display) : null]
        : h('span', { class: 'meta' }, t('请选择目录')));
    } else {
      // 旧版本的 Mac 不能浏览文件夹：只有最近仓库的下拉框。
      where = h('select', { id: 'f-dir', name: 'repo', onchange: () => {
        d.sel = repoSel(o.repos.find((r) => r.id === where.value));
        d.worktree = null;
        syncWorktree();
      } }, o.repos.map((r) => h('option', { value: r.id, selected: !!(d.sel && d.sel.repo === r.id) }, r.name + (r.git ? '' : t('（非 git 目录）')))));
    }
    syncWorktree();
    const agent = h('select', { id: 'f-agent', name: 'agent', onchange: () => { d.agent = agent.value; } }, o.agents.map((a) => h('option', { value: a.name }, a.label)));
    if (o.agents.some((a) => a.name === d.agent)) agent.value = d.agent;
    const prompt = h('textarea', { id: 'f-prompt', name: 'prompt', rows: '6', placeholder: t('描述要做的事…'), oninput: () => { d.prompt = prompt.value; } });
    prompt.value = d.prompt;
    const att = canAttach() ? attachControls(NEW_TASK, t('添加图片')) : null;
    const submit = h('button', { class: 'primary wide', disabled: d.submitting, onclick: () => {
      if (d.submitting) return;
      const text = prompt.value.trim();
      if (!d.sel) { toast(t('请选择目录')); return; }
      if (!text) { toast(t('请填写任务描述')); return; }
      const req = { agent: agent.value, worktree: worktree.checked, prompt: text };
      if (d.sel.dir) req.dir = d.sel.dir; else req.repo_id = d.sel.repo;
      d.submitting = true;
      submit.disabled = true;
      // 建 worktree 可能要几秒到几十秒，超时放宽到 60 秒。
      imagesReady(NEW_TASK).then((ids) => {
        if (d !== state.newTask) return;
        if (ids.length) req.images = ids;
        return rpc('workspace.create', req, 60000);
      })
        .then((w) => {
          if (d !== state.newTask) return;
          state.attach[NEW_TASK] = [];
          state.newTask = newDraft();
          toast(t('已创建'));
          location.hash = widHash(w.wid);
        })
        .catch((e) => {
          if (d !== state.newTask) return;
          d.submitting = false;
          if (state.route.name === 'new') render();
          toast(e.message || t('创建失败'));
        });
    } }, t('开始'));
    return page(t('新建任务'), '#/', h('main', null,
      // 「目录」一栏是个链接，label 只能配表单控件，所以它的标题用普通元素，链接自己用 aria-labelledby 带上标题。
      canBrowse() ? h('div', { class: 'label', id: 'l-dir' }, t('目录')) : h('label', { for: 'f-dir' }, t('仓库')), where,
      h('label', { for: 'f-agent' }, 'Agent'), agent,
      h('div', { class: 'check' }, worktree, h('label', { for: 'f-wt' }, t('在独立的 worktree 分支里做（推荐）'))),
      h('label', { for: 'f-prompt' }, t('任务描述')), prompt,
      att ? [att.strip, att.input, h('p', null, att.button)] : null,
      h('p', null, submit)));
  }

  // viewPick 是选目录的第一页：最近仓库，和进入浏览的入口。
  function viewPick() {
    const o = state.options, body = [];
    if (!o) body.push(h('p', { class: 'empty' }, t('加载中…')));
    else if (o.repos.length) {
      body.push(h('h2', { class: 'group' }, t('最近')));
      for (const r of o.repos) {
        body.push(h('button', { class: 'card row', onclick: () => choose(repoSel(r)) },
          h('strong', { class: 'name' }, r.name), r.git ? h('span', { class: 'tag' }, 'git') : null));
      }
    }
    if (canBrowse()) {
      body.push(h('a', { class: 'card row', href: '#/new/browse' }, h('strong', { class: 'name' }, t('浏览 Mac 上的文件夹…')), '›'));
    }
    return page(t('选择目录'), '#/new', h('main', null, body));
  }

  // viewBrowse 浏览 Mac 家目录下的文件夹：点一行进入，git 仓库可以直接「选择」，底部按钮选当前所在的文件夹。
  function viewBrowse() {
    const p = state.picker, list = p.list;
    const crumbs = window.HVFolders.crumbs(list);
    const body = [h('nav', { class: 'crumbs' }, crumbs.flatMap((c, i) => [
      i ? h('span', { class: 'sep' }, '/') : null,
      h('button', { class: 'crumb', onclick: () => loadFolders(c.path) }, c.label)]))];
    if (p.error) body.push(h('p', { class: 'warn' }, td(p.error)));
    else if (!list) body.push(h('p', { class: 'empty' }, t('加载中…')));
    else {
      if (!list.entries.length) body.push(h('p', { class: 'empty' }, t('这里没有文件夹')));
      for (const e of list.entries) {
        const display = list.display + '/' + e.name;
        body.push(h('div', { class: 'card row folder', role: 'button', tabindex: '0', onclick: () => loadFolders(e.path) },
          h('span', { class: 'name' }, e.name),
          e.git ? h('span', { class: 'tag' }, 'git') : null,
          e.git ? h('button', { onclick: (ev) => { ev.stopPropagation(); choose(dirSel(e.path, e.name, display, true)); } }, t('选择')) : null));
      }
      if (list.truncated) body.push(h('p', { class: 'meta' }, t('只显示了前 500 个文件夹')));
    }
    const here = crumbs[crumbs.length - 1].label;
    const footer = list && !p.error
      ? h('footer', { class: 'composer' }, h('button', { class: 'primary wide', disabled: p.loading,
        onclick: () => choose(dirSel(list.path, here, list.display, list.git)) }, t('选择「{name}」').replace('{name}', here)))
      : null;
    return page(t('Mac 上的文件夹'), '#/new/pick', h('main', { class: p.loading ? 'loading' : '' }, body), footer);
  }

  function render() {
    let view;
    if (state.conn === 'unpaired' || state.conn === 'outdated' || state.conn === 'unsupported') view = viewNotice();
    else if (state.route.name === 'detail') view = viewDetail();
    else if (state.route.name === 'diff') view = viewDiff();
    else if (state.route.name === 'commit' || state.route.name === 'pr') view = viewGitAction();
    else if (state.route.name === 'new') view = viewNew();
    else if (state.route.name === 'pick') view = viewPick();
    else if (state.route.name === 'browse') view = viewBrowse();
    else if (state.route.name === 'settings') view = viewSettings();
    else view = viewList();
    // 事件或定时刷新会重绘当前页面：同一页面内保留滚动位置。
    const key = state.conn === 'online' ? location.hash || '#/' : state.conn;
    const prev = $app.querySelector('main');
    const top = prev && key === renderedRoute ? prev.scrollTop : 0;
    renderedRoute = key;
    $app.replaceChildren(view);
    const next = $app.querySelector('main');
    if (next && top) next.scrollTop = top;
  }

  window.HVPush.start(window);

  // takeOpen 处理点通知打开的地址（#open=<Mac>:<工作区>）：读完立刻从地址栏拿掉，切到那台 Mac，把地址换成那个工作区的。
  function takeOpen() {
    const open = window.HVPush.parseOpen(location.hash);
    if (!open) return;
    const known = macs.select(open.mac);
    history.replaceState(null, '', location.pathname + (known && open.wid ? widHash(open.wid) : ''));
  }

  pairIfNeeded()
    .catch(() => { state.notice = t('配对失败，请检查网络后在 Mac 上重新生成二维码。'); })
    .then(() => { takeOpen(); state.route = parseRoute(); connect(); });
})();
