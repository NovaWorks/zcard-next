/* zcard 插件沙箱通道宿主（协议见 examples/plugins/sdk/BRIDGE_PROTOCOL.md，zcard-bridge v1）。
 * 本文件只定义函数 zcardBridgeHost，由 pluginui.go 与 loader.js 一起包进同一个闭包，不污染全局。
 *
 * zcardBridgeHost(o) 把一个沙箱 iframe 接到通道上，返回 { emit(event, data), dispose() }。
 *   o.frame     该 iframe（创建时绑定插件与页面；消息里的插件 ID 一概不认）
 *   o.bridge    本页面可调用的 bridge 接口 ID 列表（来自界面清单 pages[].bridge）
 *   o.call(route, body, method, query)  代发接口，返回 Promise：成功给响应 JSON，失败 reject {code, message, status?}
 *   o.context() 返回 context 结果（可为 Promise）
 *   o.resize(width, height) 返回实际尺寸 {width, height}；o.setBadge(count)；o.close()；o.toast(message, type)
 *   o.navigated()  可选：页面离开入口（iframe 第二次 load）、通道已断开后调用，由使用方重建页面
 *
 * 页面自己跳转（location = 别的地址，含同源其他页面）后，新文档仍在同一个 iframe 里、event.source 不变：
 * 第二次 load 时断开通道（不再响应、不再发事件），新文档用不了入口页面的通道。
 */
function zcardBridgeHost(o) {
  var PROTO = 'zcard-bridge', MAX_BODY = 256 * 1024, MAX_INFLIGHT = 16, inflight = 0, loads = 0, disposed = false;
  var allowed = {};
  for (var i = 0; i < o.bridge.length; i++) allowed[o.bridge[i]] = true;

  function post(msg) {
    if (disposed) return;
    var w = o.frame.contentWindow;
    msg.proto = PROTO;
    msg.v = 1;
    // 沙箱页面是不透明来源，只能用 "*"；消息里从不放令牌。
    if (w) w.postMessage(msg, '*');
  }
  function fail(code, message) {
    return { code: code, message: message };
  }
  function isInt(n) {
    return typeof n === 'number' && isFinite(n) && Math.floor(n) === n;
  }
  function plain(v) {
    return v !== null && typeof v === 'object' && !Array.isArray(v);
  }

  function handle(method, p) {
    switch (method) {
      case 'call': {
        if (typeof p.route !== 'string') throw fail('bridge.BAD_REQUEST', '缺少接口 ID');
        if (!Object.prototype.hasOwnProperty.call(allowed, p.route)) throw fail('bridge.ROUTE_NOT_ALLOWED', '该接口不属于当前页面');
        var verb = p.method === undefined ? 'POST' : p.method;
        if (verb !== 'POST' && verb !== 'GET') throw fail('bridge.BAD_REQUEST', '只支持 POST 或 GET');
        var query = p.query === undefined ? {} : p.query;
        if (!plain(query)) throw fail('bridge.BAD_REQUEST', 'query 必须是对象');
        for (var k in query) {
          if (Object.prototype.hasOwnProperty.call(query, k) && typeof query[k] !== 'string') throw fail('bridge.BAD_REQUEST', 'query 的值必须是字符串');
        }
        var body = null;
        if (verb === 'POST') {
          try { body = JSON.stringify(p.body === undefined ? null : p.body); } catch (e) { throw fail('bridge.BAD_REQUEST', '请求体不能序列化为 JSON'); }
          if (body.length > MAX_BODY) throw fail('bridge.BAD_REQUEST', '请求体过大');
        }
        if (inflight >= MAX_INFLIGHT) throw fail('bridge.BUSY', '请求过多，请稍后再试');
        inflight++;
        var done = function () { inflight--; };
        return o.call(p.route, body, verb, query).then(function (r) { done(); return r; }, function (e) { done(); throw e; });
      }
      case 'context':
        return o.context();
      case 'resize': {
        if ((p.width !== undefined && !isInt(p.width)) || (p.height !== undefined && !isInt(p.height))) throw fail('bridge.BAD_REQUEST', '尺寸必须是整数');
        return o.resize(p.width, p.height);
      }
      case 'setBadge':
        if (!isInt(p.count) || p.count < 0) throw fail('bridge.BAD_REQUEST', '角标必须是非负整数');
        o.setBadge(p.count);
        return null;
      case 'close':
        o.close();
        return null;
      case 'toast': {
        if (typeof p.message !== 'string') throw fail('bridge.BAD_REQUEST', '缺少提示内容');
        var type = p.type === undefined ? 'info' : p.type;
        if (type !== 'info' && type !== 'success' && type !== 'error') throw fail('bridge.BAD_REQUEST', '提示类型不对');
        o.toast(p.message.slice(0, 200), type);
        return null;
      }
    }
    throw fail('bridge.UNKNOWN_METHOD', '没有这个方法');
  }

  function onMessage(ev) {
    // 只认绑定的这个 iframe；不看 origin（沙箱页面恒为 "null"）。
    if (disposed || !o.frame.contentWindow || ev.source !== o.frame.contentWindow) return;
    var m = ev.data;
    if (!plain(m) || m.proto !== PROTO || m.kind !== 'request') return;
    if (typeof m.id !== 'string' || m.id === '' || m.id.length > 64) return;
    var id = m.id;
    var reply = function (ok, value) {
      var msg = { kind: 'response', id: id, ok: ok };
      if (ok) msg.result = value === undefined ? null : value;
      else msg.error = plain(value) && typeof value.code === 'string' ? value : fail('bridge.NETWORK', '请求失败');
      post(msg);
    };
    if (m.v !== 1) return reply(false, fail('bridge.UNSUPPORTED_VERSION', '通道协议版本不受支持'));
    var params = m.params === undefined ? {} : m.params;
    if (!plain(params)) return reply(false, fail('bridge.BAD_REQUEST', 'params 必须是对象'));
    var result;
    try {
      result = handle(m.method, params);
    } catch (e) {
      return reply(false, e);
    }
    Promise.resolve(result).then(function (r) { reply(true, r); }, function (e) { reply(false, e); });
  }

  function dispose() {
    disposed = true;
    window.removeEventListener('message', onMessage);
    o.frame.removeEventListener('load', onLoad);
  }
  // 第一次 load 是入口页面；之后再 load 说明页面已离开入口：断开通道，交给使用方重建。
  function onLoad() {
    if (++loads < 2) return;
    dispose();
    if (o.navigated) o.navigated();
  }

  window.addEventListener('message', onMessage);
  o.frame.addEventListener('load', onLoad);
  return {
    emit: function (event, data) { post({ kind: 'event', event: event, data: data }); },
    dispose: dispose
  };
}
