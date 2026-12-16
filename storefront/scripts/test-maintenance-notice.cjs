// 运行前构建商城，所有请求均由本地测试数据应答。
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const assert = require('node:assert/strict');
const path = require('node:path');
const dist = process.env.STOREFRONT_DIST || path.resolve(__dirname, '../dist');

async function check(browser, style, frequency, article = false) {
  const page = await browser.newPage();
  const config = {
    'site.name': 'Test', 'ops.maintenance': true, 'ops.maintenance_style': style,
    'ops.maintenance_modal_freq': frequency, 'ops.announcement': article ? '' : 'ordinary',
  };
  await page.route('**/*', route => {
    const url = new URL(route.request().url());
    const p = url.pathname;
    if (url.hostname !== 'shop.test') return route.abort();
    if (p === '/') return route.fulfill({ path: path.join(dist, 'index.html') });
    if (p.startsWith('/assets/')) return route.fulfill({ path: path.join(dist, p) });
    if (p === '/api/v1/storefront/config') {
      const entries = Object.entries(config).map(([key, value]) => ({ key, value_json: JSON.stringify(value) }));
      return route.fulfill({ json: { entries } });
    }
    if (p.endsWith('/posts/test')) return route.fulfill({ json: { content: 'ordinary' } });
    if (p.startsWith('/api/')) return route.fulfill({ json: {
      items: [], categories: [], posts: article ? [{ slug: 'test', title: 'test' }] : [], total: 0,
    } });
    return route.abort();
  });

  const shown = () => page.evaluate(() => sessionStorage.getItem('zc_notice_shown'));
  const reload = () => page.reload({ waitUntil: 'networkidle' });
  await page.goto('http://shop.test/', { waitUntil: 'networkidle' });
  assert.equal(await page.locator(style === 'modal' ? '.maint-overlay' : '.maint-banner').count(), 1);
  assert.equal(await page.locator('.notice-mask').count(), 0);
  if (style === 'modal') await page.locator('.maint-btn').click();
  assert.equal(await page.locator('.notice-mask').count(), 0);
  assert.equal(await shown(), null);
  if (frequency === 'daily') {
    await reload();
    assert.equal(await page.locator('.maint-overlay, .notice-mask').count(), 0);
    assert.equal(await shown(), null);
  }
  await page.locator('.nav-horn').click();
  assert.equal(await page.locator('.notice-content').innerText(), 'ordinary');
  await page.locator('.notice-close').click();
  assert.equal(await shown(), null);

  config['ops.maintenance'] = false;
  await reload();
  assert.equal(await page.locator('.notice-mask').count(), 1);
  assert.equal(await shown(), '1');
  await reload();
  assert.equal(await page.locator('.notice-mask').count(), 0);
  await page.close();
}

(async () => {
  const browser = await chromium.launch({ channel: process.env.CHROME_CHANNEL || undefined });
  try {
    await Promise.all([check(browser, 'modal', 'every'), check(browser, 'modal', 'daily'), check(browser, 'banner', 'every', true)]);
    console.log('维护公告与普通公告回归通过');
  } finally {
    await browser.close();
  }
})().catch(err => { console.error(err); process.exitCode = 1; });
