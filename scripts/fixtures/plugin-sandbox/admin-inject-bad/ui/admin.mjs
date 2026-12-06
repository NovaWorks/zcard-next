// 抛错的后台渲染函数：先写入内容再抛错，宿主应只清空它自己那一块。
export function mount(host) {
  host.registerSlot('admin.order.detail.actions', function (el) {
    el.textContent = 'T7_BAD_PARTIAL';
    throw new Error('t7 bad renderer');
  });
}
