'use strict';
// 由 TestWebAppBrowsesMacFolders 启动：检查网页端拆面包屑的逻辑（remote/web/folders.js）。
// 用法：node folders_check.js <folders.js 的路径>；全部通过时输出一行 OK。
const assert = require('assert');
require(process.argv[2]);

// 家目录本身只有一段「~」，path 是家目录的真实写法。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me', display: '~' }), [{ label: '~', path: '/Users/me' }]);

// 每一段都能点回去。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me/Documents/GitHub', display: '~/Documents/GitHub' }), [
  { label: '~', path: '/Users/me' },
  { label: 'Documents', path: '/Users/me/Documents' },
  { label: 'GitHub', path: '/Users/me/Documents/GitHub' },
]);

// 名字里有空格、中文和 ~ 也照样拆。
assert.deepStrictEqual(HVFolders.crumbs({ path: '/Users/me/My Projects/新 ~x', display: '~/My Projects/新 ~x' }).map((c) => c.label),
  ['~', 'My Projects', '新 ~x']);

// 还没读到任何文件夹（第一次就失败），或者两种写法对不上：只有「~」，path 为空表示家目录。
assert.deepStrictEqual(HVFolders.crumbs(null), [{ label: '~', path: '' }]);
assert.deepStrictEqual(HVFolders.crumbs({ path: '/x/y', display: '~/z' }), [{ label: '~', path: '' }]);

// 上次浏览的位置按 Mac 分开存。
assert.strictEqual(HVFolders.lastKey('room-abc'), 'hv.folder.room-abc');
assert.strictEqual(HVFolders.lastKey(''), 'hv.folder.direct');

console.log('OK');
