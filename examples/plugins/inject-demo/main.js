// 注入示例（官方签名才能安装）：在商品页购买按钮下方、后台订单详情操作区各显示一个标记，
// 标记经 host.call 调用本插件的接口。注入模块与商城同源运行、能读登录状态，所以宿主只接受官方签名的注入插件；
// 自己签名的包安装时会被拒绝。要在本机试装，照 scripts/run_plugin_sandbox.py 的做法：运行时生成钥匙，
// 用 -ldflags 把它做成编译内置的官方档案，再用这把钥匙打包（钥匙与档案都不入库）。

var routes = {
  // product：前台接口，调用方是访客或会员。按商品累计展示次数。
  product: function (req) {
    var id = req.body && req.body.productId;
    if ((typeof id !== 'string' && typeof id !== 'number') || String(id).length > 32) host.reject('商品 ID 不对');
    return { body: { views: host.store.incr('product-views:' + id), kind: req.caller.kind } };
  },
  // order：后台接口，调用方是管理员。
  order: function (req) {
    var no = req.body && req.body.orderNo;
    if (typeof no !== 'string' || no === '') host.reject('缺少订单号');
    return { body: { orderNo: no, admin: req.caller.admin ? req.caller.admin.id : null } };
  }
};
