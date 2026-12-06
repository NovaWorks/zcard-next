// 后台注入用例：在订单详情的操作区渲染标记，并经 host.call 调用本插件的后台接口。
export function mount(host) {
  host.registerSlot('admin.order.detail.actions', function (el, ctx) {
    var mark = document.createElement('span');
    mark.className = 't7-inject-marker';
    mark.textContent = 'T7_INJECT_MARKER order=' + ctx.orderNo;
    el.appendChild(mark);
    return host.call('hello', { order: ctx.orderNo }).then(function (r) { mark.setAttribute('data-call', JSON.stringify(r)); });
  });
}
