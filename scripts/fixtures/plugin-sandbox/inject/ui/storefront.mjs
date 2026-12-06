// 注入用例：在购买按钮下方渲染标记，并经 host.call 调用本插件接口。
export function mount(host) {
  host.registerSlot('storefront.product.after-buy', function (el, ctx) {
    var mark = document.createElement('p');
    mark.className = 't6-inject-marker';
    mark.textContent = 'T6_INJECT_MARKER product=' + ctx.productId;
    el.appendChild(mark);
    return host.call('hello', { name: 'slot' }).then(function (r) { mark.setAttribute('data-call', JSON.stringify(r)); });
  });
}
