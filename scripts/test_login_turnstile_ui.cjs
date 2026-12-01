/** CAPTCHA_PROVIDER=geetest checks the GeeTest v4 SDK proof contract as well.
 * Build storefront with npm run build:theme first. Mock API + controlled widget lifecycle.
 * REAL_TURNSTILE=1 also checks Cloudflare's official test widget (no production credentials).
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const http = require('node:http');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const root = path.resolve(__dirname, '../storefront/dist-theme');
const evidence = process.env.EVIDENCE_DIR || '/tmp/zcard-login-turnstile-20261201/evidence';
fs.mkdirSync(evidence, { recursive: true });
const humanProvider = process.env.CAPTCHA_PROVIDER === 'geetest' ? 'geetest' : 'turnstile';
const defaultPublicKey = humanProvider === 'geetest' ? 'fixture-geetest-id' : '1x00000000000000000000AA';
const scriptURL = humanProvider === 'geetest' ? 'https://static.geetest.com/v4/gt4.js' : 'https://challenges.cloudflare.com/turnstile/v0/api.js*';
let appearance = 'brand', provider = humanProvider, siteKey = defaultPublicKey, logins = [], imageCount = 0;
let success = false, registrations = [], resetRequests = [], configUnavailable = false;
const entries = () => Object.entries({ 'site.name': 'ZCard Market', 'site.logo': '', 'template.login_template': appearance,
  'security.captcha_provider': provider, 'security.turnstile_site_key': siteKey, 'security.geetest_captcha_id': siteKey, 'security.captcha_login': true,
  'security.captcha_register': true, 'security.captcha_reset': true, 'security.register_method': ['email'],
  'security.captcha_order': true, 'trade.query_password': false, 'trade.contact_required': 'none',
  'i18n.default_locale': 'zh_CN', 'i18n.enabled_locales': ['zh_CN', 'en'], 'theme.brand_bar_enabled': false,
}).map(([key, value]) => ({ key, value_json: JSON.stringify(value) }));
const server = http.createServer((req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  res.setHeader('Cache-Control', 'no-store');
  if (pathname.startsWith('/api/')) {
    res.setHeader('Content-Type', 'application/json');
    if (pathname.endsWith('/config')) {
      if (configUnavailable) { res.statusCode = 503; return res.end(JSON.stringify({ message: 'temporary config failure' })); }
      return res.end(JSON.stringify({ entries: entries() }));
    }
    if (pathname.endsWith('/products/1')) return res.end(JSON.stringify({ id: 1, name: '验证结算测试商品', price_cents: 100,
      stock: 100, stock_type: 'manual', stock_visible: true, stock_status: 'in_stock', card_purchase: { dynamic_quote: true }, controls: [], reviews: [], skus: [] }));
    if (pathname.endsWith('/orders/quote')) return res.end(JSON.stringify({ quote_key: 'test-quote', total_cents: 100, expires_at: Math.floor(Date.now() / 1000) + 600 }));
    if (pathname.endsWith('/user/me')) return res.end(JSON.stringify({ user_id: 1, username: 'login-test' }));
    if (pathname.endsWith('/user/register/send-code') || pathname.endsWith('/user/password/forgot')) {
      let raw = ''; req.on('data', chunk => raw += chunk); req.on('end', () => {
        (pathname.endsWith('/send-code') ? registrations : resetRequests).push(JSON.parse(raw)); res.end('{}');
      }); return;
    }
    if (pathname.endsWith('/user/login')) {
      let raw = ''; req.on('data', chunk => raw += chunk); req.on('end', () => {
        logins.push(JSON.parse(raw)); res.statusCode = success ? 200 : 401;
        res.end(JSON.stringify(success ? { access_token: 'test-access-token', expires_at: 9999999999 } : { reason: 'identity.LOGIN_FAILED', message: '账号或密码错误' }));
      }); return;
    }
    if (pathname.endsWith('/captcha/image')) {
      imageCount++;
      const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="100" height="40"><rect width="100" height="40" fill="white"/><text x="10" y="25">1234</text></svg>';
      return res.end(JSON.stringify({ captcha_id: 'image-' + imageCount, image_base64: 'data:image/svg+xml,' + encodeURIComponent(svg), length: 4, charset: 'digit' }));
    }
    return res.end(JSON.stringify({ items: [], posts: [], banners: [], currencies: [], total: 0, name: 'ZCard Market', logo: '' }));
  }
  if (pathname === '/auth-landing') { res.setHeader('Content-Type', 'text/html'); return res.end('<h1>Login redirect destination</h1>'); }
  let file = path.join(root, pathname);
  if (!file.startsWith(root + path.sep) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) file = path.join(root, 'index.html');
  res.setHeader('Content-Type', ({ '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' })[path.extname(file)] || 'application/octet-stream');
  let content = fs.readFileSync(file);
  if (path.extname(file) === '.html') content = content.toString().replace('<head>', '<head><base href="/"><script type="application/json" id="zcard-theme-runtime">' + JSON.stringify({ key: 'classic', values: {}, capabilities: {}, branding: { name: 'ZCard Market', logo: '' }, public_config: { entries: entries() } }) + '</script>');
  res.end(content);
});
const turnstileScript = `window.__widgets = []; window.__removed = []; window.turnstile = {
  render(element, options) { const id = String(window.__widgets.length); window.__widgets.push({ id, options });
    element.innerHTML = '<div style="padding:18px;border:1px solid #ccd3dc;border-radius:6px;font:14px sans-serif">测试验证组件</div>'; return id; },
  remove(id) { window.__removed.push(id); }, reset() {}
};`;
const geetestScript = `window.__widgets = []; window.__removed = []; window.initGeetest4 = (initOptions, callback) => {
  const events = {}, id = String(window.__widgets.length); let proof = false;
  const api = { appendTo(selector) { document.querySelector(selector).innerHTML = '<button type="button">测试验证组件</button>'; setTimeout(() => events.ready?.(), 0); return api; },
    onReady(fn) { events.ready = fn; return api; }, onSuccess(fn) { events.success = fn; return api; },
    onFail(fn) { events.fail = fn; return api; }, onError(fn) { events.error = fn; return api; },
    onClose(fn) { events.close = fn; return api; }, onNextReady(fn) { events.nextReady = fn; return api; },
    showCaptcha() { events.nextReady?.(); }, getValidate() { return proof; }, destroy() { window.__removed.push(id); } };
  const options = { callback(token) { proof = { lot_number: token, captcha_output: token + '-output', pass_token: token + '-pass', gen_time: '1796083200' }; events.success?.(); events.close?.(); },
    'expired-callback'() { proof = false; events.fail?.(); } };
  window.__widgets.push({ id, options, initOptions, events }); callback(api); setTimeout(() => events.ready?.(), 0);
};`;
const widgetScript = humanProvider === 'geetest' ? geetestScript : turnstileScript;
const credential = token => humanProvider === 'geetest'
  ? JSON.stringify({ lot_number: token, captcha_output: token + '-output', pass_token: token + '-pass', gen_time: '1796083200' }) : token;
(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const base = `http://127.0.0.1:${server.address().port}`;
  const browser = await chromium.launch({ headless: true, ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : { channel: 'chrome' }) });
  const errors = [];
  async function pageFor(width, options = {}) {
    const page = await browser.newPage({ viewport: { width, height: width > 760 ? 1100 : 844 }, ignoreHTTPSErrors: true });
    page.on('pageerror', error => errors.push(error.message));
    if (!options.real) await page.route(scriptURL, route => options.scriptFailure ? route.abort() : route.fulfill({ contentType: 'text/javascript', body: widgetScript }));
    return page;
  }
  async function ready(page) {
    try { await page.waitForFunction(() => window.__widgets?.length > 0, undefined, { timeout: 10000 }); }
    catch (error) {
      await page.screenshot({ path: path.join(evidence, 'widget-not-ready.png'), fullPage: true });
      console.error('Widget not ready:', page.url(), await page.locator('body').innerText(), errors);
      throw error;
    }
  }
  async function verify(page, token = 'valid-test-token') { await page.evaluate(token => window.__widgets.at(-1).options.callback(token), token); }
  async function fill(page) { await page.getByLabel('账号', { exact: true }).fill('login-test'); await page.getByLabel('密码', { exact: true }).fill('test-password'); }
  try {
    for (const width of [320, 375, 768, 1024, 1630]) {
      const page = await pageFor(width); await page.goto(base + '/login?redirect=%2Fauth-landing'); await ready(page);
      assert.equal(await page.locator('.topbar').count(), 0); assert.equal(await page.locator('.footer').count(), 0);
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), `horizontal overflow at ${width}`);
      await fill(page);
      await page.getByRole('button', { name: '显示密码' }).click(); assert.equal(await page.getByLabel('密码', { exact: true }).getAttribute('type'), 'text');
      await page.getByRole('button', { name: '隐藏密码' }).click();
      let before = logins.length;
      await page.getByRole('button', { name: '登录', exact: true }).click(); await page.getByRole('alert').filter({ hasText: '请先完成安全验证' }).waitFor(); assert.equal(logins.length, before);
      await verify(page);
      await page.evaluate(() => window.__widgets.at(-1).options['expired-callback']());
      await page.getByRole('button', { name: '登录', exact: true }).click(); assert.equal(logins.length, before, 'expired token was submitted');
      await page.getByRole('button', { name: '重新验证', exact: true }).click();
      await page.waitForFunction(() => window.__widgets.length === 2);
      await page.evaluate(() => window.__widgets[0].options.callback('retired-token'));
      await page.getByRole('button', { name: '登录', exact: true }).click(); assert.equal(logins.length, before, 'retired widget restored a token');
      await verify(page);
      const response = page.waitForResponse(r => r.url().endsWith('/user/login'));
      await page.getByLabel('密码', { exact: true }).press('Enter'); await response;
      await page.waitForFunction(() => window.__widgets.length === 3);
      assert.equal(logins.at(-1).captcha_id, humanProvider); assert.equal(logins.at(-1).captcha_code, credential('valid-test-token'));
      assert.equal(await page.getByLabel('账号', { exact: true }).inputValue(), 'login-test');
      await page.getByRole('button', { name: '登录', exact: true }).click(); assert.equal(logins.length, before + 1, 'spent token reused after login failure');
      await page.screenshot({ path: path.join(evidence, `brand-${width}-mock.png`), fullPage: true });
      if (width === 1630) {
        success = true; await verify(page, 'redirect-token');
        await page.getByRole('button', { name: '登录', exact: true }).click(); await page.waitForURL(base + '/auth-landing');
        assert.equal(await page.evaluate(() => localStorage.getItem('zcard_token')), 'test-access-token'); success = false;
      }
      await page.close(); console.log(`brand login + verification lifecycle ${width}px: passed`);
    }
    siteKey = '';
    let page = await pageFor(375); await page.goto(base + '/login'); await page.getByText('人机验证尚未配置，请联系管理员').waitFor(); await fill(page);
    const beforeMissing = logins.length; await page.getByRole('button', { name: '登录', exact: true }).click(); assert.equal(logins.length, beforeMissing); await page.close();
    siteKey = defaultPublicKey;
    page = await pageFor(375, { scriptFailure: true }); await page.goto(base + '/login'); await page.getByText('人机验证加载失败，请重试').waitFor();
    await page.route(scriptURL, route => route.fulfill({ contentType: 'text/javascript', body: widgetScript }));
    await page.getByRole('button', { name: '重新验证', exact: true }).click(); await ready(page); await page.close();
    console.log('missing key and script failure recovery: passed');
    configUnavailable = true;
    page = await pageFor(375); await page.goto(base + '/login'); await ready(page); await fill(page);
    const beforeConfigFailure = logins.length;
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByText('请先完成安全验证', { exact: true }).waitFor();
    assert.equal(logins.length, beforeConfigFailure, 'config failure disabled verification');
    await page.close(); configUnavailable = false;
    console.log('transient config failure preserves enabled verification: passed');
    page = await pageFor(375); await page.goto(base + '/register'); await ready(page);
    page.on('dialog', dialog => dialog.accept());
    await page.getByPlaceholder('用于登录和找回密码').fill('test@example.com'); await verify(page, 'send-code-token');
    const codeResponse = page.waitForResponse(r => r.url().endsWith('/user/register/send-code'));
    await page.getByRole('button', { name: '发验证码', exact: true }).click(); await codeResponse;
    await page.waitForFunction(() => window.__widgets.length >= 2);
    assert.equal(registrations.at(-1).captcha_code, credential('send-code-token'));
    await page.getByPlaceholder('用户名', { exact: true }).fill('register-test'); await page.getByPlaceholder('至少 6 位').fill('test-password');
    await page.getByPlaceholder('6 位数字验证码').fill('123456'); await page.getByRole('button', { name: '注册', exact: true }).click();
    await page.getByText('请先完成安全验证', { exact: true }).waitFor(); await page.close();
    page = await pageFor(375); await page.goto(base + '/forgot-password'); await ready(page);
    await page.getByPlaceholder('you@example.com').fill('test@example.com'); await verify(page, 'reset-token');
    const resetResponse = page.waitForResponse(r => r.url().endsWith('/user/password/forgot'));
    await page.getByRole('button', { name: '发送验证码', exact: true }).click(); await resetResponse;
    await page.getByPlaceholder('再输入一次').waitFor(); assert.equal(resetRequests.at(-1).captcha_code, credential('reset-token'));
    await page.waitForFunction(() => window.__widgets.length >= 2);
    assert(await page.locator('.human-verification').isVisible(), 'resend step must allow fresh verification'); await page.close();
    console.log('register code consumes token; password recovery keeps fresh verification available: passed');
    page = await pageFor(375);
    const orders = [];
    await page.route('**/api/v1/storefront/orders', async route => {
      orders.push({ body: route.request().postDataJSON(), key: route.request().headers()['idempotency-key'] });
      if (orders.length === 1) return route.fulfill({ status: 400, json: { reason: 'captcha.INVALID', message: '人机验证失败或已过期，请重试' } });
      if (orders.length === 2) return route.abort('failed');
      return route.fulfill({ json: { order_no: 'turnstile-order', total_cents: 100 } });
    });
    await page.goto(base + '/product/1'); await ready(page); await verify(page, 'outer-order-token');
    await page.getByRole('button', { name: '立即购买', exact: true }).click();
    const dialog = page.getByRole('dialog'); await dialog.waitFor();
    await page.waitForFunction(() => window.__widgets.length >= 2);
    await dialog.getByRole('button', { name: '核算实际总价', exact: true }).click();
    await dialog.getByRole('button', { name: '确认金额，创建订单', exact: true }).waitFor();
    if (humanProvider === 'geetest') {
      assert(await dialog.evaluate(el => el.matches(':modal')));
      await dialog.getByRole('button', { name: '点击进行安全验证', exact: true }).click();
      assert.equal(await dialog.evaluate(el => el.matches(':modal')), false, 'vendor popup blocked behind native modal');
      await page.evaluate(() => window.__widgets.at(-1).events.close());
      assert(await dialog.evaluate(el => el.matches(':modal')), 'modal not restored on challenge close');
      await dialog.getByRole('button', { name: '点击进行安全验证', exact: true }).click();
    }
    await verify(page, 'dialog-token-1');
    if (humanProvider === 'geetest') assert(await dialog.evaluate(el => el.matches(':modal')), 'modal not restored on verification success');
    const checkoutWidgets = await page.evaluate(() => window.__widgets.length);
    await dialog.getByRole('button', { name: '确认金额，创建订单', exact: true }).click();
    await page.waitForFunction(count => window.__widgets.length > count, checkoutWidgets);
    assert.equal(orders[0].body.captcha_code, credential('dialog-token-1')); assert(orders[0].key);
    await dialog.getByRole('button', { name: '确认金额，创建订单', exact: true }).click(); assert.equal(orders.length, 1, 'spent checkout token reused');
    await verify(page, 'dialog-token-2');
    await dialog.getByRole('button', { name: '确认金额，创建订单', exact: true }).click();
    await dialog.getByRole('button', { name: '确认原下单结果', exact: true }).waitFor();
    await dialog.getByRole('button', { name: '确认原下单结果', exact: true }).click(); await page.waitForURL(base + '/payment/turnstile-order');
    assert.equal(orders.length, 3); assert.equal(orders[1].key, orders[2].key, 'uncertain retry changed idempotency key');
    assert.equal(orders[1].body.captcha_code, orders[2].body.captcha_code, 'uncertain retry changed credentials');
    assert.notEqual(orders[0].body.captcha_code, orders[1].body.captcha_code, 'definite failure did not refresh token');
    await page.close(); console.log('checkout definite failure refresh and uncertain idempotent recovery: passed');
    appearance = 'classic'; provider = 'image';
    page = await pageFor(375); await page.goto(base + '/login'); await page.locator('.captcha-img').waitFor();
    assert.equal(await page.locator('.topbar').count(), 1); await fill(page); await page.getByRole('textbox', { name: '验证码', exact: true }).fill('1234');
    const beforeImages = imageCount; const classicResponse = page.waitForResponse(r => r.url().endsWith('/user/login'));
    await page.getByRole('button', { name: '登录', exact: true }).click(); await classicResponse;
    await page.waitForFunction(() => document.querySelector('.captcha-code-input')?.value === ''); assert(imageCount > beforeImages);
    assert.equal(logins.at(-1).captcha_code, '1234'); assert(logins.at(-1).captcha_id.startsWith('image-')); await page.close();
    console.log('classic layout and legacy image captcha: passed');
    appearance = 'brand'; provider = 'turnstile';
    if (process.env.REAL_TURNSTILE === '1' && humanProvider === 'turnstile') {
      for (const width of [1630, 375, 320]) {
        page = await pageFor(width, { real: true }); await page.goto(base + '/login');
        await fill(page);
        try {
          await page.waitForFunction(() => { try { return !!window.turnstile?.getResponse?.(); } catch { return false; } }, undefined, { timeout: 25000 });
        } catch (error) {
          await page.screenshot({ path: path.join(evidence, `cloudflare-blocked-${width}.png`), fullPage: true });
          throw error;
        }
        // Official test widgets issue a dummy token. Probe through the real form,
        // then preserve the new widget for the final screenshot.
        const before = logins.length; const response = page.waitForResponse(r => r.url().endsWith('/user/login'), { timeout: 15000 });
        await page.getByRole('button', { name: '登录', exact: true }).click(); await response; assert.equal(logins.length, before + 1);
        assert(logins.at(-1).captcha_code.includes('DUMMY'), 'official test widget did not issue a dummy token');
        await page.reload();
        await page.waitForFunction(() => { try { return !!window.turnstile?.getResponse?.(); } catch { return false; } }, undefined, { timeout: 25000 });
        await page.waitForTimeout(1500); // Allow the official success animation to finish for the visual evidence.
        assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), `official widget overflow at ${width}`);
        await page.screenshot({ path: path.join(evidence, `brand-${width}-cloudflare-test.png`), fullPage: true });
        await page.close(); console.log(`official Cloudflare test widget ${width}px: passed`);
      }
    }
    assert.deepEqual(errors, []); console.log(`Evidence: ${evidence}`);
  } finally { await browser.close(); await new Promise(resolve => server.close(resolve)); }
})().catch(error => { console.error(error); server.close(); process.exitCode = 1; });
