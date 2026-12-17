/** Build admin first. No real Telegram messages are sent. */
const {chromium,expect}=require(process.env.PLAYWRIGHT_MODULE||'@playwright/test');
const fs=require('node:fs'),path=require('node:path'),http=require('node:http'),assert=require('node:assert/strict');
const root=process.env.ZCARD_ADMIN_DIST||path.resolve(__dirname,'../admin/dist');
const server=http.createServer((req,res)=>{let file=path.join(root,new URL(req.url,'http://local').pathname.replace(/^\/admin\/?/,''));if(!fs.existsSync(file)||fs.statSync(file).isDirectory())file=path.join(root,'index.html');res.setHeader('Content-Type',({'.html':'text/html','.js':'text/javascript','.css':'text/css'})[path.extname(file)]||'application/octet-stream');res.end(fs.readFileSync(file));});
(async()=>{await new Promise(r=>server.listen(0,'127.0.0.1',r));const browser=await chromium.launch({executablePath:process.env.CHROME_BIN});try{
 for(const width of [390,1440]){
  const page=await browser.newPage({viewport:{width,height:1000}});const errors=[];let tests=0,retries=0;const saves=[];
  page.on('pageerror',e=>errors.push(e.message));await page.addInitScript(()=>{localStorage.setItem('token',JSON.stringify('fixture'));localStorage.setItem('refreshToken',JSON.stringify('fixture'));});
  const settings = {
    telegram_enabled: true, telegram_order_enabled: true, telegram_events: ['order.paid'],
    telegram_targets: [{ chat_id: '123', topic_id: 0 }], telegram_bot_token: '',
  };
  await page.route('**/api/v1/**',async route=>{const u=new URL(route.request().url()),p=u.pathname;let data={items:[],total:0};
   if(p.endsWith('/auth/profile'))data={admin:{id:1,username:'test'},permissions:['*']};
   if (p.endsWith('/settings')) {
     if (route.request().method() === 'PUT') {
       const payload = route.request().postDataJSON().items;
       const changes = Object.fromEntries(payload.map(item => [item.key, JSON.parse(item.value_json)]));
       saves.push(changes);
       Object.assign(settings, changes);
       if (settings.telegram_bot_token) settings.telegram_bot_token = '****';
       data = { updated: payload.length };
     } else if (u.searchParams.get('group') === 'notify') {
       data = { items: Object.entries(settings).map(([key, value]) => ({
         group: 'notify', key, value_json: JSON.stringify(value), secret: key === 'telegram_bot_token',
       })) };
     }
   }
   if(p.endsWith('/notify/telegram/test')){tests++;data={};}
   if(p.endsWith('/notify/logs')){assert.equal(u.searchParams.get('channel'),'telegram');data={logs:[{id:1,subject:'订单付款成功',recipient:'123',status:'failed',retryable:true,attempts:2,error_message:'Telegram (403): blocked'}],total:1};}
   if(p.endsWith('/logs/1/resend')){retries++;data={};}
   await route.fulfill({json:data});
  });
  const button = name => page.getByRole('button', { name, exact: true });
  const open = async () => {
    await page.goto(`http://127.0.0.1:${server.address().port}/admin/settings`);
    await page.getByText('工单 / TG通知', { exact: true }).click();
  };
  const save = button('保存 TG 配置');
  const test = button('测试 123 · 默认位置');
  const edit = button('更换 Bot Token');
  const input = page.locator('input[aria-label="Bot Token"]');
  const token = '123456:fixture_token_0123456789';
  await open();
  await button('填写 Bot Token').click();
  await expect(input).toHaveAttribute('autocomplete', 'new-password');
  await input.fill(' ' + token + ' ');
  await save.click();
  await expect(edit).toBeVisible();
  assert.equal(saves[0].telegram_bot_token, token);
  await expect(input).toHaveCount(0);
  await page.getByText('站点基础', { exact: true }).click();
  await page.getByText('工单 / TG通知', { exact: true }).click();
  await expect(edit).toBeVisible();
  await expect(page.locator('.tg-form input[type=password]')).toHaveCount(0);
  await expect(save).toBeDisabled();
  await expect(test).toBeEnabled();
  await edit.click();
  await expect(input).toHaveValue('');
  await input.fill('fixture-login-password');
  await expect(page.getByText(/Token 格式不正确/).first()).toBeVisible();
  await expect(save).toBeDisabled();
  await expect(test).toBeDisabled();
  await page.locator('.tg-token-editor').getByRole('button', { name: '取消' }).click();
  await expect(test).toBeEnabled();
  await expect(page.getByText(/Token 格式不正确/)).toHaveCount(0);
  await expect(save).toBeDisabled();
  assert.equal(saves.length, 1);
  assert.equal(tests, 0);
  await test.click();
  await expect(page.getByText('Telegram (403): blocked', { exact: true })).toBeVisible();
  await expect.poll(() => tests).toBe(1);
  await button('重试原接收位置').click();
  await expect.poll(() => retries).toBe(1);
  await page.getByPlaceholder('例如 -1001234567890').fill('456');
  await expect(test).toBeDisabled();
  await save.click();
  await expect(button('测试 456 · 默认位置')).toBeEnabled();
  assert.equal(saves.length, 2);
  assert.ok(!('telegram_bot_token' in saves[1]));
  await edit.click();
  await input.fill(token + '_replacement');
  await save.click();
  await expect(edit).toBeVisible();
  assert.equal(saves[2].telegram_bot_token, token + '_replacement');
  await open();
  await expect(edit).toBeVisible();
  await expect(page.locator('.tg-form input[type=password]')).toHaveCount(0);
  await expect(button('测试 456 · 默认位置')).toBeEnabled();
  await expect(save).toBeDisabled();
  assert.equal(saves.length, 3);
  await edit.evaluate(el => el.scrollIntoView({ block: 'center' }));
  assert.deepEqual(errors,[]);await page.screenshot({path:`${process.env.ZCARD_SCREEN_DIR || '/tmp'}/zcard-telegram-${width}.png`,fullPage:true});await page.close();console.log(`PASS Telegram configuration, explicit test, logs, retry width=${width}`);
 }
}finally{await browser.close();server.close();}})().catch(e=>{console.error(e);server.close();process.exitCode=1});
