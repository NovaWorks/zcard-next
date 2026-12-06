// 渠道驱动骨架（supply.adapter.v1）。复制本目录，改清单的 id、displayName、credentials，再按上游协议填写各操作。
//
// 基本规则（宿主契约见 ../host.d.ts）：
// - 脚本只声明全局对象 driver；不要在顶层调用 host（准备阶段调用任何宿主函数都会失败）。
// - 每个操作的第一个参数是渠道连接信息 c = { baseUrl, credentials }，credentials 的键来自清单 driver.credentials。
// - 金额一律是整数“分”，上游标识一律是字符串；上游给的金额是小数字符串时按字符串换算，不要经过浮点数。
// - 解析响应用 host.json.parse（超出安全范围的整数会得到字符串，订单号不会丢精度）。
// - 用 host.fail(code, message) 返回约定的错误码；message 不要带凭据、响应体或卡密。
// - 脚本执行时间上限 500ms（哈希、签名、JSON 解析都计入；等待网络的时间不计入）。

var driver = (function () {
  // request 发出一次请求并返回解析后的 JSON。这里演示一个最简单的 Bearer 鉴权，按上游协议替换。
  function request(c, method, path, body) {
    var req = {
      method: method,
      url: c.baseUrl.replace(/\/+$/, "") + path,
      headers: { "Authorization": "Bearer " + c.credentials.api_key, "Content-Type": "application/json" }
    };
    if (body !== undefined) req.body = JSON.stringify(body);
    var r = host.http.request(req);
    if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
    if (r.status < 200 || r.status >= 300) throw new Error("上游返回 HTTP " + r.status);
    return host.json.parse(r.body);
  }

  return {
    // ping：连通测试。入参 i 为 null。
    // 返回 { balanceCents, siteName?, protocolVersion?, currency? }；余额未知时 balanceCents 给 -1。
    // 凭据被上游拒绝时抛 CREDENTIALS_INVALID。
    ping: function (c) {
      var d = request(c, "GET", "/api/ping");
      return { balanceCents: -1, siteName: String(d.name || "") };
    },

    // listProducts：分页拉取商品。入参 { page, pageSize, includeInactive }。
    // 返回 { total, hasMore?, includesInactive?, items: [商品] }，每页最多 200 个商品。
    // 商品：{ id, name, priceCents, active, stock, categoryId?, description?, cover?, skus? }。
    // priceCents 是本账号的单件拿货价（上游币种，分），宿主把它记为渠道成本（FactoryPrice），不是零售价。
    // stock：-1 表示无限，-2 表示未知。includesInactive 只在上游确实返回了下架商品时给 true。
    // skus：给出 skus 就必须列全在售规格（宿主据此认为没列出的规格已下架或已删除）；规格未知时不要给这个字段。
    // 错误码：上游限流（429）抛 RATE_LIMITED；凭据被上游拒绝抛 CREDENTIALS_INVALID；
    // 其余失败（网络错误、响应格式不对等）直接抛异常，宿主按驱动暂不可用处理，不要抛采购相关的错误码。
    listProducts: function (c, i) {
      var d = request(c, "GET", "/api/products?page=" + i.page + "&page_size=" + i.pageSize);
      var items = [];
      for (var k = 0; k < (d.items || []).length; k++) {
        var p = d.items[k];
        items.push({ id: String(p.id), name: String(p.name), priceCents: Number(p.price_cents), active: p.active === true, stock: -2 });
      }
      return { total: Number(d.total), items: items };
    },

    // getStock：实时库存。入参 { productId, skuId? }。返回 { stock }（-1 无限，-2 未知）。
    // 上游明确说商品已删除抛 PRODUCT_DELETED，已下架抛 PRODUCT_UNAVAILABLE；429 抛 RATE_LIMITED。
    getStock: function (c, i) {
      var d = request(c, "GET", "/api/products/" + encodeURIComponent(i.productId) + "/stock");
      return { stock: Number(d.stock) };
    },

    // createOrder：提交采购。入参 { productId, skuId?, quantity, orderNo, traceId?, callbackUrl? }。
    // 返回 { upstreamOrderId, status: "delivered" | "pending", amountCents, cards? }。
    // orderNo 是幂等键：必须原样发给上游；宿主重试同一笔采购时一定带同一个 orderNo，上游据此去重。
    // 错误规则：
    //   1) 请求发出后遇到超时、网络错误或响应无法解析，抛 PURCHASE_UNCERTAIN（结果未知，宿主转人工核对，不会自动重买）；
    //   2) 上游明确拒绝时才抛对应的永久错误（INSUFFICIENT_BALANCE、NO_STOCK、PRODUCT_UNAVAILABLE、PRODUCT_DELETED、DUPLICATE_SUBMIT）
    //      或 PURCHASE_NOT_ACCEPTED（明确未受理，可重试）；
    //   3) 上游限流（429）抛 RATE_LIMITED。
    createOrder: function (c, i) {
      var r;
      try {
        r = host.http.request({
          method: "POST",
          url: c.baseUrl.replace(/\/+$/, "") + "/api/orders",
          headers: { "Authorization": "Bearer " + c.credentials.api_key, "Content-Type": "application/json" },
          body: JSON.stringify({ product_id: i.productId, quantity: i.quantity, order_no: i.orderNo })
        });
      } catch (e) {
        // 这四种宿主错误可能发生在请求已发出之后（等待、读取或解码响应时），结果未知；
        // 清单与正式驱动的 UNCERTAIN_HOST_CODES 相同。
        var uncertain = ["HOST_TIMEOUT", "HOST_NETWORK", "HOST_RESPONSE_TOO_LARGE", "HOST_BAD_ENCODING"];
        if (e && uncertain.indexOf(e.hostCode) >= 0) host.fail("PURCHASE_UNCERTAIN", "下单结果未知");
        // 其余宿主错误原样抛出。宿主不看错误码，只看本次操作计过数的请求：一个都没有时判为未提交、可重试，
        // 否则判为结果未确认、转人工。请求在参数与目的地清单校验通过、且未超过上限后就计数，然后才真正发出，所以：
        // HOST_REQUEST_INVALID 和按目的地清单拒绝的 HOST_DESTINATION_DENIED 不计数；拨号时被拦截的 HOST_DESTINATION_DENIED
        // 已经计数；HOST_REQUEST_LIMIT 说明此前已经发出过请求。后两种情况宿主都会判为结果未确认。
        throw e;
      }
      if (r.status === 429) host.fail("RATE_LIMITED", "上游限流");
      if (r.status >= 400 && r.status < 500) host.fail("PURCHASE_NOT_ACCEPTED", "上游拒绝：HTTP " + r.status);
      if (r.status < 200 || r.status >= 300) host.fail("PURCHASE_UNCERTAIN", "上游下单返回 HTTP " + r.status);
      var d;
      try {
        d = host.json.parse(r.body);
      } catch (e) {
        host.fail("PURCHASE_UNCERTAIN", "下单响应无法解析");
      }
      // 订单号缺失时不能记成已提交（String(undefined) 得到的 "undefined" 长度合法），按结果未确认转人工。
      var id = d && d.order_id !== undefined && d.order_id !== null ? String(d.order_id) : "";
      if (id === "") host.fail("PURCHASE_UNCERTAIN", "下单响应缺少订单号");
      return { upstreamOrderId: id, status: d.delivered === true ? "delivered" : "pending", amountCents: Number(d.amount_cents) };
    },

    // getOrder：查单。入参 { upstreamOrderId }。返回 { upstreamOrderId, status, amountCents, cards? }，
    // status 取 pending / delivered / rejected / failed / refunded / partially_refunded / refunding / canceled / expired。
    // 已退款或已取消的订单不要再返回旧的卡密。
    // 错误码：上游限流（429）抛 RATE_LIMITED；凭据被上游拒绝抛 CREDENTIALS_INVALID；
    // 其余失败直接抛异常（宿主稍后再查），不要抛采购相关的错误码，也不要把查不到当成失败状态返回。
    getOrder: function (c, i) {
      var d = request(c, "GET", "/api/orders/" + encodeURIComponent(i.upstreamOrderId));
      return { upstreamOrderId: i.upstreamOrderId, status: d.delivered === true ? "delivered" : "pending", amountCents: Number(d.amount_cents) };
    }

    // 可选操作（在清单 driver.optional 里声明后才会被调用）：
    // listCategories(c, null) → { items: [{ id, name, parentId? }] }                       声明 "categories"
    // refundOrder(c, { upstreamOrderId }) → null 或对象                                     声明 "refund"
    // verifyCallback(c, { method, path, rawQuery, headers, body }) → { orderNo, status, ... } 声明 "callback"；headers 的键是小写
  };
})();
