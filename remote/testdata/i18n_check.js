'use strict';
// 由 TestWebConsoleLanguageFollowsThePhone 启动：检查网页端按手机语言显示文字（remote/web/i18n.js）。
// 用法：node i18n_check.js <i18n.js 的路径> <语言标签，逗号分隔>；输出选中的语言和两条文字的显示结果。
const [, , path, langs] = process.argv;
Object.defineProperty(globalThis, 'navigator', { value: { languages: langs ? langs.split(',') : [], language: '' }, configurable: true });
require(path);
const { lang, t } = globalThis.HVI18n;
const { td } = globalThis.HVI18n;
console.log([lang, t('新建任务'), t('feat/login 分支'), td('等待输入'), td('运行中: npm test'), td('终端'), td('需要写权限')].join('|'));
