/** Exercise the built purchase page without a live gateway, wallet or swap service. */
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');
const root = process.env.STOREFRONT_DIST || path.resolve(__dirname, '../storefront/dist');
const shop = 'https://store.example';
const help = 'https://guide.example/solana';
const cashier = 'https://gateway.example/cashier';

async function run(browser, width) {
  const context = await browser.newContext({ viewport: {width, height: 940}, serviceWorkers: 'block' });
  const page = await context.newPage();
  context.setDefaultTimeout(9000);
  const errors = [], payments = [], visits = [];
  page.on('pageerror', err => errors.push(err.message));
  let channels = [{code:'be', name:'Merchant', driver:'bepusdt'}];
  let preview = {mode:'fixed', asset:'USDC', network:'Solana'};
  let status = 'pending_payment', orders = 0, lists = 0, quotes = 0, key = 'old';
  let quoteUnavailable = false;
  let orderUnavailable = false;
  // Drive the actual poll callback without waiting for three minutes.
  await page.addInitScript(() => {
    const interval = window.setInterval;
    window.setInterval = (fn, ms, ...args) => {
      if (ms === 4000) { window.pollOrder = fn; return -1; }
      return interval(fn, ms, ...args);
    };
  });
  await context.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== shop) {
      visits.push({url:request.url(), referrer:request.headers().referer, body:request.postData()});
      return route.fulfill({contentType:'text/html',body:'<p>Fixture</p>'});
    }
    const p = url.pathname;
    if (!p.startsWith('/api/')) {
      const file = path.join(root, p);
      return route.fulfill({path:fs.existsSync(file) && fs.statSync(file).isFile() ? file : path.join(root,'index.html')});
    }
    let json = {entries:[],items:[],total:0};
    if (p.endsWith('/config')) json.entries = [{key:'site.name',value_json:'"Test shop"'}];
    if (p.endsWith('/orders/order-fixture')) {
      orders++;
      if (orderUnavailable) return route.fulfill({status:503,json:{message:'Order temporarily unavailable'}});
      json = {order_no:'order-fixture',status,total_cents:1000,currency:'CNY',
        expires_at:Math.floor(Date.now()/1000)+900,items:[{product_id:1,quantity:1}]};
    }
    if (p.endsWith('/payment/channels')) {lists++;json = {channels};}
    if (p.endsWith('/payment/quote')) {
      quotes++;
      if (quoteUnavailable) return route.fulfill({status:503,json:{message:'暂时无法计算支付金额，请重试'}});
      json = {base_cents:1000,fee_cents:50,total_cents:1050,fee_bearer:'user',channel:'be',quote_key:key,bepusdt_checkout:preview};
    }
    if (p.endsWith('/payments')) {
      payments.push(request.postDataJSON());
      if (request.postDataJSON().channel === 'balance') {
        orderUnavailable = true;
        return route.fulfill({json:{payment_id:2,type:'redirect',payload:shop+'/payment/order-fixture'}});
      }
      json = {payment_id:1,type:'redirect',payload:cashier,quote:{base_cents:1000,fee_cents:50,total_cents:1050,
        bepusdt_checkout:{expires_at:Math.floor(Date.now()/1000)+3}}};
    }
    if (p.endsWith('/wallet')) json = {available_cents:2000};
    return route.fulfill({json});
  });
  const submit = page.locator('.pay-submit');
  const ready = async () => {
    try { await page.locator('.pay-submit:enabled').waitFor(); }
    catch (e) {
      console.error({orders,lists,quotes,errors,visits,body:await page.locator('body').innerText()});
      throw e;
    }
  };
  const focus = () => page.evaluate(() => window.dispatchEvent(new Event('focus')));
  const load = async () => { await page.goto(shop+'/payment/order-fixture?pwd=private-password'); await ready(); };
  await load();
  assert.equal(await page.locator('.pay-preview a').count(),0);
  assert.match(await page.locator('.payment-total').innerText(),/10\.50 CNY/);
  await page.evaluate(async () => {for (let n=0;n<45;n++) await window.pollOrder();});
  assert(orders>=46);
  assert(await submit.isEnabled());
  assert.equal(payments.length,0);

  preview = {...preview, help_url:help, help_text:'Merchant instructions'};
  await focus();
  const link = page.getByRole('link',{name:/查看换币帮助/});
  await link.waitFor();
  assert.match(await page.locator('.pay-preview').innerText(),/Solana.*USDC/);
  assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  const before = [orders,lists,quotes];
  const [popup] = await Promise.all([context.waitForEvent('page'),link.click()]);
  await popup.waitForLoadState();
  assert.deepEqual(visits,[{url:help,referrer:undefined,body:null}]);
  assert(await popup.evaluate(()=>!window.opener));
  assert.equal(payments.length,0);
  key = 'new';
  await popup.close();
  await page.bringToFront();
  await focus();
  await ready();
  assert(orders>before[0] && lists>before[1] && quotes>before[2]);
  assert.equal(payments.length,0);
  const [gateway] = await Promise.all([context.waitForEvent('page'),submit.click()]);
  await gateway.waitForLoadState();
  assert.equal(gateway.url(),cashier);
  assert.equal(payments.length,1);
  assert.equal(payments[0].quote_key,'new');
  await gateway.close();
  await page.getByRole('button',{name:'重新打开收银台',disabled:true}).waitFor();
  assert(await page.getByRole('button',{name:'复制支付链接'}).isDisabled());

  // A misleading name or stale help data cannot opt a cashier into fixed mode.
  channels[0].name = 'USDC Solana';
  preview = {...preview,mode:'cashier'};
  await load();
  assert.equal(await page.locator('.pay-preview a').count(),0);
  assert.doesNotMatch(await page.locator('.pay-preview').innerText(),/Solana|USDC/);
  quoteUnavailable = true;
  await focus();
  await page.locator('.payment-quote-error').waitFor();
  assert(await submit.isDisabled());
  quoteUnavailable = false;
  await page.locator('.payment-quote-error button').click();
  await ready();
  channels = [];
  await focus();
  await page.locator('.pay-no-channel').waitFor();
  assert(await submit.isDisabled());
  status = 'expired';
  await focus();
  await page.getByText('订单已超时',{exact:true}).waitFor();
  assert.equal(payments.length,1);

  // Returning to an order settled in another tab must never offer a second payment.
  status = 'pending_payment';
  channels = [{code:'be',name:'Merchant',driver:'bepusdt'}];
  preview = {mode:'fixed',asset:'USDC',network:'Solana',help_url:help};
  await load();
  status = 'paid';
  await focus();
  await page.getByText('支付成功',{exact:true}).waitFor();
  assert.equal(await submit.count(),0);
  assert.equal(payments.length,1);

  // A successful wallet debit followed by a failed order read must not be resubmitted.
  await page.evaluate(() => localStorage.setItem('zcard_token','fixture'));
  channels = [{code:'balance',name:'余额支付',driver:'wallet'}];
  status = 'pending_payment';
  await load();
  await submit.click();
  await page.getByText('支付处理中',{exact:true}).waitFor();
  assert.equal(await submit.count(),0);
  orderUnavailable = false;
  status = 'paid';
  await page.getByRole('button',{name:'刷新支付状态'}).click();
  await page.getByText('支付成功',{exact:true}).waitFor();
  assert.equal(payments.length,2);
  assert.deepEqual(errors,[]);
  await context.close();
  console.log('PASS BEpusdt checkout, idle polling, help privacy, refreshed confirmation and closed order',width);
}

(async () => {
  const browser = await chromium.launch({headless:true,executablePath:process.env.CHROME_PATH});
  try {for (const width of [1200,375]) await run(browser,width);}
  finally {await browser.close();}
})().catch(e => {console.error(e); process.exitCode=1;});
