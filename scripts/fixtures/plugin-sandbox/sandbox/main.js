// 沙箱用例插件：echo 回显调用方，adminping 属于后台页面，status 是普通前台接口。
var routes = {
  echo: function (req) {
    return { body: { echo: req.body, method: req.method, query: req.query, kind: req.caller.kind, member: req.caller.member ? req.caller.member.id : null, headers: Object.keys(req.headers).sort() } };
  },
  adminping: function (req) { return { body: { pong: true, kind: req.caller.kind } }; },
  status: function () { return { body: { ok: true } }; }
};
