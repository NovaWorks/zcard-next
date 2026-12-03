/** Isolated workspace acceptance: all APIs/payments mocked; never spends real money. */
const { chromium, expect } = require(process.env.PLAYWRIGHT_MODULE || "playwright/test");
const fs = require("node:fs"),
  path = require("node:path"),
  http = require("node:http"),
  assert = require("node:assert/strict");
const root = process.env.SERVICE_DIST || path.resolve(__dirname, "../storefront/dist/service-page");
const shots = process.env.SERVICE_SCREENSHOTS || "/tmp/zcard-service-workspace";
fs.mkdirSync(shots, { recursive: true });
const server = http.createServer((req, res) => {
  let file = path.join(
    root,
    new URL(req.url, "http://local").pathname.replace(/^\/service-page\//, ""),
  );
  if (!fs.existsSync(file) || fs.statSync(file).isDirectory())
    file = path.join(root, "service.html");
  res.setHeader(
    "Content-Type",
    { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml" }[
      path.extname(file)
    ] || "application/octet-stream",
  );
  res.end(fs.readFileSync(file));
});
const schema = {
  version: 1,
  revision: "fixture-v2",
  profile: "default",
  purchasable: true,
  fields: [
    { key: "link", label: "目标链接", type: "url", required: true, max_length: 500 },
    { key: "quantity", label: "服务数量", type: "integer", required: true, min: 100, max: 10000 },
  ],
  quantity: { mode: "explicit", field: "quantity", min: 100, max: 10000, step: 100 },
  billing: { mode: "quoted_total", currency: "CNY", verified: true },
  cancel: true,
  refill: false,
};
const description =
  "<p><strong>请在下单前阅读服务说明。</strong></p><p>链接：公开视频链接</p><p>地区：全球</p><p>开始时间：0–5 分钟</p>" +
  "<p>服务繁忙时处理进度可能变化，请在原订单完成后再次下单。</p>".repeat(12);
const products = [
  { id: 1, name: "视频播放量 · 全球", description, category_id: 1, social_schema: schema },
  {
    id: 2,
    name: "频道浏览量",
    description: "<p>提交公开频道链接，确认服务后下单。</p>",
    category_id: 2,
    social_schema: schema,
  },
];
const categories = [
  { id: 1, name: "视频互动", icon: "🎬" },
  { id: 2, name: "频道服务", icon: "📣" },
];
const money = (n) => "¥" + (n / 100).toFixed(2);
(async () => {
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN });
  try {
    const cases = [
      [1630, 1000, "zh_CN", false],
      [1280, 1000, "zh_CN", false],
      [1024, 900, "zh_CN", false],
      [768, 1024, "zh_CN", false],
      [601, 900, "zh_CN", false],
      [390, 844, "zh_CN", false],
      [375, 812, "zh_CN", false],
      [320, 740, "zh_CN", false],
      [844, 390, "en", false],
      [390, 844, "zh_CN", true],
    ];
    for (const [width, height, locale, guest] of cases.filter(row => !process.env.SERVICE_GUEST_ONLY || row[3])) {
      const page = await browser.newPage({ viewport: { width, height }, reducedMotion: "reduce" });
      const errors = [],
        quotes = [],
        buys = [],
        quoteMap = new Map(),
        orders = new Map();
      let loseFirstBuy = true,
        delayQuote = false,
        shortExpiry = false,
        orderReads = 0;
      const access = Buffer.alloc(32, 7).toString("base64url");
      page.on("pageerror", (e) => errors.push(e.message));
      await page.addInitScript(
        ({ locale, guest }) => {
          if (!guest) localStorage.setItem("zcard_token", "fixture-member");
          localStorage.setItem("zcard_locale", locale);
        },
        { locale, guest },
      );
      await page.route("**/api/v1/**", async (route) => {
        const req = route.request(),
          url = new URL(req.url()),
          api = url.pathname;
        let data = { items: [], entries: [] };
        if (api.endsWith("/config"))
          data = {
            entries: Object.entries({
              "site.name": "星河商城",
              "site.logo": "",
              "i18n.base_currency": "CNY",
              "i18n.enabled_locales": ["zh_CN", "en"],
              "i18n.default_locale": "zh_CN",
              "security.captcha_order": guest,
            }).map(([key, value]) => ({ key, value_json: key === "security.captcha_order" ? " " + JSON.stringify(value) + " " : JSON.stringify(value) })),
          };
        if (api.endsWith("/currencies"))
          data = { currencies: [{ code: "CNY", symbol: "¥", position: "prefix", precision: 5, rate_json: "1" }] };
        if (api.endsWith("/captcha/image"))
          data = {
            captcha_id: "fixture-captcha",
            image_base64: "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==",
            length: 4,
            charset: "digit",
          };
        if (api.endsWith("/user/me")) data = { user_id: 1, username: "demo_member" };
        if (api.endsWith("/wallet")) data = { available_cents: 328050, frozen_cents: 0 };
        if (api.endsWith("/member-level"))
          data = { current: { name: locale === "en" ? "Standard member" : "普通会员" } };
        if (api.includes("/social-pages/")) {
          let items = products;
          const keyword = url.searchParams.get("keyword") || "",
            category = Number(url.searchParams.get("category_id"));
          if (keyword === "missing") items = [];
          else if (keyword)
            items = items.filter((p) => p.name.includes(keyword) || keyword === `S${p.id}`);
          if (category) items = items.filter((p) => p.category_id === category);
          data = {
            kind: "social",
            slug: "services",
            page_key: "fixture-page-v2",
            title: locale === "en" ? "Social services" : "社媒服务中心",
            items,
            categories,
            total: items.length,
            page: 1,
            page_size: 100,
          };
        }
        if (api.endsWith("/social/schema")) data = schema;
        if (api.endsWith("/social/quotes")) {
          const body = req.postDataJSON();
          quotes.push(body);
          data = {
            quote_id: `quote-${quotes.length}`,
            amount_cents: Number(body.parameters.quantity) * 3,
            currency: "CNY",
            ...(guest && body.parameters.quantity === "1000" ? { calculated_amount: "29.999996" } : {}),
            quantity: Number(body.parameters.quantity),
            expires_at: Math.floor(Date.now() / 1000) + (shortExpiry ? 2 : 300),
          };
          quoteMap.set(data.quote_id, data);
          if (delayQuote && body.parameters.quantity === "900")
            await new Promise((resolve) => setTimeout(resolve, 900));
        }
        if (api.endsWith("/payment/channels"))
          data = { channels: [{ code: "wallet", driver: "wallet", fee: 0 }] };
        if (api.endsWith("/social/orders")) {
          const body = req.postDataJSON();
          buys.push(body);
          const no = `fixture-${body.request_id}`,
            ids = body.quote_ids || [body.quote_id],
            total = ids.reduce((n, id) => n + quoteMap.get(id).amount_cents, 0);
          assert.ok(!guest || body.guest_contact === "guest@example.test");
          if (!orders.has(no)) orders.set(no, { status: "pending_payment", total_cents: total });
          if (loseFirstBuy) {
            loseFirstBuy = false;
            return route.abort("failed");
          }
          data = {
            order_no: no,
            total_cents: total,
            ...(guest ? { order_access_token: access } : {}),
          };
        }
        if (/\/orders\/fixture-/.test(api)) {
          orderReads++;
          if (guest)
            assert.equal(
              req.headers()["x-order-access-token"],
              access,
              "guest order must use its access token",
            );
          data = orders.get(decodeURIComponent(api.split("/").at(-1)));
        }
        if (api.endsWith("/payment/quote")) {
          const order = orders.get(req.postDataJSON().order_no);
          data = {
            base_cents: order.total_cents,
            total_cents: order.total_cents,
            fee_cents: 0,
            channel: "wallet",
            quote_key: "wallet-quote",
          };
        }
        if (api.endsWith("/payments")) {
          orders.get(req.postDataJSON().order_no).status = "paid";
          data = { type: "success", payment_id: 1 };
        }
        await route.fulfill({ json: data });
      });
      await page.route("**/payment/fixture-*", (route) =>
        route.fulfill({ contentType: "text/html", body: "<h1>Payment fixture</h1>" }),
      );
      const origin = `http://127.0.0.1:${server.address().port}`;
      await page.goto(origin + "/services");
      await expect(page.locator("#service-link")).toBeVisible();
      if (width === 1630) {
        await page.getByRole("button", {name:"频道服务",exact:true}).click();
        await expect(page.locator('.service-selectors select')).toHaveValue('2');
        await page.getByRole("button", {name:"全部服务",exact:true}).click();
        await expect(page.locator('.service-selectors select option')).toHaveCount(2);
        await page.locator('.service-search input').fill('missing');
        await expect(page.locator('.service-empty')).toContainText('暂无匹配服务');
        await page.locator('.service-search input').fill('');
        await expect(page.locator('#service-link')).toBeVisible();
        await page.locator('.service-selectors select').selectOption('1');
        await expect(page.locator('#service-link')).toBeVisible();
      }

      await expect(page.locator(".service-brand-identity")).toContainText("星河商城");
      await expect(page.getByRole("button", { name: "视频互动", exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: "Threads", exact: true })).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Shopee", exact: true })).toHaveCount(0);
      assert.equal(
        await page.evaluate(() => document.documentElement.scrollWidth > innerWidth),
        false,
        `overflow ${width}`,
      );
      const descriptionBody = page.locator(".description-body");
      if (width <= 600) {
        await expect(descriptionBody).not.toBeVisible();
        await page.locator(".description-title").click();
      }
      assert.ok(
        await descriptionBody.evaluate((el) => el.scrollHeight > el.clientHeight),
        "long descriptions stay bounded",
      );
      await page.locator(".description-title").focus();
      await page.keyboard.press("Enter");
      await expect(descriptionBody).not.toBeVisible();
      await page.keyboard.press("Enter");
      if (width <= 600) await page.locator(".description-title").click();
      await page.locator("#service-link").fill("https://example.test/video");
      await page.locator("#service-quantity").fill("1000");
      await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
        money(3000),
      );
      assert.equal(buys.length, 0, "auto quotes must never create or pay an order");
      if (guest) await page.locator("#guest-contact").fill("guest@example.test");
      await page.evaluate(() => {
        document.activeElement?.blur();
        window.scrollTo(0, 0);
      });
      await page.screenshot({
        path: path.join(shots, `service-workspace-${width}-${locale}${guest ? "-guest" : ""}.png`),
        fullPage: true,
      });
      if (locale === "en") {
        await expect(page.locator(".service-panel-heading h2")).toHaveText("Place a service order");
        await expect(page.getByRole("link", { name: "Order history", exact: true })).toBeVisible();
      }
      if ((width === 1630 || width === 390) && locale === "zh_CN") {
        if (!guest) {
          delayQuote = true;
          await page.locator("#service-quantity").fill("900");
          await expect.poll(() => quotes.some((q) => q.parameters.quantity === "900")).toBe(true);
          await page.locator("#service-quantity").fill("2000");
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(6000),
          );
          await page.waitForTimeout(500);
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(6000),
          );
          delayQuote = false;
          await page.locator("#service-quantity").fill("1000");
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(3000),
          );
        } else {
          // Guests can buy a targeted batch and verify the whole purchase once.
          await page.getByRole("button", { name: "批量下单", exact: true }).click();
          await page.locator("#batch-fixed").fill("1000");
          await page
            .getByRole("textbox", { name: "第 1 条链接", exact: true })
            .fill("https://example.test/guest-one");
          await page.getByRole("button", { name: "添加一行", exact: true }).click();
          await page
            .getByRole("textbox", { name: "第 2 条链接", exact: true })
            .fill("https://example.test/guest-two");
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(6000),
          );
          // The two unrounded amounts sum to 59.999992. Display rounding happens after the sum.
          await expect(page.getByText("按量金额（结算取整前）：¥59.99999", { exact: true })).toBeVisible();
          await page.getByRole("textbox", { name: "验证码", exact: true }).fill("1234");
        }
        await page.getByRole("button", { name: "立即购买", exact: true }).click();
        await expect(
          page.getByRole("button", { name: "继续未完成订单", exact: true }),
        ).toBeEnabled();
        await page.getByRole("button", { name: "继续未完成订单", exact: true }).click();
        await expect.poll(() => orderReads).toBeGreaterThan(0);
        const identity = (body) => ({
          quote_id: body.quote_id,
          quote_ids: body.quote_ids,
          request_id: body.request_id,
          guest_contact: body.guest_contact,
        });
        assert.deepEqual(
          identity(buys[0]),
          identity(buys[1]),
          "lost response must retain original quote IDs and purchase ID",
        );
        if (guest) {
          await expect(page).toHaveURL(/\/payment\/fixture-/);
          assert.equal(buys[0].quote_ids.length, 2);
          assert.equal(buys[0].captcha_code, "1234");
          assert.equal(
            await page.evaluate(
              () =>
                Object.keys(sessionStorage).filter((key) => key.startsWith("zc_access_")).length,
            ),
            1,
          );
        } else {
          await expect(page.locator(".service-success")).toBeVisible();
          await page.getByRole("button", { name: "新建订单", exact: true }).click();
          await page.getByRole("button", { name: "批量下单", exact: true }).click();
          await page.locator("#batch-fixed").fill("1000");
          await page
            .getByRole("textbox", { name: "第 1 条链接", exact: true })
            .fill("https://example.test/one");
          await page.getByRole("button", { name: "添加一行", exact: true }).click();
          await page
            .getByRole("textbox", { name: "第 2 条链接", exact: true })
            .fill("https://example.test/two");
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(6000),
          );
          await page.getByRole("radio", { name: "不同数量", exact: true }).check();
          await page.getByRole("spinbutton", { name: "第 1 条数量", exact: true }).fill("200");
          await page.getByRole("spinbutton", { name: "第 2 条数量", exact: true }).fill("300");
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(1500),
          );
          await page.getByRole("radio", { name: "随机数量", exact: true }).check();
          await page.locator("#batch-min").fill("100");
          await page.locator("#batch-max").fill("300");
          const assigned = await page
            .locator(".product-batch-row input[type=number]")
            .evaluateAll((inputs) => inputs.map((el) => Number(el.value)));
          assert.ok(assigned.every((q) => q >= 100 && q <= 300 && q % 100 === 0));
          await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
            money(assigned.reduce((a, b) => a + b, 0) * 3),
          );
          await page.evaluate(() => {
            document.activeElement?.blur();
            window.scrollTo(0, 0);
          });
          await page.screenshot({
            path: path.join(shots, `service-workspace-batch-${width}.png`),
            fullPage: true,
          });
          if (width === 1630) {
            shortExpiry = true;
            await page.locator("#batch-max").fill("400");
            const fixed = await page
              .locator(".product-batch-row input[type=number]")
              .evaluateAll((inputs) => inputs.map((el) => el.value));
            await expect(page.locator(".service-order-form .service-cost strong")).not.toHaveText(
              "—",
            );
            const count = quotes.length;
            await expect.poll(() => quotes.length, { timeout: 7000 }).toBeGreaterThan(count);
            assert.deepEqual(
              await page
                .locator(".product-batch-row input[type=number]")
                .evaluateAll((inputs) => inputs.map((el) => el.value)),
              fixed,
              "expiry must not redraw random quantities",
            );
            shortExpiry = false;
            await page.getByRole("radio", { name: "相同数量", exact: true }).check();
            await page.locator("#batch-fixed").fill("1000");
            await expect(page.locator(".service-order-form .service-cost strong")).toHaveText(
              money(6000),
            );
          }
          // A targeted batch creates one order, not separate payments for each link.
          const before = buys.length;
          await page.getByRole("button", { name: "立即购买", exact: true }).click();
          await expect(page.locator(".service-success")).toBeVisible();
          assert.equal(buys.length, before + 1);
          assert.equal(buys.at(-1).quote_ids.length, 2);
          if (width === 1630) {
            await page.getByRole('button',{name:'新建订单',exact:true}).click();
            await page.getByRole('button',{name:'全部清空',exact:true}).click();
            await page.locator('.batch-import summary').click();
            await page.locator('#batch-import').fill('https://example.test/import-one | 100\nhttps://example.test/import-two | 200');
            await page.getByRole('button',{name:'导入链接',exact:true}).click();
            await expect(page.getByRole('radio',{name:'不同数量',exact:true})).toBeChecked();
            await expect(page.locator('.product-batch-row')).toHaveCount(2);
            await expect(page.locator('.service-order-form .service-cost strong')).toHaveText(money(900));
            await page.locator('#batch-import').fill(Array(21).fill('https://example.test/limit').join('\n'));
            await page.getByRole('button',{name:'导入链接',exact:true}).click();
            await expect(page.locator('.service-error')).toContainText('每批最多 20 单');
            await expect(page.locator('.product-batch-row')).toHaveCount(2);
            assert.equal(buys.length,before+1,'imports and automatic quotes never buy orders');
          }

        }
      }
      if (!guest)
        assert.equal(
          await page.evaluate(() => document.documentElement.scrollWidth > innerWidth),
          false,
          `final overflow ${width}`,
        );
      assert.deepEqual(errors, []);
      await page.close();
      console.log(`PASS workspace ${width}x${height} ${locale} ${guest ? "guest" : "member"}`);
    }
  } finally {
    await browser.close();
  }
})()
  .catch((e) => {
    console.error(e);
    process.exitCode = 1;
  })
  .finally(() => server.close());
