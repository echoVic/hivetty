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
    "图片上传失败": "Image upload failed",
    "一条消息最多附 4 张图片": "You can attach up to 4 images to a message",
    "无法读取这张图片": "Couldn't read this image",
    "有图片没传上去：点它重传，或者删掉": "An image didn't upload. Tap it to retry, or remove it.",
    "重新上传": "Retry upload",
    "移除图片": "Remove image",
    "添加图片": "Add images",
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
    "查看远端改动": "View remote changes",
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
    "目录": "Folder",
    "请选择目录": "Choose a folder",
    "选择目录": "Choose a folder",
    "最近": "Recent",
    "浏览 Mac 上的文件夹…": "Browse folders on the Mac…",
    "Mac 上的文件夹": "Folders on the Mac",
    "这里没有文件夹": "No folders here",
    "只显示了前 500 个文件夹": "Showing the first 500 folders",
    "选择": "Choose",
    "选择「{name}」": "Choose “{name}”",
    "这不是 Hivetty 的配对链接": "This is not a Hivetty pairing link",
    "这条链接属于另一个中继，请用手机直接打开它": "This link belongs to another relay. Open it directly on the phone.",
    "通知已开启": "Notifications are on",
    "开启通知失败": "Could not turn on notifications",
    "设置": "Settings",
    "粘贴配对链接": "Paste a pairing link",
    "在 Mac 的「添加设备」里复制链接，粘贴到这里。": "Copy the link from “Add device” on the Mac and paste it here.",
    "配对": "Pair",
    "经中继访问时才能开启通知": "Notifications only work when you connect through a relay",
    "这个浏览器或 Mac 上的 Hivetty 不支持通知": "This browser, or Hivetty on the Mac, does not support notifications",
    "先把这个页面添加到主屏幕：点分享按钮 → 添加到主屏幕，然后从主屏幕打开": "Add this page to the Home Screen first: tap Share → Add to Home Screen, then open it from there",
    "通知被关掉了，到系统设置里允许 Hivetty 的通知": "Notifications are turned off. Allow them for Hivetty in the system settings.",
    "通知": "Notifications",
    "agent 等你确认或做完时通知这部手机": "Notify this phone when an agent needs you or finishes",
    "已发送，几秒内应收到通知": "Sent. The notification should arrive within a few seconds.",
    "发送测试通知": "Send a test notification",
    "添加 Mac": "Add a Mac",
    "Hivetty 有新动态": "Hivetty has an update",
    "任务描述": "Task description",
    "提交改动": "Commit changes",
    "创建草稿 PR": "Create draft PR",
    "游离 HEAD": "Detached HEAD",
    "打开 PR": "Open PR",
    "当前工作区无法执行这项 Git 操作": "This Git action is unavailable in the current workspace",
    "Git 目标已变化，请刷新改动后重试": "The Git target changed. Review the updated diff and try again.",
    "提交说明": "Commit message",
    "PR 标题": "PR title",
    "目标分支": "Base branch",
    "PR 描述（选填）": "PR description (optional)",
    "本次会暂存并提交这个工作区的全部本地改动，包括未跟踪文件。": "This stages and commits all local changes in this worktree, including untracked files.",
    "推送当前分支中已提交的改动到 origin，然后在 GitHub 创建草稿 PR。": "Push the current branch’s commits to origin and create a draft PR on GitHub.",
    "正在执行…": "Working…",
    "提交说明不能为空": "Enter a commit message",
    "PR 标题不能为空": "Enter a PR title",
    "已提交": "Committed",
    "这个分支已有一个打开的 PR": "This branch already has an open PR",
    "草稿 PR 已创建": "Draft PR created",
    "返回改动": "Back to changes",
    "取消": "Cancel",
    "配对失败，请检查网络后在 Mac 上重新生成二维码。": "Pairing failed. Check the network, then create a new QR code on the Mac.",
  };

  // daemon 发来的话（工作区状态说明、错误、Agent 名）。daemon 不知道手机用什么语言，由页面翻译。
  // 译文表 HV_DAEMON_TEXTS 在 daemon_texts.js 里，由 daemontext/english.go 生成，和桌面界面共用；
  // 键是 daemon 代码里的格式串，%s %d %q %v %w 处可以是任意内容，%s %v %w 处的内容再翻译一次。
  const VERB = /%(?:%|[-+# 0]*\d*(?:\.\d+)?[a-zA-Z])/g;
  const HAN = /[\u3400-\u9fff]/;
  let patterns = null;

  function compile() {
    const table = root.HV_DAEMON_TEXTS || {};
    const out = [];
    for (const zh of Object.keys(table)) {
      let src = '', last = 0, weight = 0;
      const nested = [];
      for (const m of zh.matchAll(VERB)) {
        const lit = zh.slice(last, m.index);
        src += lit.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
        weight += lit.length;
        if (m[0] === '%%') { src += '%'; weight++; } else { src += '([\\s\\S]*?)'; nested.push(/[svw]$/.test(m[0])); }
        last = m.index + m[0].length;
      }
      if (!nested.length) continue;
      const tail = zh.slice(last);
      src += tail.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      weight += tail.length;
      // 译文按动词切成几段，中间依次填入参数。
      const pieces = table[zh].split(VERB);
      const verbs = table[zh].match(VERB) || [];
      out.push({ re: new RegExp('^' + src + '$'), pieces, verbs, nested, weight, zh });
    }
    out.sort((a, b) => b.weight - a.weight || (a.zh < b.zh ? -1 : a.zh > b.zh ? 1 : 0));
    return out;
  }

  function translate(s, depth) {
    if (depth > 8 || !HAN.test(s)) return s;
    const table = root.HV_DAEMON_TEXTS || {};
    if (Object.prototype.hasOwnProperty.call(table, s)) return table[s];
    patterns = patterns || compile();
    for (const p of patterns) {
      const m = p.re.exec(s);
      if (!m) continue;
      let out = p.pieces[0], arg = 0;
      p.verbs.forEach((v, i) => {
        if (v === '%%') { out += '%'; } else {
          const g = m[arg + 1];
          out += p.nested[arg] ? translate(g, depth + 1) : g;
          arg++;
        }
        out += p.pieces[i + 1];
      });
      return out;
    }
    // 外面又包了一层（如 "HTTP 500: …"）：翻译冒号后面的部分。
    for (const sep of [': ', '：']) {
      const i = s.indexOf(sep);
      if (i >= 0) {
        const rest = s.slice(i + sep.length);
        const tail = translate(rest, depth + 1);
        if (tail !== rest) return s.slice(0, i) + ': ' + tail;
      }
    }
    return s;
  }

  // td 翻译 daemon 发来的一句话；不认识的原样返回。
  function daemonText(s, en) {
    if (!en || !s || typeof s !== 'string') return s;
    return translate(s, 0);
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
