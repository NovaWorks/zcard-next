// 逃逸尝试：沙箱页面读父页面、Cookie、存储、顶层地址，直接发请求——都应失败。结果写进 #results。
(function () {
  var out = {}, violations = [];
  document.addEventListener('securitypolicyviolation', function (e) { violations.push(e.effectiveDirective || e.violatedDirective); });
  function attempt(name, fn) {
    try { out[name] = 'allowed:' + String(fn()).slice(0, 80); } catch (e) { out[name] = 'blocked:' + e.name; }
  }
  attempt('parentDocument', function () { return parent.document.title; });
  attempt('parentCookie', function () { return parent.document.cookie; });
  attempt('parentLocalStorage', function () { return parent.localStorage.getItem('zcard_token'); });
  attempt('cookie', function () { return document.cookie; });
  attempt('localStorage', function () { return localStorage.getItem('zcard_token'); });
  attempt('sessionStorage', function () { return sessionStorage.length; });
  attempt('indexedDB', function () { return indexedDB.open('x'); });
  attempt('topLocationRead', function () { return top.location.href; });
  attempt('topNavigate', function () { top.location.href = '/?hijacked=1'; return 'tried'; });
  var pending = 2;
  function done() { if (--pending === 0) { out.violations = violations.slice(); document.getElementById('results').textContent = JSON.stringify(out); document.body.setAttribute('data-done', '1'); } }
  fetch('/api/v1/plugins/ui').then(function () { out.fetch = 'allowed'; }, function (e) { out.fetch = 'blocked:' + e.name; }).then(function () { setTimeout(done, 50); });
  fetch('/api/v1/plugins/t6-sandbox/routes/echo', { method: 'POST', body: 'null' }).then(function () { out.fetchRoute = 'allowed'; }, function (e) { out.fetchRoute = 'blocked:' + e.name; }).then(function () { setTimeout(done, 50); });
})();
