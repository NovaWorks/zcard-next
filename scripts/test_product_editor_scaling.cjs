// Production admin bundle regression. All API responses use local fixtures.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromium, expect } = require(process.env.PLAYWRIGHT_MODULE || '@playwright/test');

const root = process.env.ZCARD_ADMIN_DIST || path.resolve(__dirname, '../admin/dist');
const contentTypes = { '.html': 'text/html', '.js': 'application/javascript', '.css': 'text/css' };
const server = http.createServer((req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  const file = path.join(root, pathname.startsWith('/admin/assets/') ? pathname.slice(7) : 'index.html');
  if (!fs.existsSync(file)) {
    res.writeHead(404).end();
    return;
  }
  res.setHeader('Content-Type', contentTypes[path.extname(file)] || 'application/octet-stream');
  res.end(fs.readFileSync(file));
});

const description = '<table><tbody>' + Array.from({ length: 250 }, (_, i) =>
  `<tr><td>说明 ${i + 1}</td><td>在售</td></tr>`,
).join('') + '</tbody></table>';
const product = {
  id: 1, name: '多规格商品', description, price_cents: 1000, stock_type: 'card',
  fulfillment_mode: 'auto', manual_stock: -1, stock_visible: true, dedup: true, status: 1,
};
const skus = Array.from({ length: 5000 }, (_, i) => ({
  id: i + 1, name: `规格 ${i + 1}`, price_cents: 1000, spec_values: { 档位: String(i + 1) },
}));

async function openProduct(browser, missingEditor = false) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 } });
  const requests = [], writes = [], errors = [], editorLoads = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(() => {
    localStorage.setItem('token', JSON.stringify('fixture'));
    localStorage.setItem('refreshToken', JSON.stringify('fixture'));
  });
  await page.route('**/*', async route => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname;
    if (url.hostname !== '127.0.0.1') return route.fulfill({ body: '' });
    if (/\/rich-editor-impl-[^/]+\.js$/.test(p)) {
      editorLoads.push(p);
      if (missingEditor) return route.fulfill({ status: 404, body: 'missing editor chunk' });
    }
    if (!p.startsWith('/api/v1/')) return route.continue();
    requests.push(p);
    if (req.method() === 'PUT') writes.push({ path: p, body: req.postDataJSON() });
    let data = { items: [], total: 0, categories: [], controls: [], connections: [] };
    if (p.endsWith('/auth/profile')) data = { admin: { id: 1, username: 'fixture' }, permissions: ['*'] };
    if (p.endsWith('/products')) data = { products: [product], total: 1 };
    if (p.endsWith('/products/1')) data = product;
    if (p.endsWith('/products/1/skus')) data = { skus };
    return route.fulfill({ json: data });
  });

  await page.goto(`http://127.0.0.1:${server.address().port}/admin/product`);
  await page.getByRole('button', { name: '编辑', exact: true }).click();
  const modal = page.locator('.n-modal').filter({ hasText: '编辑商品' });
  return { page, modal, requests, writes, errors, editorLoads };
}

(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await chromium.launch({
    headless: true,
    ...(process.env.CHROME_PATH ? { executablePath: process.env.CHROME_PATH } : {}),
  });
  try {
    const { page, modal, requests, writes, errors, editorLoads } = await openProduct(browser);
    assert.equal(editorLoads.length, 0);
    const detail = modal.getByText('图片与详情', { exact: true });
    const specs = modal.getByText('规格与控件', { exact: true });
    const editor = modal.locator('[data-slate-editor]');
    await detail.click();
    await expect(editor.getByText('说明 250', { exact: true })).toBeVisible();
    await expect(modal.locator('.n-data-table tbody tr')).toHaveCount(0);
    assert.equal(requests.filter(p => /\/products\/1\/(skus|controls)$/.test(p)).length, 0);

    await specs.click();
    const skuRows = modal.locator('.n-data-table tbody tr');
    await expect(skuRows).toHaveCount(50);
    await skuRows.first().getByPlaceholder('如：月卡').fill('首个规格草稿');
    const pagination = modal.locator('.n-pagination');
    await pagination.getByText('2', { exact: true }).click();
    await expect(skuRows.first().getByPlaceholder('如：月卡')).toHaveValue('规格 51');
    await skuRows.first().getByPlaceholder('如：月卡').fill('第 51 个规格草稿');

    await detail.click();
    await expect(editor.getByText('说明 250', { exact: true })).toBeVisible();
    await specs.click();
    await expect(skuRows.first().getByPlaceholder('如：月卡')).toHaveValue('第 51 个规格草稿');
    await pagination.getByText('1', { exact: true }).click();
    await expect(skuRows.first().getByPlaceholder('如：月卡')).toHaveValue('首个规格草稿');
    assert.equal(requests.filter(p => p.endsWith('/products/1/skus')).length, 1);
    await detail.click();
    await modal.getByRole('button', { name: '保存', exact: true }).click();
    await expect(modal).toBeHidden();
    assert.deepEqual(writes.map(write => write.path), [
      '/api/v1/admin/skus/1', '/api/v1/admin/skus/51', '/api/v1/admin/products/1',
    ]);
    assert.equal(writes[0].body.name, '首个规格草稿');
    assert.equal(writes[1].body.name, '第 51 个规格草稿');
    assert.equal(writes[2].body.description, description);
    assert.deepEqual(errors, []);
    await page.close();

    const fallback = await openProduct(browser, true);
    await fallback.modal.getByPlaceholder('请输入商品名称').fill('保留未保存的名称');
    await fallback.modal.getByText('图片与详情', { exact: true }).click();
    const html = fallback.modal.getByRole('textbox', { name: 'HTML 源码' });
    await expect(html).toHaveValue(description);
    await expect(fallback.page.getByText('页面显示异常，请重试或切换其他菜单。')).toHaveCount(0);
    assert(fallback.editorLoads.length > 0);
    await fallback.page.getByRole('button', { name: '暂不刷新' }).click();
    await html.fill('<p>故障后继续编辑商品介绍</p>');
    await fallback.modal.getByRole('button', { name: '保存', exact: true }).click();
    await expect(fallback.modal).toBeHidden();
    assert.equal(fallback.writes.length, 1);
    assert.equal(fallback.writes[0].body.name, '保留未保存的名称');
    assert.equal(fallback.writes[0].body.description, '<p>故障后继续编辑商品介绍</p>');
    assert.deepEqual(fallback.errors, []);
    await fallback.page.close();
    console.log('PASS 5000 SKUs, deferred requests, page and step drafts, long HTML table, editor chunk fallback and save');
  } finally {
    await browser.close();
    server.close();
  }
})().catch(error => {
  console.error(error);
  server.close();
  process.exitCode = 1;
});
