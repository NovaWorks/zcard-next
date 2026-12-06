// SDK 示例的浏览器验收（Task 8）：界面骨架 examples/plugins/sdk/ui-skeleton（经 zcard-bridge.js 调接口、toast）
// 与注入示例 examples/plugins/inject-demo（前台商品页、后台订单详情各一个标记）在真实进程里跑通。
// 由 scripts/run_plugin_sandbox.py 起真实进程与隔离夹具：
//   ZCARD_PLUGIN_TEST_SCRIPT=scripts/test_plugin_examples.cjs ZCARD_TEST_TMP_PREFIX=zcard-ui3-t8- python3 scripts/run_plugin_sandbox.py
// 需要已构建的前台与后台产物（同 test_plugin_sandbox.cjs、test_plugin_admin.cjs）。
// 环境变量：ZCARD_TEST_BASE_URL、ZCARD_TEST_FIXTURE，PLAYWRIGHT_MODULE、CHROME_PATH。
const fs = require('node:fs'), path = require('node:path'), assert = require('node:assert/strict'), crypto = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base = process.env.ZCARD_TEST_BASE_URL, fixture = process.env.ZCARD_TEST_FIXTURE;
if (!base || !['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) throw Error('只允许本机隔离夹具');
if (!fixture || !fs.existsSync(path.join(fixture, 'official.pem'))) throw Error('需要 run_plugin_sandbox.py 生成的夹具');
const ADMIN = '/t6-admin';
const login = JSON.parse(fs.readFileSync(path.join(fixture, 'login.json')));
const pass = (...m) => console.log('PASS', ...m);

async function http(url, { method = 'GET', body, token } = {}) {
  const headers = { ...(token ? { Authorization: `Bearer ${token}` } : {}) };
  if (body !== undefined && !(body instanceof FormData)) headers['Content-Type'] = 'application/json';
  const r = await fetch(base + url, { method, headers, body: body === undefined || body instanceof FormData ? body : JSON.stringify(body) });
  const text = await r.text();
  let json = null; try { json = JSON.parse(text); } catch { /* 非 JSON */ }
  return { status: r.status, body: json, text };
}
// 打包示例：本地钥匙（ui-test）或测试官方钥匙（t6-official，只在测试构建的内嵌档案里）。
function pack(dir, official) {
  const src = path.resolve('examples/plugins', dir), out = path.join(fixture, `pkg-example-${path.basename(dir)}`);
  execFileSync('go', ['run', './tools/plugin-pack', '--manifest', path.join(src, 'manifest.json'), '--script', path.join(src, 'main.js'), '--ui', path.join(src, 'ui'),
    '--key', path.join(fixture, official ? 'official.pem' : 'key.pem'), '--key-id', official ? 't6-official' : 'ui-test', '--out', out], { cwd: 'server', stdio: 'ignore' });
  return { out, manifest: JSON.parse(fs.readFileSync(path.join(src, 'manifest.json'))), descriptor: JSON.parse(fs.readFileSync(path.join(out, 'descriptor.json'))) };
}

(async () => {
  const auth = await http('/api/v1/admin/auth/login', { method: 'POST', body: login });
  assert.equal(auth.status, 200, auth.text);
  const token = auth.body.token || auth.body.access_token;
  const admin = async (url, body) => {
    const r = await http('/api/v1/admin' + url, { method: body === undefined ? 'GET' : 'POST', body, token });
    assert.equal(r.status, 200, `${url}: ${r.text}`); return r.body;
  };
  async function settle(id) {
    for (let i = 0; i < 100; i++) {
      const s = await admin(`/plugins/${id}`);
      if (s.observed_generation === s.desired_generation && !s.reconciliation_pending) return s;
      await new Promise(r => setTimeout(r, 100));
    }
    throw Error(`${id} 未收敛`);
  }
  async function installAndEnable(pkg) {
    const id = pkg.manifest.id, form = new FormData();
    form.append('command', JSON.stringify({ plugin_id: id, operation_id: crypto.randomUUID(), action: 'import', target_digest: pkg.descriptor.archiveSHA256, expected_generation: '0', approved_scopes: pkg.manifest.scopes }));
    for (const [field, file] of [['descriptor', 'descriptor.json'], ['signature', 'signature.ed25519'], ['archive', 'plugin.zplug']])
      form.append(field, new Blob([fs.readFileSync(path.join(pkg.out, file))]), file);
    const r = await http('/api/v1/admin/plugins/import', { method: 'POST', body: form, token });
    assert.equal(r.status, 200, r.text);
    const s = await settle(id);
    await admin(`/plugins/${id}/operations`, { operation_id: crypto.randomUUID(), action: 'enable', expected_generation: s.desired_generation, target_digest: pkg.descriptor.archiveSHA256, approved_scopes: pkg.manifest.scopes });
    assert.equal((await settle(id)).desired_enabled, true);
  }

  await installAndEnable(pack('sdk/ui-skeleton', false));
  await installAndEnable(pack('inject-demo', true));
  const stamp = Date.now();
  const category = await admin('/categories', { name: `T8分类${stamp}` });
  const product = await admin('/products', { name: `T8商品${stamp}`, category_id: category.id, price_cents: 1000, stock_type: 'url', direct_content: 'https://example.com/t8', stock_visible: true, status: 1 });
  const user = await admin('/users', { username: `t8member${stamp}`, password: login.password });
  const member = await http('/api/v1/storefront/user/login', { method: 'POST', body: { username: user.username, password: login.password } });
  assert.equal(member.status, 200, member.text);
  const order = (await http('/api/v1/storefront/orders', { method: 'POST', token: member.body.access_token,
    body: { items: [{ product_id: product.id, quantity: 1 }], query_password: 't8-pass', contact: 't8@example.com' } })).body;
  assert.ok(order && order.order_no, JSON.stringify(order));
  pass('界面骨架（本地钥匙）与注入示例（测试官方钥匙）经 plugin-pack 打包、安装并启用');

  const browser = await chromium.launch({ headless: true, ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}) });
  const errors = [];
  try {
    // ---------- 前台：注入标记 + 悬浮窗里的骨架页面 ----------
    const page = await (await browser.newContext({ viewport: { width: 1280, height: 900 } })).newPage();
    page.setDefaultTimeout(15000);
    page.on('pageerror', e => errors.push(e.message));
    await page.goto(base + `/product/${product.id}`);
    const marker = page.locator('[data-zcard-slot="storefront.product.after-buy"] [data-zcard-plugin="inject-demo"] .inject-demo-marker');
    await marker.waitFor();
    assert.equal(await marker.textContent(), `INJECT_DEMO product=${product.id}`);
    await page.waitForFunction(() => document.querySelector('.inject-demo-marker')?.getAttribute('data-views') === '1');
    pass('前台注入：商品页购买按钮下方出现 inject-demo 标记，host.call 调前台接口得到 views=1');

    await page.locator('#zcard-plugin-ui button.btn[data-plugin="my-ui-plugin"]').click();
    let frame;
    for (let i = 0; i < 100 && !frame; i++) { frame = page.frames().find(f => f.url().includes('/plugin-ui/my-ui-plugin/')); if (!frame) await page.waitForTimeout(50); }
    assert.ok(frame, '骨架页面未加载');
    const greeting = frame.locator('#greeting');
    await frame.waitForFunction(() => document.getElementById('greeting').textContent.startsWith('你好'));
    assert.equal(await greeting.textContent(), '你好（第 1 次来访）');
    await frame.locator('#note').fill('T8_NOTE');
    await frame.locator('#form button').click();
    await frame.waitForFunction(() => document.getElementById('greeting').textContent.includes('T8_NOTE'));
    assert.equal(await greeting.textContent(), '你好（第 2 次来访），备注：T8_NOTE');
    await page.getByText('已保存', { exact: true }).waitFor();
    await frame.locator('#note').evaluate(el => { el.removeAttribute('maxlength'); el.value = 'x'.repeat(201); });
    await frame.locator('#form button').click();
    await frame.waitForFunction(() => document.getElementById('greeting').textContent === '备注最多 200 个字');
    pass('界面骨架：zcard-bridge.js 的 context、call（host.store 计数与备注）、toast 在沙箱 iframe 里往返；host.reject 的原因原样显示');

    // ---------- 后台：订单详情操作区的注入标记 ----------
    const context = await browser.newContext({ viewport: { width: 1360, height: 960 } });
    await context.addInitScript(t => { if (window === window.top) localStorage.setItem('token', JSON.stringify(t)); }, token);
    const adminPage = await context.newPage();
    adminPage.setDefaultTimeout(15000);
    adminPage.on('pageerror', e => errors.push(e.message));
    await adminPage.goto(base + ADMIN + `/order?order_no=${order.order_no}`);
    const adminMarker = adminPage.locator('[data-zcard-slot="admin.order.detail.actions"] [data-zcard-plugin="inject-demo"] .inject-demo-marker');
    await adminMarker.waitFor();
    assert.equal(await adminMarker.innerText(), `INJECT_DEMO order=${order.order_no}`);
    await adminPage.waitForFunction(no => document.querySelector('.inject-demo-marker')?.getAttribute('data-order') === no, order.order_no);
    pass('后台注入：订单详情操作区出现 inject-demo 标记，host.call 调后台接口带回订单号');
    assert.deepEqual(errors, [], '页面不应有未捕获错误');
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exit(1); });
