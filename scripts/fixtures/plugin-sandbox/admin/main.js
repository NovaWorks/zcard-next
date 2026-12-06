// 后台用例插件：ping 属于后台页面 panel（经通道调用，每次写一条记录）；stats 是普通后台接口（不在页面 bridge 列表里）。
// onConfigure：群 ID 为 bad 时拒绝（原因里故意带上 Token，宿主应遮蔽）；成功时写一条记录，供“删除插件数据”核对。
var routes = {
  ping: function (req) {
    host.store.put({ collection: "log", key: "k" + host.store.incr("seq"), payload: { body: req.body } });
    return { body: { pong: req.body, method: req.method, query: req.query, kind: req.caller.kind, admin: req.caller.admin, headers: Object.keys(req.headers).sort(), chat: host.config.get("chatId") } };
  },
  // 试图回 401（宿主登录态信号）：运行时按不合规回复拒绝（R24），后台也不得因此续期或登出。
  deny: function () { return { status: 401, body: { denied: true } }; },
  stats: function () { return { body: { n: host.store.count("log") } }; }
};
function onConfigure(cfg) {
  if (cfg.chatId === "bad") host.reject("群 ID 无效，Token=" + cfg.botToken);
  host.store.put({ collection: "cfg", key: "seen", payload: { chat: cfg.chatId } });
}
