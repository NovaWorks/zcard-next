// 独角数卡（dujiao-next）渠道驱动。
// 协议按内置实现 server/internal/mods/supply/adapter/dujiao.go、dujiao_stock.go 移植，
// 回调验签按 server/internal/mods/supply/data_callback_verify.go 的 verifyDujiaoCallback。
//
// 约定：
// - 三头 HMAC：Dujiao-Next-Api-Key / -Timestamp / -Signature，签名串 = METHOD\nPATH(不含查询串)\n时间戳\nmd5(请求体)；
// - 金额是“元”字符串，按字符串拆整数与小数部分换算成分，不经过浮点数；
// - 上游标识一律转成字符串；响应一律用 host.json.parse 解析（超出安全范围的整数会得到字符串）；
// - 下单请求发出后遇到超时、网络错误或解析失败抛 PURCHASE_UNCERTAIN，上游明确拒绝才抛永久错误或 PURCHASE_NOT_ACCEPTED；
// - 429 抛 RATE_LIMITED；不在顶层访问 host；不记录响应体和卡密。

var driver = (function () {
  // lookup 返回查表函数：只认自有键，上游给出 "toString" 之类的值时不会取到原型上的东西。
  function lookup(table) {
    return function (key) {
      return typeof key === "string" && Object.prototype.hasOwnProperty.call(table, key) ? table[key] : "";
    };
  }
  var CALLBACK_SIGN_PATH = "/api/v1/upstream/callback"; // 回调签名串里的路径是协议常量，不是实际接收路径
  var CALLBACK_SKEW = 60;
  var ORDER_STATUSES = ["pending", "delivered", "rejected", "failed", "refunded", "partially_refunded", "refunding", "canceled", "expired"];
  var STOPPED = ["refunded", "partially_refunded", "refunding", "canceled", "cancelled", "failed", "rejected", "expired"];
  // 上游错误码到驱动错误码（与内置实现的哨兵归一化一致）。
  var upstreamCodeOf = lookup({
    insufficient_balance: "INSUFFICIENT_BALANCE", balance_not_enough: "INSUFFICIENT_BALANCE", payment_failed: "INSUFFICIENT_BALANCE",
    insufficient_stock: "NO_STOCK", no_stock: "NO_STOCK", out_of_stock: "NO_STOCK",
    product_unavailable: "PRODUCT_UNAVAILABLE", sku_unavailable: "PRODUCT_UNAVAILABLE",
    product_deleted: "PRODUCT_DELETED", product_not_found: "PRODUCT_DELETED"
  });
  // 上游以资料或规格无效拒绝的错误码。内置实现判为购买资料无效；线格式没有这个错误码，
  // 驱动按未受理（PURCHASE_NOT_ACCEPTED）处理并在消息里写明原因（台账裁定 R25）。
  var FORM_CODES = ["bad_request"];
  var UNCERTAIN_HOST_CODES = ["HOST_TIMEOUT", "HOST_NETWORK", "HOST_RESPONSE_TOO_LARGE", "HOST_BAD_ENCODING"];
  // Go 的 strings.TrimSpace 认定的空白字符。
  var SPACE = "[\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]+";
  var TRIM = new RegExp("^" + SPACE + "|" + SPACE + "$", "g");

  function has(list, v) { return list.indexOf(v) >= 0; }
  function nowSeconds() { return Math.floor(Date.now() / 1000); }
  function trimSpace(s) { return s.replace(TRIM, ""); }

  // text 取字符串字段：缺失或 null 视为空串，其余类型与 Go 解码一样视为响应格式错误。
  function text(v) {
    if (v === undefined || v === null) return "";
    if (typeof v !== "string") throw new Error("响应字段类型不符");
    return v;
  }

  // idStr 把上游标识（数字或字符串）转成字符串，口径同内置的 idString。
  function idStr(v) {
    if (v === undefined || v === null) return "";
    return String(v);
  }

  // yuanToCents 把“元”字符串换算成分，第三位小数四舍五入；空串或格式不对给 0（同内置口径）。
  function yuanToCents(v) {
    var m = /^\s*\+?(\d*)(?:\.(\d*))?/.exec(v);
    if (!m || (m[1] === "" && !m[2])) return 0;
    var frac = (m[2] || "") + "000";
    var cents = Number(m[1] || "0") * 100 + Number(frac.slice(0, 2));
    return frac.charAt(2) >= "5" ? cents + 1 : cents;
  }

  // localized 取多语言字段：zh-CN → zh-TW → zh → en-US → en → 任一非空字符串；平文字符串直接用。
  function localized(v) {
    if (typeof v === "string") return trimSpace(v);
    if (v === null || typeof v !== "object" || Array.isArray(v)) return "";
    var order = ["zh-CN", "zh-TW", "zh", "en-US", "en"];
    for (var i = 0; i < order.length; i++) {
      var s = v[order[i]];
      if (typeof s === "string" && trimSpace(s) !== "") return trimSpace(s);
    }
    var keys = Object.keys(v);
    for (var j = 0; j < keys.length; j++) {
      if (typeof v[keys[j]] === "string" && trimSpace(v[keys[j]]) !== "") return trimSpace(v[keys[j]]);
    }
    return "";
  }

  // pathEscape 与 Go 的 url.PathEscape 一致。
  function pathEscape(s) {
    return encodeURIComponent(s)
      .replace(/%(24|26|2B|3A|3D|40)/g, function (_, h) { return String.fromCharCode(parseInt(h, 16)); })
      .replace(/[!'()*]/g, function (ch) { return "%" + ch.charCodeAt(0).toString(16).toUpperCase(); });
  }

  // goString 与 Go encoding/json 的字符串输出一致（额外转义 < > & U+2028 U+2029），保证签名的字节就是发出的字节。
  function goString(s) {
    return JSON.stringify(s).replace(/[<>&\u2028\u2029]/g, function (ch) {
      return "\\u" + ("000" + ch.charCodeAt(0).toString(16)).slice(-4);
    });
  }

  // canonicalSkuID 校验并规范化数字 sku_id（同 strconv.ParseUint，0 无效）；不合法返回空串。
  function canonicalSkuID(s) {
    if (!/^[0-9]+$/.test(s)) return "";
    var d = s.replace(/^0+/, "");
    if (d === "" || d.length > 20 || (d.length === 20 && d > "18446744073709551615")) return "";
    return d;
  }

  function looksLikeJSON(body) {
    var m = /^[ \t\r\n]*(.)/.exec(body);
    return !m || m[1] === "{" || m[1] === "[";
  }

  // errorCode 取上游统一错误体里的错误码（error.code → error_code → reason）。
  function errorCode(body) {
    var p;
    try { p = host.json.parse(body); } catch (e) { return ""; }
    if (p === null || typeof p !== "object") return "";
    if (p.error && typeof p.error === "object" && typeof p.error.code === "string" && p.error.code !== "") return p.error.code;
    if (typeof p.error_code === "string" && p.error_code !== "") return p.error_code;
    if (typeof p.reason === "string") return p.reason;
    return "";
  }

  function wireStatus(s) {
    if (s === "cancelled") return "canceled";
    return has(ORDER_STATUSES, s) ? s : "pending";
  }

  // splitCards 按 \r\n / \r / \n 拆分卡密，每行按 trim 规则去空白后丢弃空行。
  function splitCards(payload, trim) {
    var out = [];
    if (payload === "") return out;
    var lines = payload.split(/\r\n|\r|\n/);
    for (var i = 0; i < lines.length; i++) {
      var l = trim(lines[i]);
      if (l !== "") out.push(l);
    }
    return out;
  }

  // safeCode 只把形如错误码的上游文字放进消息，避免把任意响应内容带进采购单错误。
  function safeCode(code) {
    return typeof code === "string" && /^[A-Za-z0-9_.\-]{1,64}$/.test(code);
  }

  // rejectPurchase 上游已明确拒绝下单（4xx 或 ok=false）：先按错误码归一化成永久错误，
  // 其余按未受理处理，消息写明原因与上游错误码，不带响应体。
  function rejectPurchase(code, status) {
    var mapped = upstreamCodeOf(code);
    if (mapped) host.fail(mapped, "上游拒绝下单（" + code + "）");
    if (has(FORM_CODES, code)) host.fail("PURCHASE_NOT_ACCEPTED", "上游拒绝：购买资料无效（" + code + "）");
    var reason = status ? "HTTP " + status : "未给出原因";
    host.fail("PURCHASE_NOT_ACCEPTED", "上游拒绝：" + reason + (safeCode(code) ? "（" + code + "）" : ""));
  }

  // hasForm 报告商品是否带购买表单（与 ZCard 驱动同一口径：fields 非空）；驱动传不了购买资料，这类商品跳过。
  function hasForm(form) {
    return !!(form && typeof form === "object" && Array.isArray(form.fields) && form.fields.length > 0);
  }

  function trimSpaceTab(s) { return s.replace(/^[ \t]+|[ \t]+$/g, ""); }

  // send 发出一次带签名的请求；query 是已编码的查询串（不参与签名），body 缺省表示不带请求体。
  function send(c, method, path, query, body) {
    var ts = String(nowSeconds());
    var sig = host.crypto.hmac("sha256", c.credentials.api_secret, [method, path, ts, host.crypto.hash("md5", body || "")].join("\n"));
    var req = {
      method: method,
      url: c.baseUrl.replace(/\/+$/, "") + path + (query ? "?" + query : ""),
      headers: {
        "Dujiao-Next-Api-Key": c.credentials.api_key,
        "Dujiao-Next-Timestamp": ts,
        "Dujiao-Next-Signature": sig,
        "Content-Type": "application/json"
      }
    };
    if (body !== undefined) req.body = body;
    return host.http.request(req);
  }

  // readJSON 用于非采购操作：429 与 2xx 非 JSON（疑似网关拦截）按限流；其余非 2xx 抛出带状态与错误码的异常。
  function readJSON(r) {
    if (r.status < 200 || r.status >= 300) {
      var e = new Error("上游返回 HTTP " + r.status);
      e.upstreamCode = errorCode(r.body);
      e.status = r.status;
      throw e;
    }
    if (!looksLikeJSON(r.body)) host.fail("RATE_LIMITED", "上游返回非 JSON 内容（疑似网关拦截）");
    var d = host.json.parse(r.body);
    if (d === null || typeof d !== "object" || Array.isArray(d)) throw new Error("响应不是对象");
    return d;
  }

  function failIfRateLimited(e) {
    if (e && e.status === 429) host.fail("RATE_LIMITED", "上游限流");
  }

  var UNKNOWN = { error: "unknown" };
  var UNAVAILABLE = { error: "unavailable" };

  // productStock 移植 dujiaoProduct.stock：skuCode 为空时汇总所有在售 SKU，-1 表示无限。
  function productStock(p, skuCode) {
    var skus = p.skus;
    if (skus !== undefined && skus !== null && !Array.isArray(skus)) return UNKNOWN;
    var hasSKUs = Array.isArray(skus);
    var seen = Object.create(null);
    var total = 0;
    var unlimited = false;
    for (var i = 0; hasSKUs && i < skus.length; i++) {
      var sk = skus[i] || {};
      var code = idStr(sk.id);
      if (code === "" || seen[code]) return UNKNOWN;
      seen[code] = true;
      if (skuCode !== "" && skuCode !== code) continue;
      if (sk.is_active !== true) {
        if (skuCode !== "") return UNAVAILABLE;
        continue;
      }
      var q = sk.stock_quantity;
      if (typeof q !== "number" || q < -1) return UNKNOWN;
      if (skuCode !== "") return { stock: q };
      if (q === -1) unlimited = true;
      else total += q;
      if (total > 2147483647) return UNKNOWN;
    }
    if (skuCode !== "") return UNAVAILABLE;
    if (!hasSKUs && typeof p.stock_quantity === "number") {
      return p.stock_quantity < -1 ? UNKNOWN : { stock: p.stock_quantity };
    }
    if (!hasSKUs) return UNKNOWN;
    return { stock: unlimited ? -1 : total };
  }

  // toProduct 移植 dujiaoProduct.toProduct。priceCents 即本账号的单件拿货价（price_amount 已按账号定价）。
  function toProduct(p) {
    var id = idStr(p.id);
    var item = { id: id, name: localized(p.title) || id, priceCents: yuanToCents(text(p.price_amount)), active: p.is_active === true, stock: -2 };
    var category = idStr(p.category_id);
    if (category !== "") item.categoryId = category;
    var description = localized(p.content) || localized(p.description);
    if (description !== "") item.description = description;
    if (Array.isArray(p.images)) {
      for (var i = 0; i < p.images.length; i++) {
        if (text(p.images[i]) !== "") { item.cover = p.images[i]; break; }
      }
    }
    var stock = productStock(p, "");
    if (stock.stock !== undefined) item.stock = stock.stock;
    if (Array.isArray(p.skus)) {
      item.skus = [];
      for (var j = 0; j < p.skus.length; j++) {
        var s = p.skus[j] || {};
        if (s.is_active !== true) continue; // 下架 SKU 不同步
        var skuID = idStr(s.id);
        var sku = { id: skuID, code: skuID, name: text(s.sku_code) || skuID, priceCents: yuanToCents(text(s.price_amount)), stock: -2, active: true };
        if (typeof s.stock_quantity === "number" && s.stock_quantity >= -1) sku.stock = s.stock_quantity;
        if (s.spec_values && typeof s.spec_values === "object" && !Array.isArray(s.spec_values)) {
          sku.specValues = {};
          var keys = Object.keys(s.spec_values);
          for (var k = 0; k < keys.length; k++) sku.specValues[keys[k]] = text(s.spec_values[keys[k]]);
        }
        item.skus.push(sku);
      }
    }
    return item;
  }

  return {
    ping: function (c) {
      var d;
      try {
        d = readJSON(send(c, "POST", "/api/v1/upstream/ping", ""));
      } catch (e) {
        failIfRateLimited(e);
        throw e;
      }
      if (d.ok !== true) throw new Error("上游 ping 返回 ok=false");
      return {
        siteName: text(d.site_name),
        protocolVersion: text(d.protocol_version),
        balanceCents: yuanToCents(text(d.balance)),
        currency: text(d.currency)
      };
    },

    listCategories: function (c) {
      var r = send(c, "GET", "/api/v1/upstream/categories", "");
      if (r.status === 404) return { items: [] }; // 旧版上游没有分类接口
      var d;
      try {
        d = readJSON(r);
      } catch (e) {
        failIfRateLimited(e);
        throw e;
      }
      var items = [];
      var list = Array.isArray(d.categories) ? d.categories : [];
      for (var i = 0; i < list.length; i++) {
        var id = idStr(list[i].id);
        if (id === "") continue;
        var cat = { id: id, name: localized(list[i].name) || id };
        var parent = idStr(list[i].parent_id);
        if (parent !== "") cat.parentId = parent;
        items.push(cat);
      }
      return { items: items };
    },

    listProducts: function (c, i) {
      var size = i.pageSize > 0 ? i.pageSize : 50;
      var query = (i.includeInactive ? "include_inactive=true&" : "") + "page=" + i.page + "&page_size=" + size;
      var d;
      try {
        d = readJSON(send(c, "GET", "/api/v1/upstream/products", query));
      } catch (e) {
        failIfRateLimited(e);
        throw e;
      }
      if (d.ok !== true || typeof d.total !== "number" || d.total % 1 !== 0 || d.total < 0 || !Array.isArray(d.items)) {
        throw new Error("invalid catalog response");
      }
      var items = [];
      for (var k = 0; k < d.items.length; k++) {
        var p = d.items[k];
        if (p && typeof p === "object" && idStr(p.id) !== "" && !hasForm(p.manual_form_schema)) items.push(toProduct(p));
      }
      // 跳过的表单商品不从 total 里扣除，hasMore 仍按上游分页口径计算（与 ZCard 驱动相同）。
      // includes_inactive 是回声字段：旧版上游不认识 include_inactive 参数时为 false，删除对账据此禁用。
      return { total: d.total, hasMore: i.page * size < d.total, includesInactive: d.includes_inactive === true, items: items };
    },

    getStock: function (c, i) {
      var d;
      try {
        d = readJSON(send(c, "GET", "/api/v1/upstream/products/" + pathEscape(i.productId), ""));
      } catch (e) {
        var mapped = upstreamCodeOf(e.upstreamCode);
        if (mapped === "PRODUCT_DELETED" || mapped === "PRODUCT_UNAVAILABLE") host.fail(mapped, "上游商品不可售");
        failIfRateLimited(e);
        throw e;
      }
      var p = d.product;
      if (d.ok !== true || !p || typeof p !== "object" || idStr(p.id) !== i.productId) throw new Error("invalid product detail");
      if (p.is_active !== true) host.fail("PRODUCT_UNAVAILABLE", "上游商品已下架");
      var stock = productStock(p, i.skuId || "");
      if (stock === UNAVAILABLE) host.fail("PRODUCT_UNAVAILABLE", "上游规格已下架");
      if (stock === UNKNOWN) throw new Error("上游库存未知");
      return { stock: stock.stock };
    },

    // createOrder：dujiao 下单对象是数字 sku_id；规格商品用 skuId，无规格回退 productId。
    createOrder: function (c, i) {
      var skuID = canonicalSkuID(i.skuId || i.productId);
      if (skuID === "") host.fail("PURCHASE_NOT_ACCEPTED", "下单标识不是数字 sku_id");
      // 字段顺序与 Go 的 map 序列化一致（按键名排序），sku_id 是 JSON 数字。
      var body = '{"callback_url":' + goString(i.callbackUrl || "") +
        ',"downstream_order_no":' + goString(i.orderNo) +
        ',"quantity":' + String(i.quantity) +
        ',"sku_id":' + skuID +
        ',"trace_id":' + goString(i.traceId || "") + "}";
      var r;
      try {
        r = send(c, "POST", "/api/v1/upstream/orders", "", body);
      } catch (e) {
        if (e && has(UNCERTAIN_HOST_CODES, e.hostCode)) host.fail("PURCHASE_UNCERTAIN", "下单请求结果未知");
        throw e; // 请求没有发出（如目的地被拒），宿主据此判为可重试
      }
      if (r.status < 200 || r.status >= 300) {
        var upstream = errorCode(r.body);
        if (upstreamCodeOf(upstream) || has(FORM_CODES, upstream)) rejectPurchase(upstream, r.status);
        if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
        if (r.status >= 400 && r.status < 500) rejectPurchase(upstream, r.status);
        host.fail("PURCHASE_UNCERTAIN", "上游下单返回 HTTP " + r.status);
      }
      var d;
      try {
        d = host.json.parse(r.body);
      } catch (e) {
        host.fail("PURCHASE_UNCERTAIN", "下单响应无法解析");
      }
      if (d === null || typeof d !== "object" || Array.isArray(d)) host.fail("PURCHASE_UNCERTAIN", "下单响应无法解析");
      if (d.ok === false) {
        rejectPurchase(typeof d.error_code === "string" ? d.error_code : "", 0);
      }
      if (d.ok !== true) host.fail("PURCHASE_UNCERTAIN", "下单响应缺少 ok");
      // 查单端点用数字订单 ID（order_no 只作展示），缺省时回退 order_no。
      var id = idStr(d.order_id);
      if (id === "" || id === "0") id = text(d.order_no);
      if (id === "") host.fail("PURCHASE_UNCERTAIN", "下单响应缺少订单号");
      return { upstreamOrderId: id, status: text(d.status) === "delivered" ? "delivered" : "pending", amountCents: yuanToCents(text(d.amount)) };
    },

    getOrder: function (c, i) {
      var d;
      try {
        d = readJSON(send(c, "GET", "/api/v1/upstream/orders/" + pathEscape(i.upstreamOrderId), ""));
      } catch (e) {
        failIfRateLimited(e);
        throw e;
      }
      if (d.ok !== true) throw new Error("上游返回 ok=false");
      var status = text(d.status);
      var cards = [];
      var f = d.fulfillment;
      if (f !== undefined && f !== null) {
        if (text(f.status) === "delivered" && !has(STOPPED, status)) status = "delivered";
        // 已退款、已取消等订单不再交出旧的交付内容。
        if (!has(STOPPED, status)) cards = splitCards(text(f.payload), trimSpace);
      }
      var out = { upstreamOrderId: i.upstreamOrderId, status: wireStatus(status), amountCents: yuanToCents(text(d.amount)) };
      if (cards.length > 0) out.cards = cards;
      return out;
    },

    verifyCallback: function (c, i) {
      var key = i.headers["dujiao-next-api-key"] || "";
      var ts = i.headers["dujiao-next-timestamp"] || "";
      var sig = i.headers["dujiao-next-signature"] || "";
      if (key === "" || ts === "" || sig === "" || !host.crypto.equal(key, c.credentials.api_key)) host.fail("CREDENTIALS_INVALID", "回调鉴权头无效");
      if (!/^[0-9]+$/.test(ts) || Math.abs(nowSeconds() - Number(ts)) > CALLBACK_SKEW) host.fail("CREDENTIALS_INVALID", "回调时间戳超出允许偏差");
      var expected = host.crypto.hmac("sha256", c.credentials.api_secret, ["POST", CALLBACK_SIGN_PATH, ts, host.crypto.hash("md5", i.body)].join("\n"));
      if (!host.crypto.equal(expected, sig)) host.fail("CREDENTIALS_INVALID", "回调签名无效");
      var p = host.json.parse(i.body);
      if (p === null || typeof p !== "object" || Array.isArray(p)) throw new Error("回调载荷不是对象");
      text(p.event); // 只校验类型：与内置实现一样，字段类型不对即视为载荷无效
      var status = text(p.status);
      var out = { orderNo: text(p.downstream_order_no), status: status, replayKey: ts + "|" + sig };
      var f = p.fulfillment;
      if (f !== undefined && f !== null && text(f.status) === "delivered" && !has(STOPPED, status)) {
        out.status = "delivered";
        var cards = splitCards(text(f.payload), trimSpaceTab);
        if (cards.length > 0) out.cards = cards;
      }
      if (out.orderNo === "") host.fail("CREDENTIALS_INVALID", "回调缺少订单号");
      out.status = wireStatus(out.status);
      return out;
    }
  };
})();
