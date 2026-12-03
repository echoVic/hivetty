'use strict';
// 这部手机配对过的 Mac 列表。
//
// 经中继访问时，公司的 Mac 和家里的 Mac 用的是同一个网址（中继的），所以配对信息不能只存一份：
// 每台 Mac 各有自己的房间号、公钥和 token，列表按房间号区分，记着当前用的是哪一台。
// 直连时页面就来自那台 Mac 自己，浏览器按网址分开存，这里只会有一条（id 为 direct）。
// token 只会发给它所属的那台 Mac：同一个房间号的公钥变了，旧 token 立刻作废。
(function (root) {
  const LIST = 'hv.macs', CUR = 'hv.cur', DIRECT = 'direct';
  const LEGACY = ['hv.room', 'hv.pk', 'hv.token', 'hv.device'];

  function open(store) {
    let macs = [];
    try {
      const saved = JSON.parse(store.getItem(LIST) || '[]');
      if (Array.isArray(saved)) macs = saved.filter((m) => m && typeof m.id === 'string' && m.id).map(clean);
    } catch (e) { macs = []; }
    let cur = store.getItem(CUR) || '';

    // 早先的版本只存一份配对信息，接过来当作列表里的第一台。
    if (!macs.length) {
      const room = store.getItem('hv.room') || '', token = store.getItem('hv.token') || '';
      if (room || token) {
        macs.push(clean({ id: room || DIRECT, room: room, pk: store.getItem('hv.pk'), token: token, device: store.getItem('hv.device') }));
        cur = macs[0].id;
      }
    }
    if (!macs.some((m) => m.id === cur)) cur = macs.length ? macs[0].id : '';

    function save() {
      store.setItem(LIST, JSON.stringify(macs));
      store.setItem(CUR, cur);
      for (const k of LEGACY) store.removeItem(k);
    }
    const find = (id) => macs.find((m) => m.id === id) || null;

    return {
      all: () => macs.slice(),
      current: () => find(cur),
      // 切到另一台已保存的 Mac；不存在时返回 false。
      select(id) {
        if (!find(id)) return false;
        cur = id;
        save();
        return true;
      },
      // 登记一台 Mac 并切到它：扫中继的配对码时带房间号，直连配对时房间号为空。
      // 已经登记过的沿用原来的记录；公钥和记录里的不一样，说明不是原来那台，旧 token 作废。
      enroll(room, pk) {
        const id = room || DIRECT;
        let m = find(id);
        if (!m) {
          m = clean({ id: id, room: room, pk: pk });
          macs.push(m);
        } else if (m.pk !== (pk || '')) {
          m.pk = pk || '';
          m.token = '';
          m.device = '';
        }
        cur = id;
        save();
        return m;
      },
      // 改当前这台 Mac 的记录（token、设备号、名字）。
      update(fields) {
        const m = find(cur);
        if (!m) return;
        for (const k of ['token', 'device', 'name']) {
          if (typeof fields[k] === 'string') m[k] = k === 'name' ? fields[k].slice(0, 80) : fields[k];
        }
        save();
      },
      // 从列表里删掉一台；删的是当前这台时换到剩下的第一台。
      remove(id) {
        macs = macs.filter((m) => m.id !== id);
        if (cur === id) cur = macs.length ? macs[0].id : '';
        save();
      },
      // 给人看的名字：Mac 报过名字就用它，没有就按顺序编号。
      label(m) {
        if (m.name) return m.name;
        return macs.length > 1 ? 'Mac ' + (macs.indexOf(m) + 1) : 'Hivetty';
      },
    };
  }

  function clean(m) {
    return {
      id: m.id, room: m.room || '', pk: m.pk || '', token: m.token || '',
      device: m.device || '', name: typeof m.name === 'string' ? m.name.slice(0, 80) : '',
    };
  }

  root.HVMacs = { open: open, DIRECT: DIRECT };
})(typeof globalThis !== 'undefined' ? globalThis : this);
