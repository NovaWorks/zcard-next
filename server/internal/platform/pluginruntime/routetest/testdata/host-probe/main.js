// 宿主能力探针（只用于 routetest 的开源用例，不是示例插件）：用最少的代码把宿主交给接口脚本的能力逐项跑一遍。
// - onConfigure：检查站点地址与 webhook 地址，可选地经出站请求向上游核对密钥，生成回调签名并存进记录；
// - hook（webhook）：用 host.crypto.equal 常数时间核对 x-test-signature，通过后写一条带过期时间的消息；
// - poll（bridge）：按 seq 列出消息；whoami（storefront）：回显调用方；inbox（admin）：计数与最近的消息；
// - relay（storefront）：带密钥向上游发请求，回复里故意带上密钥，供宿主遮蔽。
function str(v) { return typeof v === 'string' ? v : ''; }

var routes = {
  hook: function (req) {
    var meta = host.store.get('meta', 'signature');
    var given = req.headers['x-test-signature'];
    if (!meta || typeof given !== 'string' || !host.crypto.equal(given, str(meta.payload.value))) {
      return { status: 403, body: { reason: 'probe.FORBIDDEN', message: '签名不对' } };
    }
    var text = req.body && req.body.text;
    if (typeof text !== 'string' || !text) host.reject('消息不能为空');
    var seq = host.store.incr('seq');
    host.store.put({ collection: 'msg', key: String(seq), ref: 'inbox', seq: seq, payload: { text: text }, ttl: host.config.get('keepSeconds') });
    return { body: { ok: true, seq: seq } };
  },
  poll: function (req) {
    var after = Number(req.query.after || 0);
    var list = host.store.list('msg', 'inbox', after, 10);
    return { body: { kind: req.caller.kind, messages: list.map(function (r) { return { seq: r.seq, text: r.payload.text, expiresAt: r.expiresAt }; }) } };
  },
  whoami: function (req) {
    return { body: { kind: req.caller.kind, visitorId: req.caller.visitorId || null, member: req.caller.member || null, subsiteId: req.subsiteId } };
  },
  inbox: function (req) {
    return { body: { kind: req.caller.kind, admin: req.caller.admin, count: host.store.count('msg') } };
  },
  relay: function (req) {
    var key = str(host.config.get('apiKey'));
    var r = host.http.request({ method: 'POST', url: 'https://api.example.com/relay', headers: { 'x-api-key': key }, body: JSON.stringify(req.body) });
    return { body: { status: r.status, upstream: r.body, echoedKey: key }, headers: { 'x-plugin-key': key } };
  }
};

function onConfigure(config, site) {
  // 先校验再写：host.reject 之前已经写进存储的内容不会回滚。
  if (str(site.siteUrl).indexOf('https://') !== 0 || !site.webhooks.hook) host.reject('请先在系统设置中填写 https 站点地址');
  var key = str(config.apiKey);
  if (!/^[A-Za-z0-9_-]{8,64}$/.test(key)) host.reject('接口密钥格式不正确');
  var keep = config.keepSeconds;
  // 原因里故意带上密钥：宿主必须遮蔽（真实插件不要这样写）。
  if (typeof keep !== 'number' || keep % 1 !== 0 || keep < 1 || keep > 86400) host.reject('消息保留秒数应为 1 到 86400 的整数（密钥 ' + key + ' 未保存）');
  if (config.verify === true) {
    var r = host.http.request({ method: 'POST', url: 'https://api.example.com/verify', headers: { 'x-api-key': key },
      body: JSON.stringify({ webhook: site.webhooks.hook }) });
    if (r.status !== 200) host.reject('上游拒绝了密钥 ' + key + '：' + r.status);
  }
  host.store.put({ collection: 'meta', key: 'signature', payload: { value: host.crypto.randomHex(32), webhook: site.webhooks.hook } });
}
