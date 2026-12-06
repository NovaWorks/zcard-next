// 界面插件骨架（http.route.v1）。复制本目录，改清单的 id、routes、uiPages、settings，再填写接口。
// 打包：go -C server run ./tools/plugin-pack --manifest <本目录>/manifest.json --script <本目录>/main.js \
//         --ui <本目录>/ui --key <私钥> --key-id <钥匙 ID> --out <输出目录>
//
// 基本规则（宿主接口见 ../host.d.ts，页面通道见 ../BRIDGE_PROTOCOL.md）：
// - 脚本只声明全局对象 routes（清单里每个接口一个同名函数）与可选的 onConfigure；不要在顶层调用 host。
// - 接口函数同步返回 {status?, body?, headers?}；没有 Promise。status 不能是 401/407，表示无权请用 403。
// - req.caller 由宿主认定，不要信任请求体里自称的身份；host.store 按插件与分站隔离，脚本选不了。
// - 给管理员或页面看的拒绝原因用 host.reject(message)；不要把设置里的敏感值写进日志或回复。

var routes = {
  // hello：本页面（main）的 bridge 接口。记录访客来访次数，可选保存一条备注，回复欢迎语。
  hello: function (req) {
    // 先校验再写：host.reject 之前已经写进存储的内容不会回滚。
    var note = req.body && req.body.note;
    if (note !== undefined && note !== null && (typeof note !== 'string' || note.length > 200)) {
      host.reject('备注最多 200 个字'); // 页面收到 plugin.ROUTE_REJECTED（422）
    }
    var who = req.caller.visitorId; // 前台悬浮页面的调用方总是访客或会员，都带访客标识
    var visits = host.store.incr('visits:' + who);
    if (typeof note === 'string') host.store.put({ collection: 'notes', key: who, payload: { text: note }, ttl: 7 * 24 * 3600 });
    var saved = host.store.get('notes', who);
    return { body: { greeting: host.config.get('greeting'), visits: visits, note: saved ? saved.payload.text : null } };
  }
};

// onConfigure 在管理员保存设置时调用：config 是待保存的设置（含默认值），site = {siteUrl, webhooks}。
// 抛错或 host.reject 时设置不保存；不需要校验时可以删掉整个函数。
function onConfigure(config, site) {
  if (typeof config.greeting !== 'string' || config.greeting.length > 50) host.reject('欢迎语最多 50 个字');
}
