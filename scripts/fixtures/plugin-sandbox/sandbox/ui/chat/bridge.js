// 用例自带的最小通道客户端（协议见 examples/plugins/sdk/BRIDGE_PROTOCOL.md；正式 SDK 由 Task 8 提供）。
(function () {
  var seq = 0, waiting = {}, events = [], raw = [];
  window.addEventListener('message', function (ev) {
    if (ev.source !== window.parent) return;
    var m = ev.data;
    if (!m || m.proto !== 'zcard-bridge' || m.v !== 1) return;
    raw.push(JSON.stringify(m));
    if (m.kind === 'event') { events.push(m); return; }
    if (m.kind === 'response' && waiting[m.id]) { waiting[m.id](m); delete waiting[m.id]; }
  });
  function request(method, params, override) {
    var id = 'r' + (++seq);
    return new Promise(function (resolve) {
      waiting[id] = resolve;
      var msg = { proto: 'zcard-bridge', v: 1, kind: 'request', id: id, method: method, params: params };
      if (override) for (var k in override) msg[k] = override[k];
      window.parent.postMessage(msg, '*');
    });
  }
  window.t6 = { request: request, events: events, raw: raw };
})();
