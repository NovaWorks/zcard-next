// 抛错的渲染函数：先写入一些内容再抛错，宿主应只清空它自己那一块。
export function mount(host) {
  host.registerSlot('storefront.product.after-buy', function (el) {
    el.textContent = 'T6_BAD_PARTIAL';
    throw new Error('t6 bad renderer');
  });
}
