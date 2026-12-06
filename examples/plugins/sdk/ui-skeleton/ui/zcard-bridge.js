// zcard-bridge.js：插件沙箱页面（清单 uiPages）一侧的通道客户端，实现 BRIDGE_PROTOCOL.md 的 zcard-bridge v1。
//
// 用法：把本文件原样复制进插件的 ui/ 目录，页面里用外链脚本引入（/plugin-ui 的 CSP 禁止内联脚本）：
//   <script src="zcard-bridge.js"></script>
//   <script src="app.js" defer></script>
// 之后使用全局对象 ZcardBridge（每个方法都返回 Promise）：
//   ZcardBridge.call('send', {text: '你好'})                         // POST 本页面的 bridge 接口，得到接口回复的 body
//   ZcardBridge.call('history', null, {method: 'GET', query: {after: '0'}}) // GET：不带请求体，query 的值必须是字符串
//   ZcardBridge.context()                    // {surface, pluginId, pageId, locale, theme, visitorId | admin}
//   ZcardBridge.resize({width: 400, height: 600})   // 得到宿主实际采用的 {width, height}
//   ZcardBridge.setBadge(3)                  // 0 隐藏角标
//   ZcardBridge.close()
//   ZcardBridge.toast('已保存', 'success')    // type: info | success | error
//   var off = ZcardBridge.on('visibility', function (data) { /* data.visible */ }); off();
// 失败时 reject 一个 Error：err.code（如 'plugin.ROUTE_REJECTED'、'bridge.NETWORK'）、err.message（可直接展示的中文）、
// err.status（服务端 HTTP 状态码，宿主自己的错误一般没有）。页面不在宿主 iframe 里（例如直接打开 index.html）时
// 立即以 'bridge.NOT_EMBEDDED' 失败，这个码只在本客户端里出现。
//
// 约定：不依赖任何库，ES5 + Promise；只处理来自 window.parent、proto 与 v 都匹配的消息；消息里不放任何令牌。
(function () {
  'use strict';
  var PROTO = 'zcard-bridge';
  var VERSION = 1;
  var seq = 0;
  var pending = Object.create(null);  // 请求 ID → {resolve, reject}
  var handlers = Object.create(null); // 事件名 → 处理函数列表

  function bridgeError(code, message, status) {
    var err = new Error(message || code);
    err.name = 'BridgeError';
    err.code = code;
    if (typeof status === 'number') err.status = status;
    return err;
  }

  window.addEventListener('message', function (ev) {
    if (ev.source !== window.parent || window.parent === window) return;
    var m = ev.data;
    if (!m || typeof m !== 'object' || m.proto !== PROTO || m.v !== VERSION) return;
    if (m.kind === 'response' && typeof m.id === 'string') {
      var p = pending[m.id];
      if (!p) return;
      delete pending[m.id];
      if (m.ok === true) {
        p.resolve(m.result === undefined ? null : m.result);
      } else {
        var e = m.error && typeof m.error === 'object' ? m.error : {};
        p.reject(bridgeError(typeof e.code === 'string' ? e.code : 'bridge.BAD_RESPONSE', typeof e.message === 'string' ? e.message : '', e.status));
      }
    } else if (m.kind === 'event' && typeof m.event === 'string') {
      var list = handlers[m.event];
      if (!list) return; // 不认识的事件一律忽略
      list.slice().forEach(function (fn) {
        try { fn(m.data); } catch (err) { console.error(err); }
      });
    }
  });

  function request(method, params) {
    if (window.parent === window) return Promise.reject(bridgeError('bridge.NOT_EMBEDDED', '页面不在插件宿主里运行'));
    var id = 'r' + (++seq);
    return new Promise(function (resolve, reject) {
      var msg = { proto: PROTO, v: VERSION, kind: 'request', id: id, method: method };
      if (params) msg.params = params;
      pending[id] = { resolve: resolve, reject: reject };
      try {
        window.parent.postMessage(msg, '*'); // 沙箱页面是不透明来源，只能用 '*'
      } catch (err) {
        delete pending[id]; // 例如 body 里有函数，结构化克隆失败
        reject(bridgeError('bridge.BAD_REQUEST', '请求无法发送：' + (err && err.message)));
      }
    });
  }

  window.ZcardBridge = {
    // call 调用本页面在清单里声明的 bridge 接口；options 可给 {method: 'POST' | 'GET', query: {键: 字符串}}。
    call: function (route, body, options) {
      var params = { route: route };
      var o = options || {};
      if (o.method !== undefined) params.method = o.method;
      if (o.query !== undefined) params.query = o.query;
      if (body !== undefined) params.body = body;
      return request('call', params);
    },
    context: function () { return request('context'); },
    resize: function (size) { return request('resize', size || {}); },
    setBadge: function (count) { return request('setBadge', { count: count }); },
    close: function () { return request('close'); },
    toast: function (message, type) {
      var params = { message: message };
      if (type !== undefined) params.type = type;
      return request('toast', params);
    },
    // on 订阅宿主事件（目前只有 visibility），返回取消订阅的函数。
    on: function (event, fn) {
      (handlers[event] = handlers[event] || []).push(fn);
      return function () {
        var list = handlers[event] || [];
        var i = list.indexOf(fn);
        if (i >= 0) list.splice(i, 1);
      };
    }
  };
})();
