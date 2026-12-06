// 后台沙箱页面：先做逃逸尝试（读后台 DOM、登录令牌、存储、顶层地址，直接发请求——都应失败），
// 再经通道调用：ping（POST 与 GET）、未列入本页面的 stats（应被宿主拒绝）、回 401 的 deny、context、resize、toast。结果写进 #results。
(function () {
  var out = {}, violations = [];
  document.addEventListener('securitypolicyviolation', function (e) { violations.push(e.effectiveDirective || e.violatedDirective); });
  function attempt(name, fn) {
    try { out[name] = 'allowed:' + String(fn()).slice(0, 80); } catch (e) { out[name] = 'blocked:' + e.name; }
  }
  attempt('parentDocument', function () { return parent.document.title; });
  attempt('parentToken', function () { return parent.localStorage.getItem('token'); });
  attempt('localStorage', function () { return localStorage.length; });
  attempt('cookie', function () { return document.cookie; });
  attempt('topLocationRead', function () { return top.location.href; });
  var t = window.t6;
  fetch('/api/v1/admin/plugins/ui').then(function () { out.fetch = 'allowed'; }, function (e) { out.fetch = 'blocked:' + e.name; })
    .then(function () { return t.request('call', { route: 'ping', body: { hello: 'admin' } }); })
    .then(function (r) { out.post = r; return t.request('call', { route: 'ping', method: 'GET', query: { q: '1' } }); })
    .then(function (r) { out.get = r; return t.request('call', { route: 'stats' }); })
    .then(function (r) { out.stats = r; return t.request('call', { route: 'deny' }); })
    .then(function (r) { out.deny = r; return t.request('context'); })
    .then(function (r) { out.context = r; return t.request('resize', { height: 700 }); })
    .then(function (r) { out.resize = r; return t.request('toast', { message: 'T7_TOAST', type: 'success' }); })
    .then(function (r) {
      out.toast = r;
      out.violations = violations.slice();
      out.raw = t.raw.slice();
      document.getElementById('results').textContent = JSON.stringify(out);
      document.body.setAttribute('data-done', '1');
    });
})();
