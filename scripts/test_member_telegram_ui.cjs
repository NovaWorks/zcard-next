/** Isolated settings regression. Telegram and all admin APIs are mocked. */
const { chromium, expect } = require(process.env.PLAYWRIGHT_MODULE || 'playwright/test');
const fs = require('node:fs');
const path = require('node:path');
const http = require('node:http');
const assert = require('node:assert/strict');
const root = process.env.ZCARD_ADMIN_DIST || path.resolve(__dirname, '../admin/dist');
const screenDir = process.env.ZCARD_SCREEN_DIR || '/tmp';
fs.mkdirSync(screenDir, { recursive: true });
const server = http.createServer((req, res) => {
  let file = path.join(root, new URL(req.url, 'http://local').pathname.replace(/^\/admin\/?/, ''));
  if (!fs.existsSync(file) || fs.statSync(file).isDirectory()) file = path.join(root, 'index.html');
  res.setHeader('Content-Type', ({ '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' })[path.extname(file)] || 'application/octet-stream');
  res.end(fs.readFileSync(file));
});

(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN });
  try {
    for (const width of [390, 1440]) {
      const page = await browser.newPage({ viewport: { width, height: 1000 } });
      const errors = [];
      let saves = 0, tests = 0;
      page.on('pageerror', error => errors.push(error.message));
      await page.addInitScript(() => {
        localStorage.setItem('token', JSON.stringify('fixture'));
        localStorage.setItem('refreshToken', JSON.stringify('fixture'));
      });
      const values = {
        telegram_enabled: true, telegram_order_enabled: false, telegram_low_stock_enabled: false,
        telegram_ticket_enabled: false, telegram_register_enabled: false, telegram_recharge_enabled: false,
        telegram_bot_token: '****', telegram_targets: [{ chat_id: '-10011', topic_id: 7 }], telegram_events: ['order.paid'],
      };
      await page.route('**/api/v1/**', async route => {
        const url = new URL(route.request().url()), api = url.pathname;
        let data = { items: [], total: 0 };
        if (api.endsWith('/auth/profile')) data = { admin: { id: 1, username: 'test' }, permissions: ['*'] };
        if (api.endsWith('/settings')) {
          if (route.request().method() === 'PUT') {
            const body = route.request().postDataJSON();
            const items = body.items || body.values || body;
            assert.ok(Array.isArray(items));
            assert.ok(!items.some(item => item.key === 'telegram_bot_token'), 'saved token must be retained');
            for (const item of items) values[item.key] = JSON.parse(item.value_json);
            saves++;
            data = { updated: items.length };
          } else data = { items: url.searchParams.get('group') === 'notify'
            ? Object.entries(values).map(([key, value]) => ({ group: 'notify', key, value_json: JSON.stringify(value), secret: key === 'telegram_bot_token' })) : [] };
        }
        if (api.endsWith('/notify/telegram/test')) { tests++; data = { log_ids: [] }; }
        if (api.endsWith('/notify/logs')) data = { logs: [], total: 0 };
        await route.fulfill({ json: data });
      });
      const open = async () => {
        await page.goto(`http://127.0.0.1:${server.address().port}/admin/settings`);
        await page.getByText('工单 / TG通知', { exact: true }).click();
        await expect(page.getByRole('switch', { name: '新会员注册通知', exact: true })).toBeVisible();
      };
      await open();
      const registration = page.getByRole('switch', { name: '新会员注册通知', exact: true });
      const recharge = page.getByRole('switch', { name: '会员充值到账通知', exact: true });
      const supply = page.getByRole('switch', { name: '供货账户充值到账通知', exact: true });
      const save = page.getByRole('button', { name: '保存 TG 配置', exact: true });
      const test = page.getByRole('button', { name: '测试 -10011 · Topic 7', exact: true });
      await expect(registration).not.toBeChecked();
      await expect(recharge).not.toBeChecked();
      await expect(supply).not.toBeChecked();
      await expect(test).toBeDisabled();
      await registration.click();
      await expect(save).toBeEnabled();
      await expect(test).toBeDisabled();
      await save.click();
      await expect.poll(() => saves).toBe(1);
      assert.equal(values.telegram_register_enabled, true);
      assert.equal(values.telegram_recharge_enabled, false);
      await expect(test).toBeEnabled();
      assert.equal(tests, 0);
      await test.click();
      await expect.poll(() => tests).toBe(1);
      // Recharge works by itself; order/ticket/stock flags stay off.
      await registration.click();
      await recharge.click();
      await save.click();
      await expect.poll(() => saves).toBe(2);
      await expect(test).toBeEnabled();
      await open();
      await expect(registration).not.toBeChecked();
      await expect(recharge).toBeChecked();
      for (const flag of ['telegram_order_enabled', 'telegram_ticket_enabled', 'telegram_low_stock_enabled']) assert.equal(values[flag], false);
      assert.deepEqual(values.telegram_targets, [{ chat_id: '-10011', topic_id: 7 }]);
      await expect(supply).not.toBeChecked();
      await recharge.click();
      await supply.click();
      await page.getByLabel('Chat ID 1', { exact: true }).locator('input').fill('@Finance_Channel');
      await page.getByLabel('Topic ID 1', { exact: true }).locator('input').fill('');
      await save.click();
      await expect.poll(() => saves).toBe(3);
      assert.equal(values.telegram_supply_recharge_enabled, true);
      assert.equal(values.telegram_recharge_enabled, false);
      assert.deepEqual(values.telegram_targets, [{ chat_id: '@finance_channel', topic_id: 0 }]);
      await open();
      await expect(supply).toBeChecked();
      await expect(recharge).not.toBeChecked();
      await expect(page.getByRole('button', { name: '测试 @finance_channel · 默认位置', exact: true })).toBeEnabled();
      const review = page.getByRole('switch', { name: '充值异常复核通知', exact: true });
      await expect(review).not.toBeChecked();
      await supply.click();
      await review.click();
      await save.click();
      await expect.poll(() => saves).toBe(4);
      await open();
      await expect(review).toBeChecked();
      await expect(supply).not.toBeChecked();
      await expect(page.getByRole('button', { name: '测试 @finance_channel · 默认位置', exact: true })).toBeEnabled();
      await page.screenshot({ path: `${screenDir}/member-telegram-${width}.png`, fullPage: true });
      // Invalid destinations cannot be saved when the new switches are on.
      await page.getByPlaceholder('例如 -1001234567890', { exact: true }).fill('');
      await expect(save).toBeDisabled();
      assert.equal(tests, 1, 'editing/saving must never send a message');
      assert.deepEqual(errors, []);
      await page.close();
      console.log(`PASS member switches, save/reload, independent test gate, destination validation width=${width}`);
    }
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; }).finally(() => server.close());
