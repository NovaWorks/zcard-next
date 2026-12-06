// 注入用例：在购买按钮下方渲染标记，并经 host.call 调用本插件接口。
// 另外探测 host.api 的同源检查：这些路径字面上像本站路径或明显是外站，浏览器都会解析到别的站点，
// 必须被拒绝且不发出请求（不把会员令牌带到外站）；真正的本站路径照常可用。结果写在标记的 data-api 上。
var probes = ['/\\evil.invalid/x', '//evil.invalid/x', '/\t/evil.invalid/x', 'https://evil.invalid/x'];

export function mount(host) {
  var api = Promise.all(probes.map(function (p) {
    return host.api(p).then(function () { return 'sent'; }, function () { return 'rejected'; });
  })).then(function (rs) {
    return host.api('/api/v1/plugins/ui').then(function (r) { return r.text().then(function () { return rs.concat('same:' + r.status); }); });
  });
  host.registerSlot('storefront.product.after-buy', function (el, ctx) {
    var mark = document.createElement('p');
    mark.className = 't6-inject-marker';
    mark.textContent = 'T6_INJECT_MARKER product=' + ctx.productId;
    el.appendChild(mark);
    api.then(function (rs) { mark.setAttribute('data-api', JSON.stringify(rs)); });
    return host.call('hello', { name: 'slot' }).then(function (r) { mark.setAttribute('data-call', JSON.stringify(r)); });
  });
}
