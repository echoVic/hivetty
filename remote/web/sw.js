'use strict';
// Service Worker：页面没开着时接收推送、显示通知；点通知打开对应 Mac 的那个工作区。
// 通知的文字由 push.js 的 HVPush.notification 组装，这里只管和浏览器打交道。
importScripts('daemon_texts.js', 'i18n.js', 'push.js');

// 新版本装好就接管，不等旧页面全部关掉：这里没有缓存，换版本没有风险。
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

self.addEventListener('push', (e) => {
  let payload = null;
  try { payload = e.data ? e.data.json() : null; } catch (err) { payload = null; }
  const n = self.HVPush.notification(payload, self.HVI18n.t, self.HVI18n.td);
  e.waitUntil(self.registration.showNotification(n.title, n.options));
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const d = e.notification.data || {};
  e.waitUntil((async () => {
    const pages = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    if (pages.length) {
      // 页面已经开着：让它自己切到那台 Mac 的那个工作区。
      if (d.mac) pages[0].postMessage({ open: { mac: d.mac, wid: d.wid || '' } });
      return pages[0].focus();
    }
    return self.clients.openWindow(d.mac ? './' + self.HVPush.openHash(d) : './');
  })());
});
