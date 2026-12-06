/* zcard 插件界面加载脚本（/plugin-ui/loader.js，P9、P10、P12）。
 * 由 pluginui.go 与 bridge-host.js 包进同一个闭包（'use strict'），不定义任何全局变量。
 *
 * 1. 页面加载时拉取一次前台界面清单 /api/v1/plugins/ui；没有插件时到此为止，页面上什么都不加。
 * 2. storefront.floating 页面：右下角悬浮按钮（Shadow DOM 隔离样式），首次打开才创建沙箱 iframe，
 *    sandbox="allow-scripts allow-forms"（不给 allow-same-origin），经 zcardBridgeHost 接通道。
 * 3. 注入（清单里只有官方签名插件才有 inject）：同源 import() 插件模块，调用 mount(host)；
 *    挂载点 [data-zcard-slot] 由主题提供，每个渲染函数各自 try/catch，抛错只清空自己那一块。
 * 会员身份只认官方 Classic 主题的登录键 zcard_token；第三方主题一律按访客（P10）。
 */
var API = '/api/v1/plugins';
var VISITOR_KEY = 'zcard_plugin_visitor';
var MEMBER_KEY = 'zcard_token';

function runtimeKey() {
  var el = document.getElementById('zcard-theme-runtime');
  if (!el) return '';
  try { return String(JSON.parse(el.textContent || '{}').key || ''); } catch (e) { return ''; }
}

// 只有 Classic 主题才带会员令牌；读不到存储（隐私模式等）按访客。
function memberToken() {
  if (runtimeKey() !== 'classic') return '';
  try { return localStorage.getItem(MEMBER_KEY) || ''; } catch (e) { return ''; }
}

function readJSON(res) {
  return res.text().then(function (text) {
    try { return text === '' ? null : JSON.parse(text); } catch (e) { throw { code: 'bridge.BAD_RESPONSE', message: '服务返回的不是 JSON', status: res.status }; }
  });
}

// 访客标识：localStorage 里存 {token, id}；内存里缓存同一个 Promise，避免并发重复签发。
var visitorPromise = null;
function visitor(renew) {
  if (renew) {
    visitorPromise = null;
    try { localStorage.removeItem(VISITOR_KEY); } catch (e) { /* 忽略 */ }
  }
  if (visitorPromise) return visitorPromise;
  try {
    var saved = JSON.parse(localStorage.getItem(VISITOR_KEY) || 'null');
    if (saved && typeof saved.token === 'string' && typeof saved.id === 'string') {
      visitorPromise = Promise.resolve(saved);
      return visitorPromise;
    }
  } catch (e) { /* 存储不可用或内容损坏：重新签发 */ }
  visitorPromise = fetch(API + '/visitor', { method: 'POST', credentials: 'same-origin' }).then(function (res) {
    return readJSON(res).then(function (body) {
      if (!res.ok || !body || typeof body.visitor_token !== 'string') throw { code: (body && body.reason) || 'bridge.NETWORK', message: (body && body.message) || '访客标识签发失败', status: res.status };
      var v = { token: body.visitor_token, id: body.visitor_id };
      try { localStorage.setItem(VISITOR_KEY, JSON.stringify(v)); } catch (e) { /* 只在内存里用 */ }
      return v;
    });
  });
  visitorPromise.catch(function () { visitorPromise = null; });
  return visitorPromise;
}

// 调用插件前台接口（bridge 与注入共用）：带访客标识，Classic 下另带会员令牌；访客标识失效时重新签发并重试一次。
function routeCall(pluginId, route, body, method, query, retried) {
  return visitor(false).then(function (v) {
    var url = API + '/' + encodeURIComponent(pluginId) + '/routes/' + encodeURIComponent(route);
    var qs = [];
    for (var k in query) if (Object.prototype.hasOwnProperty.call(query, k)) qs.push(encodeURIComponent(k) + '=' + encodeURIComponent(query[k]));
    if (qs.length) url += '?' + qs.join('&');
    var headers = { 'X-Zcard-Visitor': v.token };
    var token = memberToken();
    if (token) headers.Authorization = 'Bearer ' + token;
    if (method === 'POST') headers['Content-Type'] = 'application/json';
    return fetch(url, { method: method, headers: headers, body: method === 'POST' ? body : undefined, credentials: 'same-origin' }).then(function (res) {
      return readJSON(res).then(function (data) {
        if (res.ok) return data;
        var reason = data && typeof data.reason === 'string' ? data.reason : '';
        if (res.status === 401 && reason === 'plugin.VISITOR_INVALID' && !retried) {
          visitor(true); // 换数据密钥、开发环境重启后旧标识失效：清掉本地标识，重新签发后重试一次
          return routeCall(pluginId, route, body, method, query, true);
        }
        throw { code: reason || 'bridge.HTTP_' + res.status, message: data && typeof data.message === 'string' ? data.message : '请求失败', status: res.status };
      });
    }, function () {
      throw { code: 'bridge.NETWORK', message: '网络错误' };
    });
  }).then(null, function (e) {
    if (e && typeof e.code === 'string') throw e;
    throw { code: 'bridge.NETWORK', message: '网络错误' };
  });
}

function primaryColor() {
  var c = '';
  try { c = getComputedStyle(document.documentElement).getPropertyValue('--zc-primary').trim(); } catch (e) { /* 忽略 */ }
  return /^#[0-9a-fA-F]{3,8}$/.test(c) ? c : '';
}

function pageURL(p, entry) {
  return '/plugin-ui/' + encodeURIComponent(p.plugin_id) + '/' + p.digest + '/' + entry.replace(/^ui\//, '');
}

/* ---------- 悬浮按钮与弹出窗口（Shadow DOM） ---------- */
var CSS = [
  ':host{all:initial}',
  '.dock{position:fixed;right:20px;bottom:24px;z-index:2147483000;display:flex;flex-direction:column-reverse;gap:12px;align-items:flex-end;font:14px/1.4 system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif}',
  '.btn{position:relative;width:52px;height:52px;border-radius:50%;border:0;padding:0;cursor:pointer;background:var(--p,#2563eb);color:#fff;box-shadow:0 4px 14px rgba(0,0,0,.2);display:flex;align-items:center;justify-content:center}',
  '.btn img{width:28px;height:28px;object-fit:contain}',
  '.btn svg{width:26px;height:26px}',
  '.badge{position:absolute;top:-4px;right:-4px;min-width:18px;height:18px;padding:0 5px;border-radius:9px;background:#ef4444;color:#fff;font-size:11px;line-height:18px;text-align:center;box-sizing:border-box}',
  '.panel{position:fixed;right:20px;z-index:2147483001;background:#fff;border-radius:12px;box-shadow:0 12px 40px rgba(0,0,0,.25);display:flex;flex-direction:column;overflow:hidden}',
  '.panel[hidden],.badge[hidden]{display:none}',
  '.head{display:flex;align-items:center;justify-content:space-between;padding:10px 12px;border-bottom:1px solid #eee;color:#111;font-weight:600}',
  '.x{border:0;background:none;font-size:20px;line-height:1;cursor:pointer;color:#666;padding:0 4px}',
  'iframe{border:0;flex:1;width:100%;background:#fff}',
  '.toast{position:fixed;left:50%;bottom:32px;transform:translateX(-50%);z-index:2147483002;max-width:80vw;padding:10px 16px;border-radius:8px;background:rgba(17,17,17,.88);color:#fff;white-space:pre-wrap;word-break:break-word}',
  '.toast.error{background:#b91c1c}.toast.success{background:#15803d}'
].join('');
var CHAT_ICON = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z"/></svg>';

var ui = null;
function shell() {
  if (ui) return ui;
  var host = document.createElement('div');
  host.id = 'zcard-plugin-ui';
  var root = host.attachShadow({ mode: 'open' });
  var style = document.createElement('style');
  style.textContent = CSS;
  var dock = document.createElement('div');
  dock.className = 'dock';
  var color = primaryColor();
  if (color) dock.style.setProperty('--p', color);
  root.appendChild(style);
  root.appendChild(dock);
  document.body.appendChild(host);
  ui = { host: host, root: root, dock: dock, panels: [], bottom: 24 };
  return ui;
}

var toastTimer = 0;
function toast(message, type) {
  var s = shell();
  var el = s.root.querySelector('.toast');
  if (!el) {
    el = document.createElement('div');
    el.setAttribute('role', 'status');
    s.root.appendChild(el);
  }
  el.className = 'toast ' + type;
  el.textContent = message;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(function () { el.remove(); }, 3000);
}

function clamp(n, lo, hi) {
  return Math.max(lo, Math.min(hi, n));
}

function floating(p, page) {
  var s = shell();
  var btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'btn';
  btn.title = page.title;
  btn.setAttribute('aria-label', page.title);
  btn.setAttribute('data-plugin', p.plugin_id);
  if (page.icon) {
    var img = document.createElement('img');
    img.alt = '';
    img.src = pageURL(p, page.icon);
    btn.appendChild(img);
  } else {
    btn.innerHTML = CHAT_ICON;
  }
  var badge = document.createElement('span');
  badge.className = 'badge';
  badge.hidden = true;
  btn.appendChild(badge);
  s.dock.appendChild(btn);

  var panel = document.createElement('div');
  panel.className = 'panel';
  panel.hidden = true;
  panel.setAttribute('role', 'dialog');
  panel.setAttribute('aria-label', page.title);
  panel.setAttribute('data-plugin', p.plugin_id);
  var head = document.createElement('div');
  head.className = 'head';
  var title = document.createElement('span');
  title.textContent = page.title;
  var x = document.createElement('button');
  x.type = 'button';
  x.className = 'x';
  x.setAttribute('aria-label', '关闭');
  x.textContent = '×';
  head.appendChild(title);
  head.appendChild(x);
  panel.appendChild(head);
  s.root.appendChild(panel);

  var size = { width: page.width || 360, height: page.height || 520 };
  var frame = null, channel = null, stale = false;
  var state = { panel: panel, close: close };
  s.panels.push(state);

  function layout() {
    var w = clamp(size.width, 240, Math.min(720, window.innerWidth - 24));
    var h = clamp(size.height, 240, Math.max(240, window.innerHeight - 96 - s.bottom));
    panel.style.width = w + 'px';
    panel.style.height = h + 'px';
    panel.style.bottom = (s.bottom + 64) + 'px';
    return { width: w, height: h };
  }
  function open() {
    for (var i = 0; i < s.panels.length; i++) if (s.panels[i] !== state) s.panels[i].close();
    if (stale) { // 页面上次自己跳走了：通道已断开，丢掉旧页面，重新从入口加载
      panel.removeChild(frame);
      frame = channel = null;
      stale = false;
    }
    if (!frame) {
      frame = document.createElement('iframe');
      // 不透明来源：不给 allow-same-origin，读不到商城的 Cookie、存储与页面。
      frame.setAttribute('sandbox', 'allow-scripts allow-forms');
      frame.setAttribute('referrerpolicy', 'no-referrer');
      frame.title = page.title;
      frame.src = pageURL(p, page.entry);
      channel = zcardBridgeHost({
        frame: frame,
        bridge: page.bridge || [],
        call: function (route, body, method, query) { return routeCall(p.plugin_id, route, body, method, query, false); },
        context: function () {
          return visitor(false).then(function (v) {
            return { surface: 'storefront', pluginId: p.plugin_id, pageId: page.id, locale: document.documentElement.lang || navigator.language || '', theme: { primaryColor: primaryColor() }, visitorId: v.id };
          });
        },
        resize: function (w, h) {
          if (w !== undefined) size.width = w;
          if (h !== undefined) size.height = h;
          return layout();
        },
        setBadge: function (n) {
          badge.hidden = n === 0;
          badge.textContent = n > 99 ? '99+' : String(n);
        },
        close: close,
        toast: toast,
        // 页面离开了入口（自己跳转）：通道已断开，收起面板；下次打开时重新从入口加载。
        navigated: function () { stale = true; close(); }
      });
      panel.appendChild(frame);
    } else {
      channel.emit('visibility', { visible: true }); // 首次打开时页面还没加载、初始即可见，不发
    }
    layout();
    panel.hidden = false;
    btn.setAttribute('aria-expanded', 'true');
  }
  function close() {
    if (panel.hidden) return;
    panel.hidden = true;
    btn.setAttribute('aria-expanded', 'false');
    if (channel) channel.emit('visibility', { visible: false });
  }
  btn.addEventListener('click', function () { if (panel.hidden) open(); else close(); });
  x.addEventListener('click', close);
  state.layout = layout;
}

// P12：站点启用了第三方客服挂件（ServiceWidget 注入的脚本带 data-zcard-service-widget）时，
// 把悬浮按钮叠在挂件右下角元素的上方，互不遮挡。
function avoidServiceWidget() {
  if (!ui) return;
  var bottom = 24;
  if (document.querySelector('script[data-zcard-service-widget]')) {
    var kids = document.body.children;
    for (var i = 0; i < kids.length; i++) {
      var el = kids[i];
      if (el === ui.host || el.tagName === 'SCRIPT') continue;
      var cs = getComputedStyle(el);
      if (cs.position !== 'fixed' || cs.display === 'none' || cs.visibility === 'hidden') continue;
      var r = el.getBoundingClientRect();
      if (r.width === 0 || r.height === 0 || r.right < window.innerWidth - 140 || r.bottom < window.innerHeight - 220) continue;
      bottom = Math.max(bottom, window.innerHeight - r.top + 12);
    }
  }
  if (bottom === ui.bottom) return;
  ui.bottom = bottom;
  ui.dock.style.bottom = bottom + 'px';
  for (var j = 0; j < ui.panels.length; j++) ui.panels[j].layout();
}

/* ---------- 注入（只有官方签名插件出现在清单的 inject 里） ---------- */
var slots = {}; // slotId → [{pluginId, render}]

function renderSlots() {
  for (var slot in slots) {
    if (!Object.prototype.hasOwnProperty.call(slots, slot)) continue;
    var els = document.querySelectorAll('[data-zcard-slot="' + slot + '"]');
    for (var i = 0; i < els.length; i++) {
      for (var j = 0; j < slots[slot].length; j++) mountSlot(els[i], slot, slots[slot][j]);
    }
  }
}

// 错误边界：每个渲染函数在挂载点里有自己的容器，渲染抛错（同步或异步）只清空这一块。
// entry.boxes 记录每个挂载点元素对应的容器；元素被主题换掉或容器被移走后重新渲染。
function mountSlot(el, slot, entry) {
  var old = entry.boxes.get(el);
  if (old && old.parentNode === el) return;
  var box = document.createElement('div');
  box.setAttribute('data-zcard-plugin', entry.pluginId);
  el.appendChild(box);
  entry.boxes.set(el, box);
  var blank = function (e) {
    box.textContent = '';
    box.setAttribute('data-zcard-error', '');
    if (window.console) console.error('[zcard plugin ' + entry.pluginId + '] ' + slot + ' 渲染失败', e);
  };
  try {
    var r = entry.render(box, { slot: slot, productId: el.getAttribute('data-product-id') || '' });
    if (r && typeof r.then === 'function') r.then(null, blank);
  } catch (e) {
    blank(e);
  }
}

function inject(p, entry) {
  var targets = {};
  for (var i = 0; i < p.inject.length; i++) targets[p.inject[i].target] = true;
  var host = {
    pluginId: p.plugin_id,
    // 只能挂到本插件声明过的挂载点。
    registerSlot: function (slot, render) {
      if (!targets[slot] || typeof render !== 'function') throw new Error('未声明的挂载点: ' + slot);
      (slots[slot] = slots[slot] || []).push({ pluginId: p.plugin_id, render: render, boxes: new WeakMap() });
      schedule();
    },
    // 以当前登录者身份调用宿主接口（同源路径）。按浏览器的解析结果判断来源：'/\\evil.com'、'/\t/evil.com'
    // 这类写法字面上以单个 / 开头，解析后却是别的站点，不能只看开头字符（会把会员令牌带到外站）。
    api: function (path, init) {
      var url = null;
      try { if (typeof path === 'string' && path.charAt(0) === '/') url = new URL(path, location.href); } catch (e) { url = null; }
      if (!url || url.origin !== location.origin) return Promise.reject(new Error('只允许同源路径'));
      init = init || {};
      var headers = new Headers(init.headers || {});
      var token = memberToken();
      if (token && !headers.has('Authorization')) headers.set('Authorization', 'Bearer ' + token);
      return fetch(url.href, Object.assign({}, init, { headers: headers, credentials: 'same-origin' }));
    },
    // 调用本插件的前台接口。
    call: function (route, body) {
      var raw;
      try { raw = JSON.stringify(body === undefined ? null : body); } catch (e) { return Promise.reject({ code: 'bridge.BAD_REQUEST', message: '请求体不能序列化为 JSON' }); }
      return routeCall(p.plugin_id, String(route), raw, 'POST', {}, false);
    }
  };
  import(pageURL(p, entry.entry)).then(function (mod) {
    if (typeof mod.mount !== 'function') throw new Error('模块没有导出 mount');
    return mod.mount(host);
  }).then(null, function (e) {
    if (window.console) console.error('[zcard plugin ' + p.plugin_id + '] 注入失败', e);
  });
}

var pending = false;
function schedule() {
  if (pending) return;
  pending = true;
  setTimeout(function () {
    pending = false;
    renderSlots();
    avoidServiceWidget();
  }, 30);
}

function start(list) {
  var plugins = list && Array.isArray(list.plugins) ? list.plugins : [];
  if (plugins.length === 0) return;
  for (var i = 0; i < plugins.length; i++) {
    var p = plugins[i];
    var pages = Array.isArray(p.pages) ? p.pages : [];
    for (var j = 0; j < pages.length; j++) if (pages[j].mount === 'storefront.floating') floating(p, pages[j]);
    var inj = Array.isArray(p.inject) ? p.inject : [];
    for (var k = 0; k < inj.length; k++) if (inj[k].target.indexOf('storefront.') === 0) inject(p, inj[k]);
  }
  // SPA 换页、客服挂件晚加载：DOM 变化后重新挂载插槽并调整悬浮按钮位置。
  new MutationObserver(schedule).observe(document.body, { childList: true, subtree: true });
  window.addEventListener('resize', schedule);
  schedule();
}

fetch(API + '/ui', { credentials: 'same-origin' }).then(function (res) {
  return res.ok ? res.json() : null;
}, function () { return null; /* 清单不可用：不显示插件界面 */ }).then(start).then(null, function (e) {
  if (window.console) console.error('[zcard plugin] 加载插件界面失败', e);
});
