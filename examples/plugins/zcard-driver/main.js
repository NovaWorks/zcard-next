// ZCard 供货（自家 Supply v2 协议）渠道驱动。
// 协议按内置实现 server/internal/mods/supply/adapter/zcard.go 与 signing.go 移植普通卡密货源用到的部分：
// 连通测试、分类、商品分页、库存、下单、查单、退款；回调验签按 data_callback_verify.go 的 verifyZcardCallback。
// 不移植短信、社交、卡密报价和购买表单：商品目录只声明 card_purchase.v1 能力，遇到这类商品直接跳过。
//
// 约定：
// - 四头 HMAC：X-Supply-Key / -Timestamp / -Nonce / -Signature，
//   签名串 = METHOD\nPATH(不含查询串)\n时间戳\nnonce\nmd5(请求体)\nmd5(查询串)；
// - 金额本身就是整数分（可能以字符串给出），上游标识一律转成字符串；响应一律用 host.json.parse 解析；
// - 下单请求发出后遇到超时、网络错误或解析失败抛 PURCHASE_UNCERTAIN，上游明确拒绝才抛永久错误或 PURCHASE_NOT_ACCEPTED；
// - 429 抛 RATE_LIMITED；不在顶层访问 host；不记录响应体和卡密。

var driver = (function () {
  var CALLBACK_SKEW = 300;
  var CAPABILITIES = "capabilities=card_purchase.v1"; // 只拿普通卡密商品（含规格）；短信、社交、报价类不出现在目录里
  var ORDER_STATUSES = ["pending", "delivered", "rejected", "failed", "refunded", "partially_refunded", "refunding", "canceled", "expired"];
  // 上游以资料或规格无效拒绝的错误码。内置实现判为购买资料无效；线格式没有这个错误码，
  // 驱动按未受理（PURCHASE_NOT_ACCEPTED）处理并在消息里写明原因（台账裁定 R25）。
  var FORM_CODES = ["supply.form_invalid", "supply.sku_invalid", "supply.sku_required", "supply.capability_required"];
  var UNCERTAIN_HOST_CODES = ["HOST_TIMEOUT", "HOST_NETWORK", "HOST_RESPONSE_TOO_LARGE", "HOST_BAD_ENCODING"];

  function has(list, v) { return list.indexOf(v) >= 0; }
  function nowSeconds() { return Math.floor(Date.now() / 1000); }

  // text 取字符串字段：缺失或 null 视为空串，其余类型与 Go 解码一样视为响应格式错误。
  function text(v) {
    if (v === undefined || v === null) return "";
    if (typeof v !== "string") throw new Error("响应字段类型不符");
    return v;
  }

  function idStr(v) {
    if (v === undefined || v === null) return "";
    return String(v);
  }

  // integer 解码协议整数（数字或十进制字符串，同 supplyport.Integer）；缺失给 0。
  function integer(v) {
    if (v === undefined || v === null) return 0;
    if (typeof v === "number" && v % 1 === 0) return v;
    if (typeof v === "string" && /^[+-]?[0-9]+$/.test(v)) return Number(v);
    throw new Error("响应里的整数无效");
  }

  // pathEscape 与 Go 的 url.PathEscape 一致；queryEscape 与 url.QueryEscape 一致。
  function pathEscape(s) {
    return encodeURIComponent(s)
      .replace(/%(24|26|2B|3A|3D|40)/g, function (_, h) { return String.fromCharCode(parseInt(h, 16)); })
      .replace(/[!'()*]/g, function (ch) { return "%" + ch.charCodeAt(0).toString(16).toUpperCase(); });
  }
  function queryEscape(s) {
    return encodeURIComponent(s).replace(/[!'()*]/g, function (ch) { return "%" + ch.charCodeAt(0).toString(16).toUpperCase(); }).replace(/%20/g, "+");
  }

  // goString 与 Go encoding/json 的字符串输出一致（额外转义 < > & U+2028 U+2029）。
  function goString(s) {
    return JSON.stringify(s).replace(/[<>&\u2028\u2029]/g, function (ch) {
      return "\\u" + ("000" + ch.charCodeAt(0).toString(16)).slice(-4);
    });
  }

  function looksLikeJSON(body) {
    var m = /^[ \t\r\n]*(.)/.exec(body);
    return !m || m[1] === "{" || m[1] === "[";
  }

  function errorCode(body) {
    var p;
    try { p = host.json.parse(body); } catch (e) { return ""; }
    if (p === null || typeof p !== "object") return "";
    if (p.error && typeof p.error === "object" && typeof p.error.code === "string" && p.error.code !== "") return p.error.code;
    if (typeof p.error_code === "string" && p.error_code !== "") return p.error_code;
    if (typeof p.reason === "string") return p.reason;
    return "";
  }

  // base 同时接受站点根地址和 /api/supply 地址。
  function base(c) {
    var b = c.baseUrl.replace(/\/+$/, "");
    if (b.slice(-11) === "/api/supply") b = b.slice(0, -11);
    return b.replace(/\/+$/, "");
  }

  // send 发出一次带签名的请求；query 是已编码的查询串（参与签名），body 缺省表示不带请求体。
  function send(c, method, path, query, body) {
    var ts = String(nowSeconds());
    var nonce = host.crypto.randomHex(16);
    var sig = host.crypto.hmac("sha256", c.credentials.api_secret,
      [method, path, ts, nonce, host.crypto.hash("md5", body || ""), host.crypto.hash("md5", query || "")].join("\n"));
    var req = {
      method: method,
      url: base(c) + path + (query ? "?" + query : ""),
      headers: {
        "X-Supply-Key": c.credentials.api_key,
        "X-Supply-Timestamp": ts,
        "X-Supply-Nonce": nonce,
        "X-Supply-Signature": sig,
        "Content-Type": "application/json"
      }
    };
    if (body !== undefined) req.body = body;
    return host.http.request(req);
  }

  // read 用于非采购操作：429 与 2xx 非 JSON（疑似网关拦截）按限流，其余非 2xx 抛出异常。
  function read(c, method, path, query) {
    var r = send(c, method, path, query);
    if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
    if (r.status < 200 || r.status >= 300) throw new Error("上游返回 HTTP " + r.status);
    if (!looksLikeJSON(r.body)) host.fail("RATE_LIMITED", "上游返回非 JSON 内容（疑似网关拦截）");
    var d = host.json.parse(r.body);
    if (d === null || typeof d !== "object" || Array.isArray(d)) throw new Error("响应不是对象");
    return d;
  }

  // orderStatus 归一化订单状态（同内置实现），再收敛到宿主约定的状态集合。
  function orderStatus(d) {
    var f = d.fulfillment && typeof d.fulfillment === "object" ? d.fulfillment : {};
    var status = text(d.status);
    if (status === "fulfilled" && text(f.status) === "delivered") status = "delivered";
    if (status === "fulfilling") status = "pending";
    if (status === "") status = text(f.status);
    return status;
  }

  function wireStatus(s) {
    if (s === "cancelled") return "canceled";
    return has(ORDER_STATUSES, s) ? s : "pending";
  }

  function cardsOf(d) {
    var f = d.fulfillment && typeof d.fulfillment === "object" ? d.fulfillment : {};
    if (!Array.isArray(f.cards)) return [];
    var out = [];
    for (var i = 0; i < f.cards.length; i++) out.push(text(f.cards[i]));
    return out;
  }

  // plainCard 报告商品是否是本驱动支持的普通卡密商品（非短信、社交、报价，没有购买表单）。
  function plainCard(p) {
    var kind = text(p.product_kind);
    var delivery = text(p.delivery_kind);
    if ((kind !== "" && kind !== "standard") || (delivery !== "" && delivery !== "card")) return false;
    if (p.card_purchase !== undefined && p.card_purchase !== null) return false;
    var form = p.purchase_form;
    return !(form && typeof form === "object" && Array.isArray(form.fields) && form.fields.length > 0);
  }

  // toProduct 移植 zCardProduct.toProduct 的普通卡密部分。priceCents 即本账号的单件拿货价（price 已按账号定价）。
  function toProduct(p) {
    var id = idStr(p.id);
    var item = { id: id, name: text(p.name) || id, priceCents: integer(p.price), active: p.is_active === true, stock: integer(p.stock) };
    var category = idStr(p.category_id);
    if (category !== "") item.categoryId = category;
    if (text(p.description) !== "") item.description = p.description;
    if (text(p.cover) !== "") item.cover = p.cover;
    if (Array.isArray(p.skus)) {
      item.skus = [];
      for (var i = 0; i < p.skus.length; i++) {
        var v = p.skus[i] || {};
        if (v.is_active !== true) continue;
        var sku = { id: text(v.id), code: text(v.id), priceCents: integer(v.price), stock: integer(v.stock), active: true, specValues: {} };
        var name = text(v.name) || text(v.code);
        if (name !== "") sku.name = name;
        item.skus.push(sku);
      }
      if (p.skus.length > 0 && item.skus.length === 0) item.active = false; // 规格全部下架
    }
    return item;
  }

  return {
    ping: function (c) {
      var d = read(c, "GET", "/api/supply/ping", "");
      if (d.ok !== true) throw new Error("上游 ping 返回 ok=false");
      var currency = text(d.currency);
      var balance = -1;
      if (d.balance !== undefined && d.balance !== null) balance = integer(d.balance);
      else if (currency !== "") balance = 0; // 服务端序列化时省略了为 0 的余额
      return { siteName: text(d.name), protocolVersion: text(d.protocol), balanceCents: balance, currency: currency };
    },

    listCategories: function (c) {
      var d = read(c, "POST", "/api/supply/categories", "");
      var list = Array.isArray(d.categories) ? d.categories : [];
      var items = [];
      for (var i = 0; i < list.length; i++) {
        var id = idStr(list[i].id);
        if (id === "") continue;
        var cat = { id: id, name: text(list[i].name) || id };
        var parent = idStr(list[i].parent_id);
        if (parent !== "") cat.parentId = parent;
        items.push(cat);
      }
      return { items: items };
    },

    listProducts: function (c, i) {
      var query = CAPABILITIES + (i.includeInactive ? "&include_inactive=true" : "") + "&page=" + i.page +
        (i.pageSize > 0 ? "&page_size=" + i.pageSize : "");
      var d = read(c, "GET", "/api/supply/products", query);
      var pageSize = typeof d.page_size === "number" && d.page_size > 0 ? d.page_size : 50;
      var total = d.total === undefined || d.total === null ? -1 : integer(d.total);
      if (i.page < 1 || pageSize > 1000 || total < 0 || !Array.isArray(d.items) || d.items.length > pageSize) {
        throw new Error("invalid catalog page");
      }
      var hasMore = typeof d.has_more === "boolean" ? d.has_more : i.page * pageSize < total;
      if (hasMore && d.items.length === 0) throw new Error("empty non-final page");
      var items = [];
      for (var k = 0; k < d.items.length; k++) {
        var p = d.items[k];
        if (p && typeof p === "object" && idStr(p.id) !== "" && plainCard(p)) items.push(toProduct(p));
      }
      // 自家协议的 include_inactive 恒生效（服务端没有回声字段），按请求回填。
      return { total: total, hasMore: hasMore, includesInactive: i.includeInactive, items: items };
    },

    getStock: function (c, i) {
      var query = CAPABILITIES + (i.skuId ? "&sku_id=" + queryEscape(i.skuId) : "");
      var d = read(c, "GET", "/api/supply/products/" + pathEscape(i.productId) + "/stock", query);
      return { stock: integer(d.stock) };
    },

    createOrder: function (c, i) {
      // 字段顺序与 Go 的 map 序列化一致（按键名排序）。规格商品按 card_purchase.v1 声明能力并带 sku_id。
      var body = '{"callback_url":' + goString(i.callbackUrl || "") + ',"downstream_order_no":' + goString(i.orderNo);
      if (i.skuId) body += ',"manual_form_data":null';
      body += ',"product_id":' + goString(i.productId) + ',"quantity":' + String(i.quantity);
      if (i.skuId) body += ',"required_capability":"card_purchase.v1","sku_id":' + goString(i.skuId);
      body += "}";
      var r;
      try {
        r = send(c, "POST", "/api/supply/orders", "", body);
      } catch (e) {
        if (e && has(UNCERTAIN_HOST_CODES, e.hostCode)) host.fail("PURCHASE_UNCERTAIN", "下单请求结果未知");
        throw e; // 请求没有发出（如目的地被拒），宿主据此判为可重试
      }
      if (r.status < 200 || r.status >= 300) {
        var code = errorCode(r.body).toLowerCase();
        if (code === "supply.idempotency_conflict") host.fail("DUPLICATE_SUBMIT", "同一订单号已用于不同的商品或数量");
        if (has(FORM_CODES, code)) host.fail("PURCHASE_NOT_ACCEPTED", "上游拒绝：购买资料无效（" + code + "）");
        if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
        // 只把形如错误码的上游文字放进消息，不带响应体。
        var known = /^[a-z0-9_.\-]{1,64}$/.test(code) ? "（" + code + "）" : "";
        if (r.status >= 400 && r.status < 500) host.fail("PURCHASE_NOT_ACCEPTED", "上游拒绝：HTTP " + r.status + known);
        host.fail("PURCHASE_UNCERTAIN", "上游下单返回 HTTP " + r.status);
      }
      var d, status, id, amount, cards;
      try {
        d = host.json.parse(r.body);
        if (d === null || typeof d !== "object" || Array.isArray(d)) throw new Error("下单响应不是对象");
        status = orderStatus(d);
        id = idStr(d.supply_order_id);
        amount = integer(d.amount);
        cards = cardsOf(d);
      } catch (e) {
        host.fail("PURCHASE_UNCERTAIN", "下单响应无法解析");
      }
      if (text(d.status) === "rejected") {
        if (d.charged === true) host.fail("PURCHASE_UNCERTAIN", "上游拒绝但已扣款");
        switch (d.error_code) {
          case "no_stock": host.fail("NO_STOCK", "上游无库存"); break;
          case "product_unavailable": host.fail("PRODUCT_UNAVAILABLE", "上游商品不可售"); break;
          case "insufficient_balance": host.fail("INSUFFICIENT_BALANCE", "上游余额不足"); break;
        }
        host.fail("PURCHASE_UNCERTAIN", "上游拒绝原因未知");
      }
      if (id === "") host.fail("PURCHASE_UNCERTAIN", "下单响应缺少订单号");
      var out = { upstreamOrderId: id, status: status === "delivered" ? "delivered" : "pending", amountCents: amount };
      if (cards.length > 0) out.cards = cards;
      return out;
    },

    getOrder: function (c, i) {
      var d = read(c, "GET", "/api/supply/orders/" + pathEscape(i.upstreamOrderId), "");
      var out = { upstreamOrderId: i.upstreamOrderId, status: wireStatus(orderStatus(d)), amountCents: integer(d.amount) };
      var cards = cardsOf(d);
      if (cards.length > 0) out.cards = cards;
      return out;
    },

    refundOrder: function (c, i) {
      var r = send(c, "POST", "/api/supply/orders/" + pathEscape(i.upstreamOrderId) + "/refund", "");
      if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
      if (r.status < 200 || r.status >= 300) throw new Error("上游退款返回 HTTP " + r.status);
      var d = null;
      try { d = host.json.parse(r.body); } catch (e) { d = null; }
      if (!d || d.ok !== true) throw new Error("上游退款返回 ok=false");
      return null;
    },

    // verifyCallback：四头双口径验签（新口径含 md5(查询串)，旧口径没有这一段）；zcard 回调不带卡密。
    verifyCallback: function (c, i) {
      var key = i.headers["x-supply-key"] || "";
      var ts = i.headers["x-supply-timestamp"] || "";
      var nonce = i.headers["x-supply-nonce"] || "";
      var sig = i.headers["x-supply-signature"] || "";
      if (key === "" || ts === "" || nonce === "" || sig === "" || !host.crypto.equal(key, c.credentials.api_key)) host.fail("CREDENTIALS_INVALID", "回调鉴权头无效");
      if (!/^[0-9]+$/.test(ts) || Math.abs(nowSeconds() - Number(ts)) > CALLBACK_SKEW) host.fail("CREDENTIALS_INVALID", "回调时间戳超出允许偏差");
      var parts = [i.method, i.path, ts, nonce, host.crypto.hash("md5", i.body)];
      var oldSig = host.crypto.hmac("sha256", c.credentials.api_secret, parts.join("\n"));
      parts.push(host.crypto.hash("md5", i.rawQuery));
      var newSig = host.crypto.hmac("sha256", c.credentials.api_secret, parts.join("\n"));
      // 两个比较都做完，不因第一个命中而提前返回。
      var okOld = host.crypto.equal(oldSig, sig);
      var okNew = host.crypto.equal(newSig, sig);
      if (!okOld && !okNew) host.fail("CREDENTIALS_INVALID", "回调签名无效");
      var p = host.json.parse(i.body);
      if (p === null || typeof p !== "object" || Array.isArray(p)) throw new Error("回调载荷不是对象");
      var out = { orderNo: text(p.downstream_order_no), status: wireStatus(text(p.status)), replayKey: ts + "|" + sig };
      if (p.amount !== undefined && p.amount !== null) {
        if (typeof p.amount !== "number" || p.amount % 1 !== 0) throw new Error("回调金额无效"); // 同 Go 的 int64 字段：只接受整数数字
        out.amountCents = p.amount;
      }
      if (out.orderNo === "") host.fail("CREDENTIALS_INVALID", "回调缺少订单号");
      return out;
    }
  };
})();
