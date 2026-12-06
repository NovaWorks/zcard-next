// 插件沙箱页面、通道、注入与前台加载脚本的浏览器验收。只对 scripts/run_plugin_sandbox.py 生成的本机隔离夹具运行。
// 环境变量：ZCARD_TEST_BASE_URL、ZCARD_TEST_FIXTURE、ZCARD_TEST_STOREFRONT（嵌入的前台产物目录），PLAYWRIGHT_MODULE、CHROME_PATH。
const fs = require('node:fs'), path = require('node:path'), assert = require('node:assert/strict'), crypto = require('node:crypto');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base = process.env.ZCARD_TEST_BASE_URL, fixture = process.env.ZCARD_TEST_FIXTURE, storefront = process.env.ZCARD_TEST_STOREFRONT;
if (!base || !['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) throw Error('只允许本机隔离夹具');
if (!fixture || !fs.existsSync(path.join(fixture, 'official.pem')) || !storefront) throw Error('需要 run_plugin_sandbox.py 生成的夹具');
const output = path.join(fixture, 'browser'); fs.mkdirSync(output, { recursive: true });
const TAG = '<script src="/plugin-ui/loader.js" defer></script>';
const BOT = 'Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)';
const login = JSON.parse(fs.readFileSync(path.join(fixture, 'login.json')));
const pass = (...m) => console.log('PASS', ...m);

async function http(url, { method = 'GET', body, headers = {}, raw = false } = {}) {
  const r = await fetch(base + url, { method, headers: { ...(body !== undefined && !(body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}), ...headers }, body: body === undefined || body instanceof FormData ? body : JSON.stringify(body) });
  const text = await r.text();
  if (raw) return { status: r.status, text, headers: r.headers };
  let json = null; try { json = JSON.parse(text); } catch { /* 非 JSON */ }
  return { status: r.status, body: json, text, headers: r.headers };
}
const count = (s, sub) => s.split(sub).length - 1;
// 去掉服务端注入的部分（主题运行时 JSON、运行时样式、插件加载脚本）后应与构建产物逐字节一致。
function stripInjected(html) {
  return html.replace(TAG, '').replace(/<script type="application\/json" id="zcard-theme-runtime">[\s\S]*?<\/script>/, '').replace(/<style id="zcard-theme-style">[\s\S]*?<\/style>/, '');
}

(async () => {
  const auth = await http('/api/v1/admin/auth/login', { method: 'POST', body: login }); assert.equal(auth.status, 200, auth.text);
  const adminToken = auth.body.token || auth.body.access_token;
  const admin = async (url, body, method = body === undefined ? 'GET' : 'POST') => {
    const r = await http('/api/v1/admin' + url, { method, body, headers: { Authorization: `Bearer ${adminToken}` } });
    assert.equal(r.status, 200, `${method} ${url}: ${r.text}`); return r.body;
  };
  const desc = dir => JSON.parse(fs.readFileSync(path.join(fixture, dir, 'descriptor.json')));
  const manifestOf = dir => JSON.parse(fs.readFileSync(path.join('scripts/fixtures/plugin-sandbox', dir, 'manifest.json')));
  async function settle(id) {
    for (let i = 0; i < 100; i++) {
      const s = await admin(`/plugins/${id}`);
      if (s.observed_generation === s.desired_generation && !s.reconciliation_pending) return s;
      await new Promise(r => setTimeout(r, 100));
    }
    throw Error(`${id} 未收敛`);
  }
  async function importPlugin(dir, id, { expectError } = {}) {
    const d = desc(dir), form = new FormData();
    form.append('command', JSON.stringify({ plugin_id: id, operation_id: crypto.randomUUID(), action: 'import', target_digest: d.archiveSHA256, expected_generation: '0', approved_scopes: manifestOf(dir.replace(/^pkg-|-local$/g, '')).scopes }));
    form.append('descriptor', new Blob([fs.readFileSync(path.join(fixture, dir, 'descriptor.json'))]), 'descriptor.json');
    form.append('signature', new Blob([fs.readFileSync(path.join(fixture, dir, 'signature.ed25519'))]), 'signature.ed25519');
    form.append('archive', new Blob([fs.readFileSync(path.join(fixture, dir, 'plugin.zplug'))]), 'plugin.zplug');
    const r = await http('/api/v1/admin/plugins/import', { method: 'POST', body: form, headers: { Authorization: `Bearer ${adminToken}` } });
    if (expectError) { assert.notEqual(r.status, 200, r.text); assert.match(r.text, expectError); return r; }
    assert.equal(r.status, 200, r.text);
    return settle(id);
  }
  async function operate(id, action, dir) {
    const s = await admin(`/plugins/${id}`);
    // 停用不带目标摘要与权限确认；启用要对这个摘要逐项确认清单权限。
    const command = action === 'disable' ? {} : { target_digest: desc(dir).archiveSHA256, approved_scopes: manifestOf(dir.replace(/^pkg-/, '')).scopes };
    await admin(`/plugins/${id}/operations`, { operation_id: crypto.randomUUID(), action, expected_generation: s.desired_generation, ...command });
    return settle(id);
  }

  // 夹具数据：两个商品、一个会员。
  const stamp = Date.now();
  const category = await admin('/categories', { name: `T6分类${stamp}` });
  const products = [];
  for (const n of ['A', 'B']) products.push(await admin('/products', { name: `T6商品${n}${stamp}`, category_id: category.id, price_cents: 1000, stock_type: 'url', direct_content: 'https://example.com/t6', stock_visible: true, status: 1 }));
  const user = await admin('/users', { username: `t6member${stamp}`, password: login.password });
  const memberLogin = await http('/api/v1/storefront/user/login', { method: 'POST', body: { username: user.username, password: login.password } });
  assert.equal(memberLogin.status, 200, memberLogin.text);
  const memberToken = memberLogin.body.access_token;

  const browser = await chromium.launch({ headless: true, ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}) });
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const page = await context.newPage(); page.setDefaultTimeout(15000);
  const errors = [], requests = [], consoleCSP = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('request', r => requests.push({ url: new URL(r.url()), method: r.method(), headers: r.headers() }));
  page.on('console', m => { if (/Content Security Policy|frame-ancestors/i.test(m.text())) consoleCSP.push(m.text()); });
  const pluginRequests = () => requests.filter(r => r.url.origin === base && (r.url.pathname.startsWith('/plugin-ui') || r.url.pathname.startsWith('/api/v1/plugins'))).map(r => r.url.pathname);
  const dock = page.locator('#zcard-plugin-ui');
  const sandboxButton = page.locator('#zcard-plugin-ui button.btn[data-plugin="t6-sandbox"]');
  const panel = page.locator('#zcard-plugin-ui .panel[data-plugin="t6-sandbox"]');
  async function load(url) {
    requests.length = 0;
    const manifest = page.waitForResponse(r => new URL(r.url()).pathname === '/api/v1/plugins/ui');
    await page.goto(base + url);
    const res = await manifest;
    await page.waitForLoadState('networkidle');
    return res.json();
  }

  try {
    // ---------- Review Focus 4：没有任何界面插件时，页面与基线一致（只多一个加载脚本标签），网络上只有清单请求 ----------
    for (const [url, file] of [['/', 'index.html'], ['/login', 'login.html'], [`/product/${products[0].id}`, 'index.html']]) {
      const r = await http(url, { raw: true });
      assert.equal(r.status, 200);
      assert.equal(count(r.text, TAG), 1, `${url} 加载脚本标签数`);
      assert.equal(r.text.indexOf(TAG) + TAG.length, r.text.indexOf('</head>'), `${url} 标签应紧挨 </head>`);
      assert.equal(stripInjected(r.text), fs.readFileSync(path.join(storefront, file), 'utf8'), `${url} 与构建产物不一致`);
    }
    const login300 = await http('/login', { raw: true });
    assert.equal(login300.headers.get('cache-control'), login300.text.includes('zcard-theme-runtime') ? 'no-store' : 'public, max-age=300');
    pass('无插件：/、/login（SSG）、商品页 HTML = 构建产物 + 一个加载脚本标签（位于 </head> 前）');
    let list = await load('/');
    assert.deepEqual(list, { plugins: [] });
    assert.deepEqual(pluginRequests().sort(), ['/api/v1/plugins/ui', '/plugin-ui/loader.js']);
    assert.equal(await dock.count(), 0);
    assert.equal(await page.evaluate(() => localStorage.getItem('zcard_plugin_visitor')), null);
    const loaderRes = await http('/plugin-ui/loader.js', { raw: true });
    assert.equal(loaderRes.headers.get('cache-control'), 'public, max-age=300');
    pass('无插件：网络上只有 loader.js 与清单请求，页面无任何插件元素，不签发访客标识；loader.js', loaderRes.text.length, '字节');

    // ---------- 安装：官方签名的注入包可装，本地钥匙签的注入包被拒 ----------
    await importPlugin('pkg-inject-local', 't6-inject', { expectError: /官方签名|official/ });
    pass('本地钥匙签的注入包安装被拒（需要官方签名）');
    for (const [dir, id] of [['pkg-sandbox', 't6-sandbox'], ['pkg-inject', 't6-inject'], ['pkg-inject-bad', 't6-inject-bad']]) {
      await importPlugin(dir, id);
      const s = await operate(id, 'enable', dir);
      assert.equal(s.desired_enabled, true);
    }
    list = (await http('/api/v1/plugins/ui')).body;
    const sandbox = list.plugins.find(p => p.plugin_id === 't6-sandbox');
    assert.deepEqual(sandbox.pages.map(p => [p.id, p.bridge]), [['chat', ['echo']]]);
    assert.equal(list.plugins.find(p => p.plugin_id === 't6-inject').inject.length, 1);
    pass('三个插件已启用；前台清单', JSON.stringify(list.plugins.map(p => [p.plugin_id, p.pages.length, p.inject.length])));

    // ---------- 悬浮按钮、沙箱 iframe 与逃逸 ----------
    await load('/');
    await sandboxButton.waitFor();
    assert.equal(page.frames().length, 1, '未打开前不加载插件页面');
    assert.ok(!pluginRequests().includes('/api/v1/plugins/visitor'), '未打开前不签发访客标识');
    await sandboxButton.click();
    await panel.waitFor();
    const iframe = panel.locator('iframe');
    assert.equal(await iframe.getAttribute('sandbox'), 'allow-scripts allow-forms');
    let frame;
    for (let i = 0; i < 100 && !frame; i++) { frame = page.frames().find(f => f.url().includes('/plugin-ui/t6-sandbox/')); if (!frame) await page.waitForTimeout(50); }
    assert.ok(frame, '插件页面未加载（frame-ancestors？）');
    await frame.waitForSelector('body[data-done="1"]');
    const escape = JSON.parse(await frame.locator('#results').textContent());
    for (const k of ['parentDocument', 'parentCookie', 'parentLocalStorage', 'cookie', 'localStorage', 'sessionStorage', 'topLocationRead']) assert.match(escape[k], /^blocked:/, `${k}: ${escape[k]}`);
    assert.match(escape.fetch, /^blocked:/); assert.match(escape.fetchRoute, /^blocked:/);
    assert.ok(escape.violations.includes('connect-src'), JSON.stringify(escape.violations));
    assert.equal(new URL(page.url()).search, '', `顶层页面被导航: ${page.url()}`);
    assert.deepEqual(consoleCSP.filter(t => /frame-ancestors/.test(t)), []);
    pass('Review Focus 1 逃逸全部失败：', JSON.stringify(escape));

    const call = (method, params, override) => frame.evaluate(([m, p, o]) => window.t6.request(m, p, o), [method, params, override]);
    const routeHits = () => requests.filter(r => r.url.pathname.startsWith('/api/v1/plugins/t6-sandbox/routes/'));
    let r = await call('call', { route: 'echo', body: { text: '你好' } });
    assert.equal(r.ok, true, JSON.stringify(r));
    assert.deepEqual(r.result.echo, { text: '你好' }); assert.equal(r.result.kind, 'visitor'); assert.equal(r.result.method, 'POST');
    for (const h of ['authorization', 'cookie', 'x-zcard-visitor']) assert.ok(!r.result.headers.includes(h), h);
    r = await call('call', { route: 'echo', method: 'GET', query: { a: '1' } });
    assert.equal(r.ok, true); assert.equal(r.result.method, 'GET'); assert.deepEqual(r.result.query, { a: '1' });
    pass('通道 call 往返（POST 与 GET），访客身份，凭据头不进插件脚本');
    const before = routeHits().length;
    for (const route of ['nope', 'status', 'adminping']) {
      r = await call('call', { route });
      assert.equal(r.ok, false); assert.equal(r.error.code, 'bridge.ROUTE_NOT_ALLOWED', route);
    }
    assert.equal(routeHits().length, before, '被拒的接口不应发出请求');
    for (const [m, p, o, code] of [['evil', {}, undefined, 'bridge.UNKNOWN_METHOD'], ['setBadge', { count: -1 }, undefined, 'bridge.BAD_REQUEST'], ['call', { route: 'echo' }, { v: 2 }, 'bridge.UNSUPPORTED_VERSION'], ['call', { route: 'echo', method: 'PUT' }, undefined, 'bridge.BAD_REQUEST']]) {
      r = await call(m, p, o); assert.equal(r.ok, false); assert.equal(r.error.code, code);
    }
    pass('未声明接口、前台普通接口、后台页面接口经通道一律 bridge.ROUTE_NOT_ALLOWED 且不发请求；坏参数、未知方法、版本不符被拒');
    // 宿主页面伪造的消息（来源不是插件 iframe）一律忽略。
    await page.evaluate(() => window.postMessage({ proto: 'zcard-bridge', v: 1, kind: 'request', id: 'forged', method: 'call', params: { route: 'echo', body: 1 } }, '*'));
    await page.waitForTimeout(300);
    assert.equal(routeHits().length, before, '伪造消息被代发');
    // 绕过通道直接请求：前台身份调后台页面的 bridge 接口 403，未声明 404（Node 侧与浏览器同源页面各一次）。
    const visitor = (await http('/api/v1/plugins/visitor', { method: 'POST' })).body.visitor_token;
    for (const [route, status, reason] of [['adminping', 403, 'plugin.ROUTE_FORBIDDEN'], ['nope', 404, 'plugin.ROUTE_NOT_FOUND']]) {
      const d = await http(`/api/v1/plugins/t6-sandbox/routes/${route}`, { method: 'POST', body: null, headers: { 'X-Zcard-Visitor': visitor, Authorization: `Bearer ${memberToken}` } });
      assert.equal(d.status, status, d.text); assert.equal(d.body.reason, reason);
      const inPage = await page.evaluate(async ([route]) => {
        const v = JSON.parse(localStorage.getItem('zcard_plugin_visitor'));
        const res = await fetch(`/api/v1/plugins/t6-sandbox/routes/${route}`, { method: 'POST', body: 'null', headers: { 'X-Zcard-Visitor': v.token } });
        return [res.status, (await res.json()).reason];
      }, [route]);
      assert.deepEqual(inPage, [status, reason]);
    }
    pass('直接请求：前台身份调后台页面接口 403 ROUTE_FORBIDDEN，未声明接口 404；伪造的宿主消息被忽略');

    const ctx = (await call('context', {})).result;
    const storedVisitor = await page.evaluate(() => JSON.parse(localStorage.getItem('zcard_plugin_visitor')));
    assert.equal(ctx.surface, 'storefront'); assert.equal(ctx.pluginId, 't6-sandbox'); assert.equal(ctx.pageId, 'chat');
    assert.match(ctx.visitorId, /^[0-9a-f]{32}$/); assert.equal(ctx.visitorId, storedVisitor.id); assert.ok(ctx.locale);
    const badge = page.locator('#zcard-plugin-ui button.btn[data-plugin="t6-sandbox"] .badge');
    assert.equal((await call('setBadge', { count: 3 })).ok, true); assert.equal(await badge.textContent(), '3'); assert.ok(await badge.isVisible());
    await call('setBadge', { count: 150 }); assert.equal(await badge.textContent(), '99+');
    await call('setBadge', { count: 0 }); assert.ok(await badge.isHidden());
    r = await call('resize', { width: 500, height: 300 });
    assert.deepEqual(r.result, { width: 500, height: 300 });
    assert.deepEqual(await panel.evaluate(el => [el.style.width, el.style.height]), ['500px', '300px']);
    r = await call('resize', { width: 5000 }); assert.equal(r.result.width, 720);
    await call('toast', { message: '<b>T6提示</b>', type: 'success' });
    const toast = page.locator('#zcard-plugin-ui .toast');
    assert.equal(await toast.textContent(), '<b>T6提示</b>'); assert.equal(await toast.locator('b').count(), 0);
    await page.screenshot({ path: path.join(output, 'floating-open.png') });
    await call('close', {});
    await panel.waitFor({ state: 'hidden' });
    await sandboxButton.click(); await panel.waitFor();
    assert.equal(frame.isDetached(), false, '重新打开不应重建页面');
    const events = await frame.evaluate(() => window.t6.events.map(e => e.event + ':' + e.data.visible));
    assert.deepEqual(events, ['visibility:false', 'visibility:true']);
    pass('context、setBadge、resize（含上限）、toast（纯文本）、close 与重新打开（页面保留，收到 visibility 事件）');

    // ---------- 终审 F6：插件页面自己跳转后，原通道不再响应；面板收起，重新打开时从入口重建 ----------
    const hitsBeforeNav = routeHits().length;
    await frame.evaluate(() => { location.href = location.pathname + '?navigated=1'; });
    await panel.waitFor({ state: 'hidden' });
    let navFrame;
    for (let i = 0; i < 100 && !navFrame; i++) { navFrame = page.frames().find(f => f.url().includes('navigated=1')); if (!navFrame) await page.waitForTimeout(50); }
    assert.ok(navFrame, '跳转后的页面没有加载');
    await navFrame.waitForSelector('body[data-done="1"]', { state: 'attached' }); // 面板已收起，页面不可见
    const staleReply = await navFrame.evaluate(() => Promise.race([
      window.t6.request('call', { route: 'echo', body: { after: 'navigate' } }).then(r => 'answered:' + JSON.stringify(r)),
      window.t6.request('context', {}).then(r => 'answered:' + JSON.stringify(r)),
      new Promise(r => setTimeout(() => r('silent'), 1500))]));
    assert.equal(staleReply, 'silent', '跳转后的页面仍能用原通道');
    assert.equal(routeHits().length, hitsBeforeNav, '跳转后的页面经原通道发出了接口请求');
    await sandboxButton.click(); await panel.waitFor();
    assert.equal(await panel.locator('iframe').count(), 1, '重新打开后应只有一个 iframe');
    let fresh;
    for (let i = 0; i < 100 && !fresh; i++) { fresh = page.frames().find(f => f.url().includes('/plugin-ui/t6-sandbox/') && !f.url().includes('navigated=1')); if (!fresh) await page.waitForTimeout(50); }
    await fresh.waitForSelector('body[data-done="1"]');
    r = await fresh.evaluate(() => window.t6.request('call', { route: 'echo', body: { again: 1 } }));
    assert.equal(r.ok, true, JSON.stringify(r)); assert.deepEqual(r.result.echo, { again: 1 });
    pass('插件页面自己跳转后：原通道不再响应（call、context 均无回复、不发请求），面板收起；重新打开从入口重建，通道正常');

    // 会员身份：Classic 主题读 zcard_token，通道请求带 Bearer，插件拿到会员 ID；消息里没有任何令牌。
    // 同时放一个失效的访客标识（如换了数据密钥）：宿主收到 401 plugin.VISITOR_INVALID 后应重新签发并重试一次。
    const staleVisitor = JSON.stringify({ token: 'stale-visitor-token', id: '0' });
    await page.evaluate(([t, v]) => { localStorage.setItem('zcard_token', t); localStorage.setItem('zcard_plugin_visitor', v); }, [memberToken, staleVisitor]);
    await load('/');
    await sandboxButton.click(); await panel.waitFor();
    frame = undefined;
    for (let i = 0; i < 100 && !frame; i++) { frame = page.frames().find(f => f.url().includes('/plugin-ui/t6-sandbox/')); if (!frame) await page.waitForTimeout(50); }
    await frame.waitForSelector('body[data-done="1"]');
    r = await call('call', { route: 'echo', body: { m: 1 } });
    assert.equal(r.result.kind, 'member'); assert.equal(r.result.member, user.id);
    assert.notEqual(await page.evaluate(() => localStorage.getItem('zcard_plugin_visitor')), staleVisitor, '失效访客标识未更换');
    assert.equal(requests.filter(q => q.url.pathname === '/api/v1/plugins/visitor').length, 1);
    const echoReq = routeHits().at(-1);
    assert.equal(echoReq.headers.authorization, `Bearer ${memberToken}`); assert.ok(echoReq.headers['x-zcard-visitor']);
    const raw = (await frame.evaluate(() => window.t6.raw)).join('\n');
    const visitorToken = await page.evaluate(() => JSON.parse(localStorage.getItem('zcard_plugin_visitor')).token);
    assert.ok(!raw.includes(memberToken) && !raw.includes(visitorToken), '通道消息里出现了令牌');
    pass('Classic 会员：请求带会员令牌与访客标识，插件拿到会员 ID', user.id, '；失效访客标识自动重签并重试；通道消息不含任何令牌');

    // ---------- 注入：官方签名插件渲染标记；抛错的渲染函数只清空自己那一块 ----------
    const moduleResponses = [];
    page.on('response', res => { if (/\/plugin-ui\/t6-inject(-bad)?\/.+\.mjs$/.test(res.url())) moduleResponses.push([res.status(), res.headers()['content-type']]); });
    errors.length = 0;
    await load(`/product/${products[0].id}`);
    const marker = page.locator('.t6-inject-marker');
    await marker.waitFor();
    assert.equal(await marker.textContent(), `T6_INJECT_MARKER product=${products[0].id}`);
    await page.waitForFunction(() => document.querySelector('.t6-inject-marker').hasAttribute('data-call'));
    assert.deepEqual(JSON.parse(await marker.getAttribute('data-call')), { hello: 'slot', kind: 'visitor' });
    // 终审 F3：host.api 按解析后的来源判断，'/\\evil'、'//evil'、'/\t/evil'、绝对外站地址都被拒绝且不发请求。
    await page.waitForFunction(() => document.querySelector('.t6-inject-marker').hasAttribute('data-api'));
    assert.deepEqual(JSON.parse(await marker.getAttribute('data-api')), ['rejected', 'rejected', 'rejected', 'rejected', 'same:200']);
    assert.ok(!requests.some(q => q.url.hostname === 'evil.invalid'), '注入模块经 host.api 向外站发出了请求');
    pass('host.api 同源检查：反斜杠、双斜杠、制表符、绝对外站四种写法都被拒绝且没有发出请求，本站路径照常');
    const bad = page.locator('[data-zcard-slot="storefront.product.after-buy"] [data-zcard-plugin="t6-inject-bad"]');
    await bad.waitFor({ state: 'attached' });
    assert.equal(await bad.getAttribute('data-zcard-error'), '');
    assert.equal((await bad.textContent()), '');
    assert.ok(!(await page.content()).includes('T6_BAD_PARTIAL'));
    assert.ok(await page.locator('.pd-btn-buy').isVisible());
    assert.ok(await page.getByText(products[0].name).first().isVisible());
    assert.deepEqual(errors, []);
    assert.deepEqual(moduleResponses.map(x => x[0]), [200, 200]);
    assert.ok(moduleResponses.every(x => x[1].startsWith('text/javascript')));
    await page.screenshot({ path: path.join(output, 'product-inject.png') });
    // SPA 换商品：挂载点元素按商品 ID 更换，注入重新渲染。
    await page.evaluate(id => document.querySelector('#app').__vue_app__.config.globalProperties.$router.push('/product/' + id), products[1].id);
    await page.waitForFunction(id => { const m = document.querySelectorAll('.t6-inject-marker'); return m.length === 1 && m[0].textContent.endsWith('=' + id); }, products[1].id);
    pass('注入：官方签名模块（同源 import，CSP 头不影响模块执行）渲染标记并经 host.call 调接口；抛错插件只清空自己那块，商品页正常；SPA 换商品后重新渲染');

    // ---------- P12：第三方客服挂件存在时，插件按钮叠在它上方 ----------
    const widget = "<script>var b=document.createElement('div');b.id='fake-service-ball';b.style.cssText='position:fixed;right:16px;bottom:16px;width:64px;height:64px;border-radius:50%;background:#0a0;z-index:99999';document.body.appendChild(b);</script>";
    await admin('/settings', { items: [{ group: 'service', key: 'widget_script', value_json: JSON.stringify(widget) }] }, 'PUT');
    await load('/');
    await page.locator('#fake-service-ball').waitFor();
    await sandboxButton.waitFor();
    await page.waitForFunction(() => {
      const ball = document.getElementById('fake-service-ball').getBoundingClientRect();
      const btn = document.getElementById('zcard-plugin-ui').shadowRoot.querySelector('.btn').getBoundingClientRect();
      return btn.bottom <= ball.top;
    });
    await sandboxButton.click(); await panel.waitFor();
    const [ballBox, btnBox, panelBox] = await Promise.all([page.locator('#fake-service-ball').boundingBox(), sandboxButton.boundingBox(), panel.boundingBox()]);
    assert.ok(btnBox.y + btnBox.height <= ballBox.y && panelBox.y + panelBox.height <= btnBox.y, JSON.stringify({ ballBox, btnBox, panelBox }));
    await page.screenshot({ path: path.join(output, 'service-widget.png') });
    await admin('/settings', { items: [{ group: 'service', key: 'widget_script', value_json: '""' }] }, 'PUT');
    pass('客服挂件存在时插件按钮与弹窗都在挂件上方，互不遮挡', JSON.stringify({ ball: ballBox.y, button: btnBox.y + btnBox.height }));

    // ---------- Review Focus 4：主题预览与爬虫渲染不注入 ----------
    const state = JSON.parse((await admin('/settings/themes/classic')).state_json);
    const preview = await admin('/settings/themes/classic/preview', { key: 'classic', theme_revision: state.theme_revision, expected_revision: state.revision, values_json: JSON.stringify(state.values) });
    const previewHTML = await http(preview.url, { raw: true });
    assert.equal(previewHTML.status, 200); assert.ok(previewHTML.text.includes('"preview":true')); assert.equal(count(previewHTML.text, 'loader.js'), 0);
    requests.length = 0;
    await page.goto(base + preview.url); await page.waitForLoadState('networkidle');
    assert.ok(!requests.some(q => q.url.pathname === '/plugin-ui/loader.js' || q.url.pathname === '/api/v1/plugins/ui'), JSON.stringify(pluginRequests()));
    assert.equal(await dock.count(), 0);
    pass('主题预览（?theme_preview=）：HTML 无加载脚本，浏览器不请求 loader.js 与清单，无插件界面');
    for (const url of ['/', `/product/${products[0].id}`]) {
      const b = await http(url, { raw: true, headers: { 'User-Agent': BOT } });
      assert.equal(b.status, 200); assert.equal(count(b.text, 'loader.js'), 0, `${url} 爬虫渲染带了加载脚本`);
    }
    pass('爬虫 UA 的渲染页无加载脚本');

    // ---------- 无设置结构的第三方主题：带加载脚本、插件可用，但一律按访客 ----------
    await admin('/settings/templates/install', { data_base64: fs.readFileSync(path.join(fixture, 't6plain.b64'), 'utf8') });
    await admin('/settings', { items: [{ group: 'template', key: 'pc_template', value_json: '"t6plain"' }] }, 'PUT');
    const plainHTML = await http('/', { raw: true });
    assert.ok(plainHTML.text.includes('T6_PLAIN_THEME')); assert.equal(count(plainHTML.text, TAG), 1); assert.ok(!plainHTML.text.includes('zcard-theme-runtime'));
    await load('/');
    await page.locator('#plain[data-ready="1"]').waitFor();
    assert.equal(await page.evaluate(() => localStorage.getItem('zcard_token')), memberToken);
    await sandboxButton.click(); await panel.waitFor();
    frame = undefined;
    for (let i = 0; i < 100 && !frame; i++) { frame = page.frames().find(f => f.url().includes('/plugin-ui/t6-sandbox/')); if (!frame) await page.waitForTimeout(50); }
    await frame.waitForSelector('body[data-done="1"]');
    r = await call('call', { route: 'echo', body: 1 });
    assert.equal(r.result.kind, 'visitor'); assert.equal(r.result.member, null);
    assert.equal(routeHits().at(-1).headers.authorization, undefined);
    await page.screenshot({ path: path.join(output, 'third-party-theme.png') });
    await admin('/settings', { items: [{ group: 'template', key: 'pc_template', value_json: '"classic"' }] }, 'PUT');
    pass('无设置结构的第三方主题：HTML 带加载脚本、悬浮窗与通道可用；即使存有 zcard_token 也按访客（不带 Authorization）');

    // ---------- 生命周期：停用后下次加载即消失 ----------
    const digest = sandbox.digest;
    await operate('t6-sandbox', 'disable', 'pkg-sandbox');
    await load('/');
    assert.equal(await dock.count(), 0);
    assert.equal((await http(`/plugin-ui/t6-sandbox/${digest}/chat/index.html`)).status, 404);
    for (const [dir, id] of [['pkg-inject', 't6-inject'], ['pkg-inject-bad', 't6-inject-bad']]) await operate(id, 'disable', dir);
    await load(`/product/${products[0].id}`);
    await page.locator('.pd-btn-buy').waitFor();
    assert.equal(await page.locator('[data-zcard-plugin]').count(), 0);
    assert.deepEqual(pluginRequests().sort(), ['/api/v1/plugins/ui', '/plugin-ui/loader.js']);
    assert.deepEqual(errors, []);
    pass('停用后：下次加载没有悬浮按钮与注入，插件页面 404，网络上只剩 loader.js 与清单请求');
  } catch (e) {
    await page.screenshot({ path: path.join(output, 'failure.png') }).catch(() => {});
    throw e;
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
