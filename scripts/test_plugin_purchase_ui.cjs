// 后台内购买的浏览器验收（开源侧，模拟市场）：确认对话框、结账小窗与兜底、进度步骤、小窗消息校验、
// 需确认（两段式与权限变化）、免费插件、失败重试，以及运营、客服看不到市场。
// 开源侧没有市场服务：登录、会话、权限走真实实例进程；市场相关的后台接口（/api/v1/admin/plugins/market/**）
// 与结账小窗打开的市场页面都用 Playwright 路由模拟，响应形状照服务端 acquisition.go、market_http.go 等的 JSON。
// 由 scripts/run_plugin_sandbox.py 起真实进程与隔离夹具，用 ZCARD_PLUGIN_TEST_SCRIPT=scripts/test_plugin_purchase_ui.cjs 指定本脚本。
// 环境变量：ZCARD_TEST_BINARY、ZCARD_TEST_BASE_URL、ZCARD_TEST_FIXTURE，PLAYWRIGHT_MODULE、CHROME_PATH。
const fs = require('node:fs'), path = require('node:path'), assert = require('node:assert/strict'), crypto = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base = process.env.ZCARD_TEST_BASE_URL, fixture = process.env.ZCARD_TEST_FIXTURE, binary = process.env.ZCARD_TEST_BINARY;
if (!base || !['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) throw Error('只允许本机隔离夹具');
if (!fixture || !fs.existsSync(path.join(fixture, 'login.json')) || !binary) throw Error('需要 run_plugin_sandbox.py 生成的夹具');
const output = path.join(fixture, 'browser-purchase'); fs.mkdirSync(output, { recursive: true });
const ADMIN = '/t6-admin';
const MARKET = 'https://market.zcard.test', EVIL = 'https://evil.zcard.test';
const MARKET_API = '/api/v1/admin/plugins/market';
const login = JSON.parse(fs.readFileSync(path.join(fixture, 'login.json')));
const pass = (...m) => console.log('PASS', ...m);
const hex = n => crypto.randomBytes(n).toString('hex');
const now = () => Math.floor(Date.now() / 1000);

async function http(url, { method = 'GET', body, token } = {}) {
  const headers = { ...(token ? { Authorization: `Bearer ${token}` } : {}) };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const r = await fetch(base + url, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await r.text();
  let json = null; try { json = JSON.parse(text); } catch { /* 非 JSON */ }
  return { status: r.status, body: json, text };
}
async function signIn(username, password) {
  const r = await http('/api/v1/admin/auth/login', { method: 'POST', body: { username, password } });
  assert.equal(r.status, 200, r.text);
  return r.body.token || r.body.access_token;
}

// ---------- 模拟市场数据（字段照服务端结构，见各处注释） ----------
// 公开商品（marketaccount/contract.go 的 Listing = Product + 分类等；Price、Version 同文件）。
function listing(id, name, mode, version, price) {
  return {
    pluginId: id, name, description: `${name}（模拟市场）`, publisher: 'T6 Publisher', sellable: mode === 'paid',
    ...(price ? { price } : {}),
    versions: [{ version, mode, minCore: '1.0.0', maxCoreExclusive: '2.0.0' }],
    category: '', kind: '', recommended: false, images: [], details: '', billingMode: mode === 'paid' ? 'term' : 'free',
    history: [{ version, publishedAt: now() - 86400, status: 'published', notes: '' }],
  };
}
// 已验签目录条目（marketcontract/contract.go 的 Entry；描述与清单见 plugincontract/contract.go）。
function entry(id, name, version, mode, scopes) {
  const digest = hex(32);
  return {
    name,
    descriptor: { schemaVersion: 1, pluginId: id, version, manifestSHA256: hex(32), archiveSHA256: digest, archiveBytes: '2048', keyId: 't6-official' },
    signature: Buffer.from(hex(32)).toString('base64'),
    manifest: { schemaVersion: 1, id, version, runtime: 'js', entry: 'main.js', hostApiVersion: '1', core: { minInclusive: '1.0.0', maxExclusive: '2.0.0' },
      requiredCapabilities: [], scopes, configSchemaVersion: 1, uiContributions: [], entitlement: { mode } },
    artifactPath: `/artifacts/${digest}`,
  };
}
const PAID = 't6s3-paid', FREE = 't6s3-free';
const PRICE = { revision: '41', amount: '9900', currency: 'CNY', durationSeconds: 30 * 86400, trialSeconds: 0 };
const paidListing = listing(PAID, 'T6 付费插件', 'paid', '1.2.0', PRICE);
const freeListing = listing(FREE, 'T6 免费插件', 'free', '0.3.0');
const PAID_SCOPES = ['ui:inject:admin', 'storefront:member:read'];
const paidEntry = entry(PAID, 'T6 付费插件', '1.2.0', 'paid', PAID_SCOPES);
const freeEntry = entry(FREE, 'T6 免费插件', '0.3.0', 'free', ['net:outbound']);
const ACCOUNT = 'T6 买家';

// 可变的模拟状态：每个场景开始前设好，路由处理器按它回应。
const market = {
  bound: true,
  signedPaid: true, // 未绑定的实例只读得到免费目录
  acquisitions: new Map(), // id → 进度视图（acquisition.go 的 acquisitionView）
  creates: [], retries: [], unknown: [], bindingOps: [],
  onCreate: null, // (body) => acquisitionCreated
  onRetry: {}, // id → (body) => 新的视图；没有就原样返回
};
let tick = now();
// 视图字段照 acquisition.go:109-131（acquisitionView）与 viewAcquisition（:543）：orderIds 至少为空数组，
// 绑定时带 bindingState 与 accountName。updatedAt 单调递增，前端靠它丢弃旧响应。
function put(fields) {
  const prev = market.acquisitions.get(fields.id), t = ++tick;
  const next = { kind: 'purchase', digest: '', approvedScopes: [], free: false, orderIds: [], createdAt: t, expiresAt: t + 3600, ...(prev || {}), ...fields, updatedAt: t };
  // 绑定状态与账户名每次按当前绑定重算（服务端 viewAcquisition 每次读 bindingStatus）。
  next.bindingState = market.bound ? 'bound' : 'unbound';
  if (market.bound) next.accountName = ACCOUNT; else delete next.accountName;
  market.acquisitions.set(next.id, next);
  return next;
}
function json(route, status, body) { return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) }); }
async function marketRoute(route) {
  const req = route.request(), u = new URL(req.url()), p = u.pathname.slice(MARKET_API.length), m = req.method();
  const body = req.postData() ? JSON.parse(req.postData()) : undefined;
  // market_http.go GetMarketConfig：{origin, source, profileId}。
  if (m === 'GET' && p === '/config') return json(route, 200, { origin: MARKET, source: 'custom', profileId: '' });
  // data_binding.go:31 bindingView；POST（账户页绑定组件切回窗口时的 sync）由 bindingOperation（data_binding.go:141）返回同一结构。
  if (p === '/binding' && (m === 'GET' || m === 'POST')) {
    if (m === 'POST') market.bindingOps.push(body?.action);
    return json(route, 200, market.bound ? { state: 'bound', origin: MARKET, instanceId: 'inst-t6s3', accountId: 'acct-t6s3', accountName: ACCOUNT, lastSync: now() }
      : { state: 'unbound', origin: MARKET, instanceId: 'inst-t6s3' });
  }
  // data_entitlements.go:181 entitlementStatus：本实例没有任何许可。
  if (m === 'GET' && p === '/entitlements') return json(route, 200, { ready: true, instanceId: 'inst-t6s3', issuer: 'market-t6s3', licenses: [], purchaseAvailable: false });
  // account_http.go host-listings / host-listing / host-facets → ListingPage、Listing、Facets。
  if (m === 'GET' && p === '/listings') return json(route, 200, { items: [paidListing, freeListing], nextCursor: '' });
  if (m === 'GET' && p.startsWith('/listings/')) {
    const id = decodeURIComponent(p.slice('/listings/'.length));
    const found = [paidListing, freeListing].find(l => l.pluginId === id);
    return found ? json(route, 200, found) : json(route, 404, { code: 404, reason: 'market.NOT_FOUND', message: 'not found' });
  }
  if (m === 'GET' && p === '/facets') return json(route, 200, { categories: [], kinds: [] });
  // market_http.go GetMarketCatalog：{catalog: marketcontract.Catalog, incompatible}。
  if (m === 'GET' && p === '/catalog')
    return json(route, 200, { catalog: { apiVersion: 'v2', origin: MARKET, revision: '7', issuedAt: now() - 60, expiresAt: now() + 3600,
      entries: market.signedPaid ? [paidEntry, freeEntry] : [freeEntry] }, incompatible: {} });
  // market_http.go registerAcquisitions：创建 → acquisitionCreated；列表 → {items}；进度、重试 → acquisitionView。
  if (p === '/acquisitions' && m === 'POST') {
    market.creates.push(body);
    return json(route, 200, market.onCreate(body));
  }
  if (p === '/acquisitions' && m === 'GET')
    return json(route, 200, { items: [...market.acquisitions.values()].sort((a, b) => b.createdAt - a.createdAt) });
  const one = /^\/acquisitions\/([^/]+)(\/retry)?$/.exec(p);
  if (one) {
    const id = decodeURIComponent(one[1]), a = market.acquisitions.get(id);
    if (one[2] && m === 'POST') market.retries.push({ id, body });
    if (!a) return json(route, 404, { code: 404, reason: 'plugin.ACQUISITION_NOT_FOUND', message: '意向不存在' });
    if (one[2] && m === 'POST') {
      const hook = market.onRetry[id];
      return json(route, 200, hook ? hook(body) : a);
    }
    if (!one[2] && m === 'GET') return json(route, 200, a);
  }
  market.unknown.push(`${m} ${u.pathname}${u.search}`);
  return json(route, 503, { code: 503, reason: 'plugin.MARKET_UNAVAILABLE', message: '模拟市场未覆盖该请求' });
}
// 结账小窗里的假市场页面：只提供一个往 opener 发消息的函数，由用例驱动。
function fakePage(route) {
  return route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8',
    body: '<!DOCTYPE html><html><head><meta charset="utf-8"><title>Fake Market</title></head><body><p id="where">FAKE_MARKET_PAGE</p>' +
      '<script>window.send = d => { window.opener.postMessage(d, "*"); return true; };</script></body></html>' });
}

(async () => {
  const rootToken = await signIn(login.username, login.password);
  for (const [username, role] of [['t6s3-operator', 'operator'], ['t6s3-support', 'support']])
    execFileSync(binary, ['admin', 'create', '--conf', path.join(fixture, 'conf'), '--username', username, '--password', login.password, '--role', role], { cwd: fixture, stdio: 'ignore' });
  const operatorToken = await signIn('t6s3-operator', login.password), supportToken = await signIn('t6s3-support', login.password);

  const browser = await chromium.launch({ headless: true, ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}) });
  const errors = [];
  async function open(token, mockMarket) {
    const context = await browser.newContext({ viewport: { width: 1360, height: 960 } });
    await context.addInitScript(t => {
      if (window !== window.top) return;
      if (location.origin === t.origin) localStorage.setItem('token', JSON.stringify(t.token));
      // 记录 window.open 调用；__blockPopups 为真时模拟浏览器拦截弹窗（返回 null）。
      const original = window.open.bind(window);
      window.__openCalls = [];
      window.open = (...args) => { window.__openCalls.push(args.map(String)); return window.__blockPopups ? null : original(...args); };
    }, { token, origin: new URL(base).origin });
    if (mockMarket) {
      await context.route(`**${MARKET_API}/**`, marketRoute);
      await context.route(`${MARKET}/**`, fakePage);
      await context.route(`${EVIL}/**`, fakePage);
    }
    const page = await context.newPage(); page.setDefaultTimeout(15000);
    page.on('pageerror', e => errors.push(`${e.message} ${e.stack || ''}`.slice(0, 600)));
    return page;
  }
  // 弹窗有进场动画：等动画结束再点，避免点击落空。
  async function press(page, target) {
    await target.waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('.n-modal, .n-dialog')].every(el => { const s = getComputedStyle(el); return s.opacity === '1' && s.transform === 'none'; }));
    await target.click();
  }
  const card = (page, title) => page.locator('.n-modal').filter({ has: page.locator('.n-card-header__main', { hasText: new RegExp(`^${title}$`) }) });
  const product = (page, name) => page.locator('.catalog-product').filter({ has: page.locator('h2', { hasText: new RegExp(`^${name}$`) }) });
  // 进度对话框里的步骤：[{title, status}]，status 取 NStep 的 n-step--<status>-status 类。
  async function steps(dialog) {
    return dialog.locator('.n-step').evaluateAll(els => els.map(el => ({
      title: el.querySelector('.n-step-content-header__title').textContent.trim(),
      status: (/n-step--(\w+)-status/.exec(el.className) || [])[1],
    })));
  }
  async function waitSteps(page, dialog, expected) {
    let last;
    for (let i = 0; i < 100; i++) {
      last = await steps(dialog);
      if (JSON.stringify(last) === JSON.stringify(expected)) return;
      // 触发一次“切回窗口”查询，不等 5 秒轮询。
      await page.evaluate(() => window.dispatchEvent(new Event('focus')));
      await page.waitForTimeout(100);
    }
    assert.deepEqual(last, expected);
  }
  const retriesFor = id => market.retries.filter(r => r.id === id);
  async function openProduct(page, name) {
    await press(page, product(page, name).getByRole('button', { name: /查看详情与版本/ }));
    const detail = card(page, name);
    await detail.waitFor();
    return detail;
  }
  async function gotoMarket(page) {
    await page.goto(base + ADMIN + '/plugin?tab=market');
    await product(page, 'T6 付费插件').waitFor();
    await page.waitForLoadState('networkidle');
  }
  async function popupAt(page, popupPromise, url) {
    const popup = await popupPromise;
    await popup.waitForURL(u => u.href === url);
    await popup.locator('#where').waitFor();
    return popup;
  }

  const page = await open(rootToken, true);
  try {
    // ---------- 1. 付费插件：卡片价格与本实例状态；确认对话框；勾选前不可继续；请求体与目录条目一致 ----------
    await gotoMarket(page);
    const paidCard = product(page, 'T6 付费插件');
    assert.equal((await paidCard.locator('.product-price').innerText()).trim(), '99.00 CNY');
    assert.match(await paidCard.locator('.product-publisher').first().innerText(), /30 天/);
    assert.match(await paidCard.locator('.product-state').innerText(), /未购/);
    await paidCard.locator('[data-scope="ui:inject:admin"]').waitFor();
    assert.equal(await page.locator('[role="tab"]', { hasText: '插件市场' }).count(), 1, '超管看得到“插件市场”标签');

    const ACQ1 = `acq-${hex(6)}`, NONCE1 = hex(16), CHECKOUT1 = `${MARKET}/checkout/${ACQ1}#pair=T6PAIR`;
    market.onCreate = body => ({ acquisition: put({ id: ACQ1, pluginId: body.pluginId, version: body.version, digest: body.digest, approvedScopes: body.approvedScopes,
      priceRevision: body.priceRevision, phase: 'awaiting_payment' }), checkoutUrl: CHECKOUT1, nonce: NONCE1 });
    let detail = await openProduct(page, 'T6 付费插件');
    await press(page, detail.getByRole('button', { name: '购买', exact: true }));
    const dialog = card(page, 'T6 付费插件 · 购买');
    await dialog.locator('.purchase-facts').first().waitFor();
    const facts = await dialog.locator('.purchase-facts dd').allInnerTexts();
    assert.deepEqual(facts.map(s => s.replace(/\s+/g, ' ').trim()), ['v1.2.0', '99.00 CNY · 30 天']);
    assert.equal(await dialog.locator('.digest').innerText(), `SHA-256: ${paidEntry.descriptor.archiveSHA256}`);
    assert.deepEqual(await dialog.locator('.scope-list code').allInnerTexts(), PAID_SCOPES);
    await dialog.locator('[data-scope="ui:inject:admin"]', { hasText: '该插件将直接在后台页面中运行' }).waitFor();
    await dialog.locator('[data-scope="storefront:member:read"]', { hasText: '会员的 ID 与昵称' }).waitFor();
    const cont = dialog.getByRole('button', { name: '继续', exact: true });
    assert.equal(await cont.isDisabled(), true, '未勾选授予权限时“继续”不可用');
    await dialog.getByText('我已了解并授予以上权限', { exact: true }).click();
    assert.equal(await cont.isDisabled(), false, '勾选后“继续”可用');
    const popup1Promise = page.waitForEvent('popup');
    await cont.click();
    const popup1 = await popupAt(page, popup1Promise, CHECKOUT1);
    assert.equal(market.creates.length, 1);
    assert.deepEqual(market.creates[0], { pluginId: PAID, version: '1.2.0', digest: paidEntry.descriptor.archiveSHA256, approvedScopes: PAID_SCOPES,
      priceRevision: PRICE.revision, returnOrigin: base, kind: 'purchase' });
    pass('付费插件：卡片显示价格、周期、本实例“未购”与风险提示；确认对话框显示锁定版本、价格、摘要、权限与风险提示；未勾选不可继续；请求体与目录条目一致',
      JSON.stringify({ ...market.creates[0], digest: market.creates[0].digest.slice(0, 12) + '…' }));

    // ---------- 2. 结账小窗：打开地址与窗口名 ----------
    const calls = await page.evaluate(() => window.__openCalls);
    assert.equal(calls.length, 1);
    assert.deepEqual(calls[0].slice(0, 2), ['about:blank', 'zcard-market-checkout'], '点击回调里同步先开空白小窗');
    assert.match(calls[0][2], /^popup,width=480,height=760/);
    assert.equal(popup1.url(), CHECKOUT1, '小窗导航到创建响应里的结账地址');
    assert.equal(await popup1.evaluate(() => window.name), 'zcard-market-checkout');
    assert.equal(await popup1.evaluate(() => !!window.opener), true, '结账小窗保留 opener');
    pass('结账小窗：先开空白窗（窗口名 zcard-market-checkout、popup 特性），再导航到结账地址', CHECKOUT1.replace(/#.*/, '#…'));

    // ---------- 3（前半）. 进度：等待付款，显示绑定账户 ----------
    const progress = card(page, '购买与安装进度');
    await progress.waitFor();
    await progress.getByText(`已绑定到账户 ${ACCOUNT}`, { exact: true }).waitFor();
    await waitSteps(page, progress, [{ title: '等待付款', status: 'process' }, { title: '已付款，正在同步授权', status: 'wait' },
      { title: '正在下载安装', status: 'wait' }, { title: '已启用', status: 'wait' }]);

    // ---------- 4. 伪造消息：错误来源 / nonce / type / 发送窗口都不触发 retry；真实信号触发一次 ----------
    const good = { type: 'zcard-market-checkout', nonce: NONCE1, orderId: 'MO-T6S3-1' };
    assert.equal(await popup1.evaluate(d => window.send(d), { ...good, nonce: hex(16) }), true);
    await popup1.evaluate(d => window.send(d), { ...good, type: 'zcard-market-checkout-x' });
    await popup1.evaluate(d => window.send(d), { ...good, nonce: undefined });
    await popup1.evaluate(() => window.send('zcard-market-checkout'));
    await page.evaluate(d => window.postMessage(d, '*'), good); // 来源与发送窗口都不是小窗
    // 小窗跳到别的来源（同一个窗口、opener 仍在）后发出形状完全正确的消息：来源不对，忽略。
    await popup1.evaluate(u => { location.href = u; }, `${EVIL}/forge`);
    await popup1.waitForURL(`${EVIL}/forge`);
    await popup1.locator('#where').waitFor();
    assert.equal(await popup1.evaluate(() => !!window.opener), true);
    await popup1.evaluate(d => window.send(d), good);
    await page.waitForTimeout(1500);
    assert.deepEqual(retriesFor(ACQ1).filter(r => !r.body?.popupClosed), [], '伪造消息不得触发 retry');
    // 正向对照：回到市场来源，发真实形状的消息。
    market.onRetry[ACQ1] = () => put({ id: ACQ1, orderIds: ['MO-T6S3-1'] });
    await popup1.evaluate(u => { location.href = u; }, `${MARKET}/checkout/${ACQ1}/done`);
    await popup1.waitForURL(`${MARKET}/checkout/${ACQ1}/done`);
    await popup1.locator('#where').waitFor();
    await popup1.evaluate(d => window.send(d), good);
    for (let i = 0; i < 50 && !retriesFor(ACQ1).some(r => !r.body?.popupClosed); i++) await page.waitForTimeout(100);
    await page.waitForTimeout(800);
    const signalRetries = retriesFor(ACQ1).filter(r => !r.body?.popupClosed);
    assert.deepEqual(signalRetries.map(r => r.body), [{ orderId: 'MO-T6S3-1' }], '真实信号恰好触发一次 retry（带订单号）');
    pass('小窗消息：错误 nonce、错误 type、缺 nonce、非对象、非小窗发送、错误来源（evil.zcard.test）共 6 条均未触发 retry；正确来源+type+nonce 触发 1 次（带订单号）');

    // ---------- 3（后半）. 进度依次推进：已付款同步授权 → 下载安装 → 已启用 ----------
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'process' },
      { title: '正在下载安装', status: 'wait' }, { title: '已启用', status: 'wait' }]);
    await progress.getByText('订单号: MO-T6S3-1').waitFor();
    put({ id: ACQ1, phase: 'installing' });
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'finish' },
      { title: '正在下载安装', status: 'process' }, { title: '已启用', status: 'wait' }]);
    put({ id: ACQ1, phase: 'enabled' });
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'finish' },
      { title: '正在下载安装', status: 'finish' }, { title: '已启用', status: 'finish' }]);
    await progress.getByText('插件已安装并启用。', { exact: true }).waitFor();
    await progress.getByText(`已绑定到账户 ${ACCOUNT}`, { exact: true }).waitFor();
    pass('进度：等待付款 → 已付款，正在同步授权 → 正在下载安装 → 已启用，步骤状态逐步正确；显示“已绑定到账户 T6 买家”与订单号');
    await popup1.close();
    await page.keyboard.press('Escape');
    await progress.waitFor({ state: 'hidden' });

    // ---------- 2（后半）. 小窗被拦截：显示提示与“打开结账窗口”，点它打开结账地址 ----------
    market.acquisitions.clear();
    const ACQ2 = `acq-${hex(6)}`, CHECKOUT2 = `${MARKET}/checkout/${ACQ2}#pair=T6PAIR2`;
    market.onCreate = body => ({ acquisition: put({ id: ACQ2, pluginId: body.pluginId, version: body.version, digest: body.digest, approvedScopes: body.approvedScopes,
      priceRevision: body.priceRevision, phase: 'awaiting_payment' }), checkoutUrl: CHECKOUT2, nonce: hex(16) });
    await page.evaluate(() => { window.__blockPopups = true; window.__openCalls = []; });
    detail = await openProduct(page, 'T6 付费插件');
    await press(page, detail.getByRole('button', { name: '购买', exact: true }));
    await dialog.locator('.purchase-facts').first().waitFor();
    await dialog.getByText('我已了解并授予以上权限', { exact: true }).click();
    await press(page, dialog.getByRole('button', { name: '继续', exact: true }));
    await progress.waitFor();
    await progress.getByText('结账窗口没有打开（可能被浏览器拦截），请点击下面的按钮打开。', { exact: true }).waitFor();
    const reopenButton = progress.getByRole('button', { name: '打开结账窗口', exact: true });
    await reopenButton.waitFor();
    assert.equal(page.context().pages().length, 1, '被拦截时没有小窗');
    await page.evaluate(() => { window.__blockPopups = false; });
    const popup2Promise = page.waitForEvent('popup');
    await press(page, reopenButton);
    const popup2 = await popupAt(page, popup2Promise, CHECKOUT2);
    const calls2 = await page.evaluate(() => window.__openCalls);
    assert.deepEqual(calls2.map(c => c.slice(0, 2)), [['about:blank', 'zcard-market-checkout'], [CHECKOUT2, 'zcard-market-checkout']]);
    assert.equal(await popup2.evaluate(() => window.name), 'zcard-market-checkout');
    pass('结账小窗被拦截：进度里显示拦截提示与“打开结账窗口”，点击后直接以结账地址打开同名小窗');
    await popup2.close();
    await page.keyboard.press('Escape');
    await progress.waitFor({ state: 'hidden' });

    // ---------- 5. 需确认：未绑定实例的两段式（scopes_unconfirmed） ----------
    market.acquisitions.clear();
    market.bound = false; market.signedPaid = false;
    await gotoMarket(page);
    const ACQ3 = `acq-${hex(6)}`, CHECKOUT3 = `${MARKET}/checkout/${ACQ3}?bind=1#pair=T6PAIR3`;
    market.onCreate = body => ({ acquisition: put({ id: ACQ3, pluginId: body.pluginId, version: body.version, digest: '', approvedScopes: [], bindOnly: true,
      phase: 'awaiting_payment' }), checkoutUrl: CHECKOUT3, nonce: hex(16) });
    detail = await openProduct(page, 'T6 付费插件');
    await press(page, detail.getByRole('button', { name: '购买', exact: true }));
    await dialog.locator('.purchase-facts').first().waitFor();
    await dialog.getByText('第一步：在小窗内登录并绑定；绑定后会展示所需权限，确认后再付款。', { exact: true }).waitFor();
    assert.deepEqual((await dialog.locator('.purchase-facts dd').allInnerTexts()).map(s => s.replace(/\s+/g, ' ').trim()), ['v1.2.0', '99.00 CNY · 30 天']);
    assert.equal(await dialog.locator('.n-checkbox').count(), 0, '仅绑定不授予权限，不需要勾选');
    assert.equal(await dialog.locator('.scope-list').count(), 0, '未绑定时没有已验签条目，不显示权限');
    const bindButton = dialog.getByRole('button', { name: '登录并绑定', exact: true });
    assert.equal(await bindButton.isDisabled(), false);
    const creates3 = market.creates.length;
    const popup3Promise = page.waitForEvent('popup');
    await bindButton.click();
    const popup3 = await popupAt(page, popup3Promise, CHECKOUT3);
    assert.deepEqual(market.creates[creates3], { pluginId: PAID, version: '1.2.0', digest: '', approvedScopes: [], returnOrigin: base, kind: 'purchase' },
      '仅绑定意向不带摘要、权限与价格修订');
    await progress.waitFor();
    await waitSteps(page, progress, [{ title: '在小窗内登录并绑定', status: 'process' }, { title: '确认权限后付款', status: 'wait' }]);
    // 小窗里完成绑定：此后已验签目录能读到付费条目，服务端停在 scopes_unconfirmed 并给出该版本真实权限。
    market.bound = true; market.signedPaid = true;
    put({ id: ACQ3, phase: 'needs_confirmation', reason: 'scopes_unconfirmed', requiredScopes: PAID_SCOPES });
    await popup3.close(); // 小窗关闭后宿主立即核对一次（popupClosed）
    await waitSteps(page, progress, [{ title: '在小窗内登录并绑定', status: 'finish' }, { title: '确认权限后付款', status: 'wait' }]);
    for (let i = 0; i < 50 && !retriesFor(ACQ3).some(r => r.body?.popupClosed === true); i++) await page.waitForTimeout(100);
    assert.deepEqual(retriesFor(ACQ3).map(r => r.body), [{ popupClosed: true }], '小窗关闭后核对一次（popupClosed），不当作重试');
    const confirmAlert = progress.locator('.n-alert', { hasText: '绑定已完成' });
    await confirmAlert.getByText('绑定已完成。请核对该版本所需权限，确认后会打开付款窗口；付款前不会安装或启用。', { exact: true }).waitFor();
    assert.deepEqual(await confirmAlert.locator('.scope-list code').allInnerTexts(), PAID_SCOPES);
    await confirmAlert.locator('[data-scope="ui:inject:admin"]').waitFor();
    await progress.getByText(`已绑定到账户 ${ACCOUNT}`, { exact: true }).waitFor();
    await press(page, confirmAlert.getByRole('button', { name: '确认权限并付款', exact: true }));
    await dialog.locator('.purchase-facts').first().waitFor();
    assert.deepEqual(await dialog.locator('.scope-list code').allInnerTexts(), PAID_SCOPES, '重新确认时展示该版本真实权限');
    const cont3 = dialog.getByRole('button', { name: '继续', exact: true });
    assert.equal(await cont3.isDisabled(), true, '重新确认要求再次勾选');
    await dialog.getByText('我已了解并授予以上权限', { exact: true }).click();
    const ACQ4 = `acq-${hex(6)}`, CHECKOUT4 = `${MARKET}/checkout/${ACQ4}#pair=T6PAIR4`;
    market.onCreate = body => ({ acquisition: put({ id: ACQ4, pluginId: body.pluginId, version: body.version, digest: body.digest, approvedScopes: body.approvedScopes,
      priceRevision: body.priceRevision, phase: 'awaiting_payment' }), checkoutUrl: CHECKOUT4, nonce: hex(16) });
    const popup4Promise = page.waitForEvent('popup');
    await cont3.click();
    const popup4 = await popupAt(page, popup4Promise, CHECKOUT4);
    assert.deepEqual(market.creates.at(-1), { pluginId: PAID, version: '1.2.0', digest: paidEntry.descriptor.archiveSHA256, approvedScopes: PAID_SCOPES,
      priceRevision: PRICE.revision, returnOrigin: base, kind: 'purchase' }, '确认后另建带摘要、权限与价格修订的意向');
    await popup4.close();
    await page.keyboard.press('Escape');
    await progress.waitFor({ state: 'hidden' });
    pass('需确认（两段式 scopes_unconfirmed）：未绑定时“登录并绑定”不需勾选、请求不带摘要与权限；绑定后显示原因、该版本权限与“确认权限并付款”；重新确认对话框展示真实权限并要求再次勾选，另建带摘要的付款意向');

    // ---------- 5（续）. 需确认：权限变化（scopes_changed）显示原因与“重新确认” ----------
    market.acquisitions.clear();
    const ACQ5 = `acq-${hex(6)}`;
    put({ id: ACQ5, pluginId: PAID, version: '1.2.0', digest: paidEntry.descriptor.archiveSHA256, approvedScopes: ['storefront:member:read'],
      priceRevision: PRICE.revision, phase: 'needs_confirmation', reason: 'scopes_changed', orderIds: ['MO-T6S3-5'] });
    await gotoMarket(page);
    const listRow = page.locator('.market-acquisitions li', { hasText: '待确认' });
    await press(page, listRow.getByRole('button', { name: '查看进度', exact: true }));
    await progress.waitFor();
    const changed = progress.locator('.n-alert', { hasText: '该版本的权限与购买前批准的不一致。' });
    await changed.waitFor();
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'finish' },
      { title: '正在下载安装', status: 'wait' }, { title: '已启用', status: 'wait' }]);
    await press(page, changed.getByRole('button', { name: '重新确认', exact: true }));
    await dialog.locator('.purchase-facts').first().waitFor();
    assert.deepEqual(await dialog.locator('.scope-list code').allInnerTexts(), PAID_SCOPES, '重新确认展示目录里该版本的真实权限');
    assert.equal(await dialog.getByRole('button', { name: '继续', exact: true }).isDisabled(), true, '需再次勾选');
    await press(page, dialog.getByRole('button', { name: '取消', exact: true }));
    await dialog.waitFor({ state: 'hidden' });
    pass('需确认（scopes_changed）：显示原因与“重新确认”，点击后对话框展示该版本真实权限并要求再次勾选');

    // ---------- 6. 免费插件：确认后不开结账小窗，直接进入安装进度 ----------
    market.acquisitions.clear();
    const ACQ6 = `acq-${hex(6)}`;
    market.onCreate = body => ({ acquisition: put({ id: ACQ6, pluginId: body.pluginId, version: body.version, digest: body.digest, approvedScopes: body.approvedScopes,
      free: true, phase: 'installing' }) });
    await page.evaluate(() => { window.__openCalls = []; });
    detail = await openProduct(page, 'T6 免费插件');
    await press(page, detail.getByRole('button', { name: '安装并启用', exact: true }));
    const freeDialog = card(page, 'T6 免费插件 · 购买');
    await freeDialog.locator('.purchase-facts').first().waitFor();
    assert.deepEqual((await freeDialog.locator('.purchase-facts dd').allInnerTexts()).map(s => s.trim()), ['v0.3.0', '免费']);
    await freeDialog.getByText('确认后将自动安装并启用。', { exact: true }).waitFor();
    assert.deepEqual(await freeDialog.locator('.scope-list code').allInnerTexts(), ['net:outbound']);
    const freeCont = freeDialog.getByRole('button', { name: '继续', exact: true });
    assert.equal(await freeCont.isDisabled(), true);
    await freeDialog.getByText('我已了解并授予以上权限', { exact: true }).click();
    const pagesBefore = page.context().pages().length;
    await freeCont.click();
    await progress.waitFor();
    await waitSteps(page, progress, [{ title: '正在下载安装', status: 'process' }, { title: '已启用', status: 'wait' }]);
    assert.deepEqual(market.creates.at(-1), { pluginId: FREE, version: '0.3.0', digest: freeEntry.descriptor.archiveSHA256, approvedScopes: ['net:outbound'],
      returnOrigin: base, kind: 'purchase' }, '免费意向不带价格修订');
    assert.deepEqual(await page.evaluate(() => window.__openCalls), [], '免费插件不调用 window.open');
    assert.equal(page.context().pages().length, pagesBefore, '没有结账小窗');
    assert.equal(await progress.getByRole('button', { name: '打开结账窗口' }).count(), 0);
    put({ id: ACQ6, phase: 'enabled' });
    await waitSteps(page, progress, [{ title: '正在下载安装', status: 'finish' }, { title: '已启用', status: 'finish' }]);
    await progress.getByText('插件已安装并启用。', { exact: true }).waitFor();
    pass('免费插件：确认后不开结账小窗（window.open 0 次），直接进入“正在下载安装 → 已启用”');
    await page.keyboard.press('Escape');
    await progress.waitFor({ state: 'hidden' });

    // ---------- 8. 失败与重试 ----------
    market.acquisitions.clear();
    const ACQ7 = `acq-${hex(6)}`;
    put({ id: ACQ7, pluginId: PAID, version: '1.2.0', digest: paidEntry.descriptor.archiveSHA256, approvedScopes: PAID_SCOPES,
      priceRevision: PRICE.revision, phase: 'failed', reason: 'download_failed', orderIds: ['MO-T6S3-7'] });
    market.onRetry[ACQ7] = () => put({ id: ACQ7, phase: 'installing', reason: undefined });
    await gotoMarket(page);
    await press(page, page.locator('.market-acquisitions li', { hasText: '失败' }).getByRole('button', { name: '查看进度', exact: true }));
    await progress.waitFor();
    const failedAlert = progress.locator('.n-alert', { hasText: '市场拒绝下载或安装包校验失败' });
    await failedAlert.waitFor();
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'finish' },
      { title: '正在下载安装', status: 'error' }, { title: '已启用', status: 'wait' }]);
    assert.deepEqual(retriesFor(ACQ7), []);
    await press(page, failedAlert.getByRole('button', { name: '重试', exact: true }));
    for (let i = 0; i < 50 && !retriesFor(ACQ7).length; i++) await page.waitForTimeout(100);
    assert.deepEqual(retriesFor(ACQ7).map(r => r.body), [{}], '点“重试”发出一次 retry（不带订单号）');
    await waitSteps(page, progress, [{ title: '等待付款', status: 'finish' }, { title: '已付款，正在同步授权', status: 'finish' },
      { title: '正在下载安装', status: 'process' }, { title: '已启用', status: 'wait' }]);
    await failedAlert.waitFor({ state: 'hidden' });
    pass('失败与重试：显示失败原因与“重试”，点击发出 retry 请求，进度回到“正在下载安装”');
    await page.keyboard.press('Escape');

    assert.deepEqual(market.unknown, [], '所有市场请求都在模拟覆盖范围内');

    // ---------- 7. 运营、客服：直接打开 ?tab=market 也没有市场标签与购买按钮；真实接口 403 ----------
    for (const [who, token] of [['运营', operatorToken], ['客服', supportToken]]) {
      const p = await open(token, false);
      const marketRequests = [];
      p.on('request', r => { if (new URL(r.url()).pathname.startsWith(MARKET_API)) marketRequests.push(r.url()); });
      await p.goto(base + ADMIN + '/plugin?tab=market');
      await p.locator('#plugin-tab-installed').waitFor();
      await p.waitForLoadState('networkidle');
      await p.waitForTimeout(500);
      assert.equal(await p.locator('[role="tab"]', { hasText: '插件市场' }).count(), 0, `${who}：“插件市场”标签头为 0`);
      assert.equal(await p.locator('#plugin-tab-market').count(), 0);
      assert.equal(await p.locator('.market-catalog').count(), 0);
      assert.equal(await p.getByRole('button', { name: '购买', exact: true }).count(), 0, `${who}：没有购买按钮`);
      assert.equal(await p.locator('#plugin-tab-installed').getAttribute('aria-selected'), 'true', `${who}：落到“已安装”`);
      assert.deepEqual(marketRequests, [], `${who}：页面不请求市场接口`);
      await p.context().close();
      const list = await http(MARKET_API + '/acquisitions', { token });
      assert.equal(list.status, 403, `${who}：意向列表 ${list.text}`);
      assert.equal(list.body?.reason, 'authz.PERMISSION_DENIED', `${who}：意向列表原因码 ${list.text}`);
      const create = await http(MARKET_API + '/acquisitions', { method: 'POST', token, body: { pluginId: PAID, version: '1.2.0', digest: '', approvedScopes: [], returnOrigin: base, kind: 'purchase' } });
      assert.equal(create.status, 403, `${who}：创建意向 ${create.text}`);
      assert.equal(create.body?.reason, 'authz.PERMISSION_DENIED', `${who}：创建意向原因码 ${create.text}`);
      pass(`${who}：直接打开 ?tab=market 仍无“插件市场”标签头（0 个）、无购买按钮、不请求市场接口；真实实例意向列表与创建接口均 403（${list.body?.reason}）`);
    }
    const rootList = await http(MARKET_API + '/acquisitions', { token: rootToken });
    assert.equal(rootList.status, 200, `超管对照：${rootList.text}`);
    assert.deepEqual(rootList.body, { items: [] });
    pass('对照：超管请求真实实例的意向列表 200（items 为空）');

    assert.deepEqual(errors, []);
    pass('无页面脚本错误');
  } catch (e) {
    await page.screenshot({ path: path.join(output, 'failure.png'), fullPage: true }).catch(() => {});
    console.error('模拟市场状态：', JSON.stringify({ creates: market.creates.length, retries: market.retries, unknown: market.unknown, bindingOps: market.bindingOps }));
    throw e;
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exit(1); });
