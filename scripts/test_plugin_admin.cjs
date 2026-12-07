// 后台插件界面的浏览器验收（Task 7）：声明式设置、插件后台页面与通道、权限隐藏、安装确认提示、卸载并删除数据、后台注入。
// 由 scripts/run_plugin_sandbox.py 起真实进程与隔离夹具，用 ZCARD_PLUGIN_TEST_SCRIPT=scripts/test_plugin_admin.cjs 指定本脚本。
// 环境变量：ZCARD_TEST_BINARY、ZCARD_TEST_BASE_URL、ZCARD_TEST_FIXTURE，PLAYWRIGHT_MODULE、CHROME_PATH。
const fs = require('node:fs'), path = require('node:path'), assert = require('node:assert/strict'), crypto = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { DatabaseSync } = require('node:sqlite');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base = process.env.ZCARD_TEST_BASE_URL, fixture = process.env.ZCARD_TEST_FIXTURE, binary = process.env.ZCARD_TEST_BINARY;
if (!base || !['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) throw Error('只允许本机隔离夹具');
if (!fixture || !fs.existsSync(path.join(fixture, 'official.pem')) || !binary) throw Error('需要 run_plugin_sandbox.py 生成的夹具');
const output = path.join(fixture, 'browser-admin'); fs.mkdirSync(output, { recursive: true });
const ADMIN = '/t6-admin';
const SECRET = `T7SECRET-${crypto.randomBytes(9).toString('hex')}`;
const login = JSON.parse(fs.readFileSync(path.join(fixture, 'login.json')));
const pass = (...m) => console.log('PASS', ...m);
const db = new DatabaseSync(path.join(fixture, 'data/zcard.db'), { readOnly: true });
const rows = (table, id) => db.prepare(`SELECT count(*) AS n FROM ${table} WHERE plugin_id = ?`).get(id).n;

async function http(url, { method = 'GET', body, token } = {}) {
  const headers = { ...(token ? { Authorization: `Bearer ${token}` } : {}) };
  if (body !== undefined && !(body instanceof FormData)) headers['Content-Type'] = 'application/json';
  const r = await fetch(base + url, { method, headers, body: body === undefined || body instanceof FormData ? body : JSON.stringify(body) });
  const text = await r.text();
  let json = null; try { json = JSON.parse(text); } catch { /* 非 JSON */ }
  return { status: r.status, body: json, text };
}
async function signIn(username, password) {
  const r = await http('/api/v1/admin/auth/login', { method: 'POST', body: { username, password } });
  assert.equal(r.status, 200, r.text);
  return r.body.token || r.body.access_token;
}
// 打包夹具插件：本地钥匙（ui-test）或测试官方钥匙（t6-official，只在测试构建的内嵌档案里）。
function pack(name, official) {
  const src = path.resolve('scripts/fixtures/plugin-sandbox', name), out = path.join(fixture, `pkg-${name}`);
  execFileSync('go', ['run', './tools/plugin-pack', '--manifest', path.join(src, 'manifest.json'), '--script', path.join(src, 'main.js'), '--ui', path.join(src, 'ui'),
    '--key', path.join(fixture, official ? 'official.pem' : 'key.pem'), '--key-id', official ? 't6-official' : 'ui-test', '--out', out], { cwd: 'server', stdio: 'ignore' });
  return { out, manifest: JSON.parse(fs.readFileSync(path.join(src, 'manifest.json'))), descriptor: JSON.parse(fs.readFileSync(path.join(out, 'descriptor.json'))) };
}

(async () => {
  const rootToken = await signIn(login.username, login.password);
  const admin = async (url, body, method = body === undefined ? 'GET' : 'POST', token = rootToken) => {
    const r = await http('/api/v1/admin' + url, { method, body, token });
    assert.equal(r.status, 200, `${method} ${url}: ${r.text}`); return r.body;
  };
  async function settle(id) {
    for (let i = 0; i < 100; i++) {
      const s = await admin(`/plugins/${id}`);
      if (s.observed_generation === s.desired_generation && !s.reconciliation_pending) return s;
      await new Promise(r => setTimeout(r, 100));
    }
    throw Error(`${id} 未收敛`);
  }
  async function importAndEnable(pkg, enable) {
    const id = pkg.manifest.id, form = new FormData();
    form.append('command', JSON.stringify({ plugin_id: id, operation_id: crypto.randomUUID(), action: 'import', target_digest: pkg.descriptor.archiveSHA256, expected_generation: '0', approved_scopes: pkg.manifest.scopes }));
    for (const [field, file] of [['descriptor', 'descriptor.json'], ['signature', 'signature.ed25519'], ['archive', 'plugin.zplug']])
      form.append(field, new Blob([fs.readFileSync(path.join(pkg.out, file))]), file);
    const r = await http('/api/v1/admin/plugins/import', { method: 'POST', body: form, token: rootToken });
    assert.equal(r.status, 200, r.text);
    let s = await settle(id);
    if (enable) {
      await admin(`/plugins/${id}/operations`, { operation_id: crypto.randomUUID(), action: 'enable', expected_generation: s.desired_generation, target_digest: pkg.descriptor.archiveSHA256, approved_scopes: pkg.manifest.scopes });
      s = await settle(id);
    }
    return s;
  }

  // ---------- 夹具：三个插件包、一个订单、客服与自定义角色的管理员 ----------
  const pkgAdmin = pack('admin', false), pkgInject = pack('admin-inject', true), pkgBad = pack('admin-inject-bad', true);
  await importAndEnable(pkgAdmin, false); // 激活走后台界面（核对会员信息提示）
  await importAndEnable(pkgBad, true);
  const stamp = Date.now();
  const category = await admin('/categories', { name: `T7分类${stamp}` });
  const product = await admin('/products', { name: `T7商品${stamp}`, category_id: category.id, price_cents: 1000, stock_type: 'url', direct_content: 'https://example.com/t7', stock_visible: true, status: 1 });
  const user = await admin('/users', { username: `t7member${stamp}`, password: login.password });
  const member = await http('/api/v1/storefront/user/login', { method: 'POST', body: { username: user.username, password: login.password } });
  assert.equal(member.status, 200, member.text);
  const order = await fetch(base + '/api/v1/storefront/orders', { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${member.body.access_token}` },
    body: JSON.stringify({ items: [{ product_id: product.id, quantity: 1 }], query_password: 't7-pass', contact: 't7@example.com' }) }).then(r => r.json());
  assert.ok(order.order_no, JSON.stringify(order));
  const roles = (await admin('/authz/roles')).roles;
  const support = roles.find(r => r.code === 'support');
  assert.ok(support.permissions.includes('plugin:use') && !support.permissions.includes('plugin:configure'), '客服种子：有 plugin:use，没有 plugin:configure');
  // 自定义角色：客服的权限去掉 plugin:use、加上 plugin:configure（能看插件列表；没有 plugin:use 就既不能用插件页面，也看不到设置）。
  await admin('/authz/roles', { name: 'T7 只读', code: 't7reader', description: 'T7', permissions: [...support.permissions.filter(c => c !== 'plugin:use'), 'plugin:configure'] });
  for (const [username, role] of [['t7-support', 'support'], ['t7-reader', 't7reader']])
    execFileSync(binary, ['admin', 'create', '--conf', path.join(fixture, 'conf'), '--username', username, '--password', login.password, '--role', role], { cwd: fixture, stdio: 'ignore' });
  const supportToken = await signIn('t7-support', login.password), readerToken = await signIn('t7-reader', login.password);
  const profile = (await admin('/auth/profile')).admin, rootId = String(profile.id), rootRoleId = String(profile.role_id);

  const browser = await chromium.launch({ headless: true, ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}) });
  const errors = [], bodies = [];
  async function open(token) {
    const context = await browser.newContext({ viewport: { width: 1360, height: 960 } });
    // 初始化脚本会在每个框架里执行：只在顶层后台页面写令牌（沙箱插件页面本来就读写不了存储）。
    await context.addInitScript(t => { if (window === window.top) localStorage.setItem('token', JSON.stringify(t)); }, token);
    const page = await context.newPage(); page.setDefaultTimeout(15000);
    page.on('pageerror', e => errors.push(`${e.message} ${e.stack || ''}`.slice(0, 600)));
    // 记下所有响应体，最后核对敏感值从未回到浏览器。
    page.on('response', r => { if (new URL(r.url()).origin === base) r.text().then(t => bodies.push(`${r.url()} ${t}`), () => {}); });
    return page;
  }
  // 弹窗与确认框有进场动画：等动画结束再点，避免点击落空。
  async function press(page, target) {
    await target.waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('.n-modal, .n-dialog')].every(el => { const s = getComputedStyle(el); return s.opacity === '1' && s.transform === 'none'; }));
    await target.click();
  }
  const card = (page, id) => page.locator('.plugin-card').filter({ has: page.locator('.n-card-header__main', { hasText: new RegExp(`^${id}$`) }) });
  async function confirmDialog(page, expectText) {
    const dialog = page.locator('.n-dialog');
    await dialog.waitFor();
    for (const t of expectText || []) await dialog.getByText(t, { exact: false }).first().waitFor();
    await press(page, dialog.getByRole('button', { name: '确认执行', exact: true }));
    await dialog.waitFor({ state: 'hidden' });
  }

  const page = await open(rootToken);
  try {
    // ---------- 安装与激活确认：注入界面、会员信息的醒目提示 ----------
    const ADMIN_WARN = '该插件将直接在后台页面中运行，可读取登录状态与订单数据', MEMBER_WARN = '该插件的接口会拿到已登录会员的 ID 与昵称';
    await page.goto(base + ADMIN + '/plugin?tab=installed');
    await page.getByRole('button', { name: '高级设置与离线维护', exact: true }).click();
    await page.getByRole('button', { name: '上传签名包', exact: true }).click();
    const modal = page.locator('.plugin-modal');
    for (const [label, file] of [['描述文件 descriptor.json', 'descriptor.json'], ['签名文件 signature.ed25519', 'signature.ed25519'], ['插件包 plugin.zplug', 'plugin.zplug']])
      await modal.getByLabel(label).setInputFiles(path.join(pkgInject.out, file));
    await press(page, modal.getByRole('button', { name: '验证并预览' }));
    await modal.getByText('签名与兼容性验证通过').waitFor();
    assert.equal(await modal.locator('[data-scope="ui:inject:admin"]').innerText(), ADMIN_WARN);
    await modal.getByText('我同意授予下列插件权限').click();
    await press(page, modal.getByRole('button', { name: '安装（暂不激活）', exact: true }));
    await confirmDialog(page, [ADMIN_WARN]);
    await settle('t7-inject');
    await press(page, card(page, 't7-inject').getByRole('button', { name: '激活', exact: true }));
    await confirmDialog(page, [ADMIN_WARN]);
    assert.equal((await settle('t7-inject')).desired_enabled, true);
    await press(page, card(page, 't7-admin').getByRole('button', { name: '激活', exact: true }));
    await confirmDialog(page, [MEMBER_WARN]);
    assert.equal((await settle('t7-admin')).desired_enabled, true);
    pass('安装与激活确认：ui:inject:admin、storefront:member:read 醒目提示（上传预览与确认框）；经界面安装并激活官方注入插件');

    // ---------- 声明式设置：保存成功、插件拒绝时显示原因、敏感值不回显 ----------
    await page.reload();
    const adminCard = card(page, 't7-admin');
    await adminCard.waitFor();
    assert.equal(await card(page, 't7-inject').locator('[data-action="settings"]').count(), 0, '没有设置字段的插件不显示“设置”');
    async function openSettings() {
      await press(page, adminCard.locator('[data-action="settings"]'));
      const form = page.locator('.plugin-settings[data-plugin="t7-admin"]');
      await form.locator('[data-field="chatId"] input').waitFor();
      return form;
    }
    let form = await openSettings();
    const secretInput = form.locator('[data-field="botToken"] input');
    assert.equal(await secretInput.getAttribute('type'), 'password');
    assert.equal(await secretInput.getAttribute('placeholder'), '未设置');
    assert.equal(await form.locator('[data-field="greeting"] input').inputValue(), '您好');
    await secretInput.fill(SECRET);
    await form.locator('[data-field="chatId"] input').fill('-100123');
    await form.locator('[data-field="keepDays"] input').fill('7');
    await form.locator('[data-field="notify"] .n-switch').click();
    await form.locator('[data-field="lang"] .n-base-selection').click();
    await page.locator('.n-base-select-option', { hasText: 'English' }).click();
    await form.getByRole('button', { name: '保存', exact: true }).click();
    await page.getByText('设置已保存', { exact: true }).waitFor();
    assert.equal(await secretInput.inputValue(), '', '保存后敏感输入框清空');
    assert.equal(await secretInput.getAttribute('placeholder'), '已设置，留空不修改');
    const values = Object.fromEntries((await admin('/plugins/t7-admin/settings')).fields.map(f => [f.key, f.type === 'secret' ? f.set : f.value]));
    assert.deepEqual(values, { botToken: true, chatId: '-100123', greeting: '您好', keepDays: 7, notify: false, lang: 'en' });
    pass('设置保存成功：五种字段、成功提示、敏感字段只显示已设置', JSON.stringify(values));

    await form.locator('[data-field="chatId"] input').fill('bad');
    await form.getByRole('button', { name: '保存', exact: true }).click();
    const failure = form.locator('.settings-failure');
    await failure.waitFor();
    const reason = await failure.innerText();
    assert.match(reason, /群 ID 无效/);
    assert.ok(!reason.includes(SECRET), `插件原因里的 Token 应被遮蔽：${reason}`);
    assert.equal((await admin('/plugins/t7-admin/settings')).fields.find(f => f.key === 'chatId').value, '-100123', '被拒绝的设置不落库');
    pass('设置保存失败：显示插件给出的原因（Token 已遮蔽），设置不落库：', reason);

    await page.keyboard.press('Escape');
    await page.reload();
    form = await openSettings();
    assert.equal(await form.locator('[data-field="botToken"] input').inputValue(), '');
    assert.equal(await form.locator('[data-field="chatId"] input').inputValue(), '-100123');
    await page.keyboard.press('Escape');
    assert.ok(!(await page.content()).includes(SECRET), '页面 DOM 不含敏感值');
    const settingsDB = db.prepare("SELECT payload FROM plugin_data WHERE plugin_id = 't7-admin' AND key = 'settings'").get();
    assert.ok(settingsDB && !Buffer.from(settingsDB.payload).toString().includes(SECRET), '库里只有密文');

    // ---------- 插件后台页面：沙箱 iframe、通道往返、逃逸失败 ----------
    await press(page, adminCard.getByRole('button', { name: '插件页面 · T7 面板', exact: true }));
    await page.waitForURL(/\/plugin-page\/t7-admin\/panel$/);
    const iframe = page.locator('iframe[data-plugin="t7-admin"]');
    assert.equal(await iframe.getAttribute('sandbox'), 'allow-scripts allow-forms');
    let frame;
    for (let i = 0; i < 100 && !frame; i++) { frame = page.frames().find(f => f.url().includes('/plugin-ui/t7-admin/')); if (!frame) await page.waitForTimeout(50); }
    assert.ok(frame, '插件页面未加载');
    await frame.waitForSelector('body[data-done="1"]');
    const out = JSON.parse(await frame.locator('#results').innerText());
    for (const k of ['parentDocument', 'parentToken', 'localStorage', 'cookie', 'topLocationRead']) assert.equal(out[k], 'blocked:SecurityError', k);
    assert.match(out.fetch, /^blocked:/);
    assert.ok(out.violations.includes('connect-src'));
    assert.equal(out.post.ok, true, JSON.stringify(out.post));
    assert.deepEqual(out.post.result.pong, { hello: 'admin' });
    assert.equal(out.post.result.method, 'POST');
    assert.equal(out.post.result.kind, 'admin');
    assert.equal(String(out.post.result.admin.id), rootId);
    assert.equal(out.post.result.chat, '-100123', '接口读到保存后的设置');
    for (const h of ['authorization', 'cookie', 'x-zcard-visitor']) assert.ok(!out.post.result.headers.includes(h), `${h} 不应交给脚本`);
    assert.equal(out.get.ok, true);
    assert.equal(out.get.result.method, 'GET');
    assert.deepEqual(out.get.result.query, { q: '1' });
    assert.equal(out.stats.ok, false);
    assert.equal(out.stats.error.code, 'bridge.ROUTE_NOT_ALLOWED');
    // R24(a)：插件回 401 被运行时当作不合规回复（503），后台不会收到 401。
    assert.equal(out.deny.ok, false, JSON.stringify(out.deny));
    assert.deepEqual([out.deny.error.code, out.deny.error.status], ['plugin.ROUTE_UNAVAILABLE', 503]);
    const denyDirect = await http('/api/v1/admin/plugins/t7-admin/routes/deny', { method: 'POST', body: null, token: rootToken });
    assert.equal(denyDirect.status, 503, denyDirect.text);
    const ctx = out.context.result;
    assert.deepEqual(ctx, { surface: 'admin', pluginId: 't7-admin', pageId: 'panel', locale: 'zh-CN', theme: { primaryColor: ctx.theme.primaryColor }, admin: { id: rootId, roleId: rootRoleId } });
    assert.match(ctx.theme.primaryColor, /^#[0-9a-f]{6}$/i);
    assert.deepEqual(out.resize.result, { width: out.resize.result.width, height: 700 });
    assert.equal(out.toast.ok, true);
    assert.equal(await iframe.evaluate(el => el.style.height), '700px');
    await page.getByText('T7_TOAST', { exact: true }).waitFor();
    assert.ok(!out.raw.join('').includes(rootToken), '通道消息不含后台令牌');
    assert.equal(rows('plugin_records', 't7-admin') > 0, true, '插件已写入记录');
    pass('插件后台页面：沙箱 iframe 读不到后台 DOM、令牌、存储，不能直接发请求；通道 call（POST/GET）往返、未列入本页面的接口被拒、context/resize/toast；消息不含令牌');

    // ---------- 后台注入：官方签名插件的标记出现，抛错插件只清空自己那块 ----------
    await page.goto(base + ADMIN + `/order?order_no=${order.order_no}`);
    const slot = page.locator('[data-zcard-slot="admin.order.detail.actions"]');
    const marker = slot.locator('[data-zcard-plugin="t7-inject"] .t7-inject-marker');
    await marker.waitFor();
    assert.equal(await marker.innerText(), `T7_INJECT_MARKER order=${order.order_no}`);
    await page.waitForFunction(() => document.querySelector('.t7-inject-marker')?.hasAttribute('data-call'));
    assert.deepEqual(JSON.parse(await marker.getAttribute('data-call')), { hello: order.order_no, kind: 'admin' });
    const bad = slot.locator('[data-zcard-plugin="t7-inject-bad"]');
    assert.equal(await bad.getAttribute('data-zcard-error'), '');
    assert.equal(await bad.innerText(), '');
    await page.getByText('订单详情', { exact: true }).waitFor();
    assert.ok((await page.locator('.n-modal').innerText()).includes(order.order_no), '订单详情照常显示');
    pass('后台注入：官方签名模块在订单详情操作区渲染标记并经 host.call 调用后台接口；抛错插件只清空自己的容器，弹窗照常');

    // ---------- 权限：客服看得到插件页面、看不到设置；没有 plugin:use 的自定义角色两者都看不到 ----------
    assert.equal((await http('/api/v1/admin/plugins/t7-admin/settings', { token: supportToken })).status, 403, '客服读设置 403');
    assert.equal((await http('/api/v1/admin/plugins/t7-admin/settings', { method: 'PUT', body: { values: {} }, token: supportToken })).status, 403, '客服存设置 403');
    const supportPage = await open(supportToken);
    // R24(b)：即使网关本身对插件接口回 401，后台也不得续期或登出；插件只收到错误。
    const refreshes = [];
    supportPage.on('request', r => { if (new URL(r.url()).pathname.endsWith('/auth/refresh')) refreshes.push(r.url()); });
    await supportPage.route('**/api/v1/admin/plugins/t7-admin/routes/deny', r => r.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ code: 401, reason: 'UNAUTHORIZED', message: 'token expired' }) }));
    await supportPage.goto(base + ADMIN + '/plugin');
    const supportCard = card(supportPage, 't7-admin');
    await supportCard.getByRole('button', { name: '插件页面 · T7 面板', exact: true }).waitFor();
    assert.equal(await supportCard.locator('[data-action="settings"]').count(), 0, '客服没有“设置”');
    await supportCard.getByRole('button', { name: '插件页面 · T7 面板', exact: true }).click();
    await supportPage.waitForURL(/\/plugin-page\/t7-admin\/panel$/);
    let supportFrame;
    for (let i = 0; i < 100 && !supportFrame; i++) { supportFrame = supportPage.frames().find(f => f.url().includes('/plugin-ui/t7-admin/')); if (!supportFrame) await supportPage.waitForTimeout(50); }
    await supportFrame.waitForSelector('body[data-done="1"]');
    const supportOut = JSON.parse(await supportFrame.locator('#results').innerText());
    assert.equal(supportOut.post.ok, true, JSON.stringify(supportOut.post));
    assert.equal(supportOut.post.result.admin.role, 'support');
    assert.equal(supportOut.deny.ok, false, JSON.stringify(supportOut.deny));
    assert.deepEqual([supportOut.deny.error.code, supportOut.deny.error.status], ['UNAUTHORIZED', 401]);
    await supportPage.waitForTimeout(500);
    assert.deepEqual(refreshes, [], '插件接口的 401 不得触发续期');
    assert.match(supportPage.url(), /\/plugin-page\/t7-admin\/panel$/, '仍停留在插件页面');
    assert.equal(await supportPage.evaluate(() => JSON.parse(localStorage.getItem('token'))), supportToken, '登录令牌未被清除或更换');
    const nextCall = await supportPage.evaluate(async () => (await fetch('/api/v1/admin/auth/profile', { headers: { Authorization: 'Bearer ' + JSON.parse(localStorage.getItem('token')) } })).status);
    assert.equal(nextCall, 200, '管理员的下一次请求照常成功');
    await supportPage.goto(base + ADMIN + '/plugin');
    await card(supportPage, 't7-admin').waitFor();
    assert.doesNotMatch(supportPage.url(), /login/);
    await supportPage.context().close();
    pass('客服：插件页面可用（通道调用以客服身份执行），没有“设置”入口，读写设置接口 403');
    // 网关迟迟不回：后台宿主 35 秒超时，插件的 call 收到 bridge.NETWORK（请求超时），不会永远挂起。
    const hangPage = await open(rootToken);
    await hangPage.route('**/api/v1/admin/plugins/t7-admin/routes/deny', () => { /* 不回应 */ });
    await hangPage.goto(base + ADMIN + '/plugin-page/t7-admin/panel');
    let hangFrame;
    for (let i = 0; i < 200 && !hangFrame; i++) { hangFrame = hangPage.frames().find(f => f.url().includes('/plugin-ui/t7-admin/')); if (!hangFrame) await hangPage.waitForTimeout(50); }
    const started = Date.now();
    await hangFrame.waitForSelector('body[data-done="1"]', { timeout: 60000 });
    const hangOut = JSON.parse(await hangFrame.locator('#results').innerText());
    assert.deepEqual([hangOut.deny.ok, hangOut.deny.error.code, hangOut.deny.error.message], [false, 'bridge.NETWORK', '请求超时']);
    assert.ok(Date.now() - started >= 30000, '应在约 35 秒后超时');
    await hangPage.context().close();
    pass('网关不回应：后台宿主 35 秒超时，插件收到 bridge.NETWORK（请求超时）');
    pass('插件接口回 401：服务端按不合规回复拒绝（503）；网关回 401 时插件只收到 UNAUTHORIZED 错误，后台不续期、不登出，下一次请求照常');

    assert.equal((await http('/api/v1/admin/plugins/ui', { token: readerToken })).status, 403);
    assert.equal((await http('/api/v1/admin/plugins/t7-admin/settings', { token: readerToken })).status, 200, '该角色有 plugin:configure，接口可读；界面仍按“没有 plugin:use 看不到设置”隐藏');
    assert.equal((await http('/api/v1/admin/plugins/t7-admin/routes/ping', { method: 'POST', body: null, token: readerToken })).status, 403);
    const readerPage = await open(readerToken);
    await readerPage.goto(base + ADMIN + '/plugin');
    await card(readerPage, 't7-admin').waitFor();
    await readerPage.waitForLoadState('networkidle');
    assert.equal(await card(readerPage, 't7-admin').getByRole('button', { name: /插件页面/ }).count(), 0, '无 plugin:use 看不到插件页面入口');
    assert.equal(await card(readerPage, 't7-admin').locator('[data-action="settings"]').count(), 0);
    // 没有 plugin:use 时这条隐藏路由根本不注册：直链落到 404（与其他带参数的隐藏路由一致），不加载插件页面。
    await readerPage.goto(base + ADMIN + '/plugin-page/t7-admin/panel');
    await readerPage.waitForLoadState('networkidle');
    assert.equal(await readerPage.locator('.plugin-page-host').count(), 0);
    assert.equal(readerPage.frames().some(f => f.url().includes('/plugin-ui/')), false);
    // 订单详情里也不加载注入模块。
    const injectRequests = [];
    readerPage.on('request', r => { if (r.url().includes('/plugin-ui/')) injectRequests.push(r.url()); });
    await readerPage.goto(base + ADMIN + `/order?order_no=${order.order_no}`);
    await readerPage.getByText('订单详情', { exact: true }).waitFor();
    await readerPage.waitForLoadState('networkidle');
    assert.equal(await readerPage.locator('.t7-inject-marker').count(), 0);
    assert.deepEqual(injectRequests, []);
    await readerPage.context().close();
    pass('没有 plugin:use 的自定义角色（即使有 plugin:configure）：看不到插件页面入口与设置，直链插件页面不可达（路由未注册），订单详情不加载注入，界面清单与后台接口 403');

    // ---------- 卸载并勾选“同时删除插件数据” ----------
    assert.ok(rows('plugin_data', 't7-admin') > 0 && rows('plugin_records', 't7-admin') > 0);
    await page.goto(base + ADMIN + '/plugin?tab=installed');
    await press(page, card(page, 't7-admin').getByRole('button', { name: '卸载（保留规则）', exact: true }));
    const dialog = page.locator('.n-dialog');
    await press(page, dialog.getByText('同时删除插件数据', { exact: true }));
    await confirmDialog(page);
    await page.locator('.purge-result', { hasText: '插件数据已删除' }).waitFor();
    assert.equal((await settle('t7-admin')).uninstalled, true);
    assert.equal(rows('plugin_records', 't7-admin'), 0, '记录已删除');
    assert.equal(rows('plugin_data', 't7-admin'), 0, '设置已删除');
    pass('卸载时勾选“同时删除插件数据”：卸载成功后删除记录与设置，结果单独提示');

    for (const b of bodies) assert.ok(!b.includes(SECRET), `响应里出现了敏感值：${b.slice(0, 200)}`);
    assert.deepEqual(errors, []);
    pass(`敏感值未出现在任何响应体（共 ${bodies.length} 个）与页面 DOM；无页面脚本错误`);

    // 审计表与服务日志：确有本插件保存设置的审计记录（查找才有意义），但里面都没有敏感值。
    const audit = [...db.prepare('SELECT * FROM audit_logs').all(), ...db.prepare('SELECT * FROM security_audit_logs').all()]
      .map(row => JSON.stringify(row, (k, v) => (v instanceof Uint8Array ? Buffer.from(v).toString() : typeof v === 'bigint' ? String(v) : v)));
    assert.ok(audit.some(a => a.includes('/plugins/t7-admin/settings')), '审计表应有保存设置的记录');
    assert.ok(audit.some(a => a.includes('plugin.settings_saved')), '安全审计应有 plugin.settings_saved');
    assert.deepEqual(audit.filter(a => a.includes(SECRET)), [], '审计表里出现了敏感值');
    const serverLog = fs.readFileSync(path.join(fixture, 'server.log'), 'utf8');
    assert.ok(serverLog.trim(), '服务日志为空');
    assert.ok(!serverLog.includes(SECRET), '服务日志里出现了敏感值');
    pass(`敏感值未出现在 ${audit.length} 条审计记录与服务日志（${serverLog.split('\n').length} 行）里`);
  } catch (e) {
    await page.screenshot({ path: path.join(output, 'failure.png'), fullPage: true }).catch(() => {});
    throw e;
  } finally {
    await browser.close();
    db.close();
  }
})().catch(e => { console.error(e); process.exit(1); });
