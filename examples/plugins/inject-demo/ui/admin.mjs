// 后台注入模块：后台同源 import 本模块并调用 mount(host)；订单详情 ctx = {slot, orderNo}。
// host.call 调用本插件的后台接口（带管理员登录态）。
export function mount(host) {
  host.registerSlot('admin.order.detail.actions', function (el, ctx) {
    var mark = document.createElement('span');
    mark.className = 'inject-demo-marker';
    mark.textContent = 'INJECT_DEMO order=' + ctx.orderNo;
    el.appendChild(mark);
    return host.call('order', { orderNo: ctx.orderNo }).then(function (r) {
      mark.setAttribute('data-order', r.orderNo);
    });
  });
}
