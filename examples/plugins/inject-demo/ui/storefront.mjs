// 前台注入模块：宿主（/plugin-ui/loader.js）同源 import 本模块并调用 mount(host)。
// host.registerSlot(slot, render)：slot 必须是清单 uiInject 声明过的目标；render(el, ctx) 的 el 是宿主单独给的容器，
// 商品页 ctx = {slot, productId}。render 抛错或返回的 Promise 被拒时，宿主只清空这个容器。
export function mount(host) {
  host.registerSlot('storefront.product.after-buy', function (el, ctx) {
    var mark = document.createElement('p');
    mark.className = 'inject-demo-marker';
    mark.textContent = 'INJECT_DEMO product=' + ctx.productId;
    el.appendChild(mark);
    return host.call('product', { productId: ctx.productId }).then(function (r) {
      mark.setAttribute('data-views', String(r.views));
    });
  });
}
