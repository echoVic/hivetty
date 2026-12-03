'use strict';
// 远程控制台的界面语言。
//
// 页面里的文字以中文为原文，显示前经过 HVI18n.t：手机的语言不是中文时换成下面的英文，
// 没有译文的原样返回。语言只在加载时按浏览器的首选语言定一次。
// 新增界面文字时在 EN 里补上译文（remote/web_test.go 会检查 app.js 里每一处 t('…') 都有）。
(function (root) {
  const EN = {
    'Hivetty 远程控制台': 'Hivetty remote console',
    "进行中": "Working",
    "等你确认": "Needs you",
    "已完成": "Done",
    "空闲": "Idle",
    "出错": "Error",
    "已退出": "Exited",
    "已通过": "Approved",
    "已打回": "Sent back",
    "已合并": "Merged",
    "已连接": "Connected",
    "连接中…": "Connecting…",
    "已断开，重连中…": "Disconnected, reconnecting…",
    "Mac 不在线，重试中…": "Mac is offline, retrying…",
    "↵ 回车": "↵ Enter",
    "退格": "Backspace",
    "上": "Up",
    "下": "Down",
    "清行": "Clear line",
    "清空当前输入行": "Clear the current input line",
    "Android 手机": "Android phone",
    "浏览器": "Browser",
    "尝试次数过多，请一分钟后再试。": "Too many attempts. Try again in a minute.",
    "配对码无效或已过期，请在 Mac 上重新生成。": "The pairing code is invalid or has expired. Create a new one on the Mac.",
    "已切换到另一台 Mac": "Switched to another Mac",
    "连接已断开": "Connection lost",
    "这个浏览器不支持所需的加密功能，请把浏览器或系统升级到较新的版本。": "This browser lacks the encryption features needed. Update the browser or the system.",
    "此设备已被移除，请重新配对。": "This device was removed. Pair it again.",
    "页面版本与 Hivetty 不匹配，请刷新页面。": "The page version does not match Hivetty. Refresh the page.",
    "未连接，请稍后再试": "Not connected. Try again shortly.",
    "请求超时，请重试": "Request timed out. Try again.",
    "操作失败": "Action failed",
    "加载失败": "Loading failed",
    "这个工作区已被归档": "This workspace was archived",
    "正在这个工作区里干活的 agent": "The agent working in this workspace",
    "刚刚": "just now",
    " 分钟前": " min ago",
    " 小时前": " h ago",
    " 天前": " d ago",
    "返回": "Back",
    "切换 Mac": "Switch Mac",
    "请在 Mac 上打开 Hivetty → 设置 → 远程访问 → 添加设备，然后用这部手机扫码。": "On the Mac, open Hivetty → Settings → Remote access → Add device, then scan the code with this phone.",
    "从列表里移除「{name}」": "Remove “{name}” from the list",
    "等你处理": "Needs you",
    "做完待评审": "Done, awaiting review",
    "其他": "Other",
    "还没有工作区，点右上角新建任务。": "No workspaces yet. Tap New task in the top right.",
    "正在连接…": "Connecting…",
    "新建任务": "New task",
    "加载中…": "Loading…",
    "想执行 ": "Wants to run ",
    "已允许": "Allowed",
    "允许": "Allow",
    "已拒绝": "Denied",
    "拒绝": "Deny",
    "这个 agent 不支持直接应答，请对照下面的屏幕文字，用底部的按键操作。": "This agent cannot be answered directly. Read the screen text below and use the keys at the bottom.",
    "最新回复": "Latest reply",
    "屏幕文字": "Screen text",
    " · 等待终端…": " · waiting for the terminal…",
    "（空）": "(empty)",
    "查看改动  +": "View changes  +",
    "给 agent 发一段话…": "Send the agent a message…",
    "给 agent 发一段话": "Send the agent a message",
    "已发送": "Sent",
    "发送": "Send",
    "这个文件的改动太大，只显示了开头，完整内容请在 Mac 上查看。": "This file's change is too large; only the beginning is shown. See the rest on the Mac.",
    "没有改动。": "No changes.",
    "写清楚要改什么，会直接发给 agent": "Say what should change; it goes straight to the agent",
    "打回说明": "What to change",
    "发送打回意见": "Send back with comments",
    "请写明要改什么": "Say what should change",
    "已打回，意见已发给 agent": "Sent back; your comments went to the agent",
    "打回": "Send back",
    "已通过，合并请在 Mac 上操作": "Approved. Merge it on the Mac.",
    "通过": "Approve",
    "改动 · ": "Changes · ",
    "没有可用的仓库或 agent，请先在 Mac 上创建一个工作区。": "No repository or agent available. Create a workspace on the Mac first.",
    "（非 git 目录）": "(not a git folder)",
    "描述要做的事…": "Describe what to do…",
    "请填写任务描述": "Enter a task description",
    "已创建": "Created",
    "创建失败": "Could not create",
    "开始": "Start",
    "仓库": "Repository",
    "在独立的 worktree 分支里做（推荐）": "Work in a separate worktree branch (recommended)",
    "任务描述": "Task description",
    "配对失败，请检查网络后在 Mac 上重新生成二维码。": "Pairing failed. Check the network, then create a new QR code on the Mac.",
  };

  // daemon 发来的固定说法（工作区在做什么、Agent 的名字）。daemon 不知道手机用什么语言，由页面翻译；
  // 和桌面界面用的是同一批说法（见仓库根目录 i18n.go 的 daemonPhrases）。
  const DAEMON = {
    "终端": "Terminal",
    "等待输入": "waiting for input",
    "命令执行中": "command running",
    "终端持续输出中": "terminal is producing output",
    "终端未初始化": "terminal not initialized",
    "无活跃终端": "no active terminal",
    "进程已退出": "process exited",
    "等待按回车继续": "waiting for Enter to continue",
    "等待权限确认": "waiting for a permission decision",
    "等待是否确认": "waiting for a yes / no answer",
    "等待授权确认": "waiting for authorization",
    "等待信任目录确认": "waiting to trust the folder",
    "等待在选项中确认": "waiting for a choice",
  };
  const DAEMON_PREFIXES = [["运行中: ", "running: "], ["疑似", "probably "], ["重命名为 ", "renamed to "]];

  // td 翻译 daemon 发来的一句话；不是固定说法的原样返回。
  function daemonText(s, en) {
    if (!en || !s) return s;
    if (Object.prototype.hasOwnProperty.call(DAEMON, s)) return DAEMON[s];
    for (const [zh, e] of DAEMON_PREFIXES) {
      if (s.startsWith(zh)) return e + daemonText(s.slice(zh.length), en);
    }
    return s;
  }

  function pickLang(tags) {
    for (const tag of tags || []) {
      const l = String(tag || '').toLowerCase();
      if (!l) continue;
      return l === 'zh' || l.startsWith('zh-') ? 'zh' : 'en';
    }
    return 'zh';
  }

  const nav = root.navigator || {};
  const lang = pickLang(nav.languages && nav.languages.length ? nav.languages : [nav.language]);

  root.HVI18n = {
    lang: lang,
    pickLang: pickLang,
    EN: EN,
    t: (s) => (lang === 'en' && Object.prototype.hasOwnProperty.call(EN, s) ? EN[s] : s),
    td: (s) => daemonText(s, lang === 'en'),
  };
})(typeof globalThis !== 'undefined' ? globalThis : this);
