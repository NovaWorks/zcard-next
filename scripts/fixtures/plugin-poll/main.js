// 轮询压测用的最小插件（scripts/load_plugin_ui_polling.py）：前台悬浮页面的两个 bridge 接口。
// post 给当前访客写一条记录（seq 来自计数器）；poll 读当前访客的那一条，seq 大于 after 时返回。
// 每次 poll 恰好一次存储读取，模拟“打开着的悬浮窗定时拉新消息”的负载形状。
var routes = {
  post: function (req) {
    var text = req.body && req.body.text;
    if (typeof text !== 'string' || !text) host.reject('请输入内容');
    var seq = host.store.incr('seq');
    host.store.put({ collection: 'msg', key: req.caller.visitorId, seq: seq, payload: { text: text }, ttl: 86400 });
    return { body: { seq: seq } };
  },
  poll: function (req) {
    var after = Number(req.query.after || 0);
    var rec = host.store.get('msg', req.caller.visitorId);
    var messages = rec && rec.seq > after ? [{ seq: rec.seq, text: rec.payload.text }] : [];
    return { body: { allowed: true, messages: messages } };
  }
};
