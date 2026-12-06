// 页面逻辑：取上下文、调用本页面的 bridge 接口 hello、显示结果。所有请求经 ZcardBridge 交给宿主代发。
(function () {
  var greeting = document.getElementById('greeting');

  function show(r) {
    greeting.textContent = r.greeting + '（第 ' + r.visits + ' 次来访）' + (r.note ? '，备注：' + r.note : '');
  }
  function fail(err) {
    greeting.textContent = err.message || err.code;
  }

  ZcardBridge.context().then(function (ctx) {
    if (ctx.theme && ctx.theme.primaryColor) document.body.style.accentColor = ctx.theme.primaryColor;
    return ZcardBridge.call('hello', {});
  }).then(show, fail);

  document.getElementById('form').addEventListener('submit', function (ev) {
    ev.preventDefault();
    ZcardBridge.call('hello', { note: document.getElementById('note').value }).then(function (r) {
      show(r);
      ZcardBridge.toast('已保存', 'success');
    }, fail);
  });
})();
