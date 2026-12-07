'use strict';
// 新建任务时浏览 Mac 上的文件夹（协议方法 fs.list）：拆面包屑，以及「上次浏览到的位置」存在哪个键下。
(function (root) {
  // crumbs 把 fs.list 的结果拆成面包屑：第一段是家目录「~」，之后每个文件夹一段，path 是点它时要读的路径。
  // 还没有结果（第一次读取就失败）时只有「~」，path 为空表示家目录。
  function crumbs(list) {
    const home = [{ label: '~', path: '' }];
    if (!list || !list.path || !list.display) return home;
    if (list.display === '~') return [{ label: '~', path: list.path }];
    const tail = list.display.slice(1);
    if (list.display.slice(0, 2) !== '~/' || !list.path.endsWith(tail)) return home;
    let p = list.path.slice(0, list.path.length - tail.length);
    const out = [{ label: '~', path: p }];
    for (const seg of tail.slice(1).split('/')) {
      p += '/' + seg;
      out.push({ label: seg, path: p });
    }
    return out;
  }

  // lastKey 是保存某台 Mac 上次浏览位置的 localStorage 键。
  function lastKey(macId) {
    return 'hv.folder.' + (macId || 'direct');
  }

  root.HVFolders = { crumbs: crumbs, lastKey: lastKey };
})(typeof globalThis !== 'undefined' ? globalThis : this);
