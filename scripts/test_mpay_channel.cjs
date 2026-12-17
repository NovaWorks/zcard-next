// Built Admin and Storefront with local API fixtures. No merchant connection.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path'), http = require('node:http');
const admin = process.env.ADMIN_DIST || path.resolve(__dirname, '../admin/dist');
const shop = process.env.STORE_DIST || path.resolve(__dirname, '../storefront/dist');
const server = http.createServer((req,res) => {
  const url = new URL(req.url, 'http://localhost');
  const root = url.pathname.startsWith('/admin/') ? admin : shop;
  let file = path.join(root, url.pathname.replace(/^\/admin\//,'/'));
  if (!fs.existsSync(file) || fs.statSync(file).isDirectory()) file = path.join(root, 'index.html');
  res.setHeader('Content-Type', ({'.html':'text/html','.js':'application/javascript','.css':'text/css','.svg':'image/svg+xml'})[path.extname(file)] || 'application/octet-stream');
  if (root === shop && file.endsWith('.html')) {
    const runtime = {key:'classic',values:{},capabilities:{cart:true},branding:{name:'测试商城'},public_config:{entries:[{key:'site.name',value_json:'"测试商城"'}]}};
    return res.end(fs.readFileSync(file,'utf8').replace('<head>', '<head><script type="application/json" id="zcard-theme-runtime">'+JSON.stringify(runtime)+'</script>'));
  }
  res.end(fs.readFileSync(file));
});
const gateway = 'https://pay.example.com/submit.php';
const driver = { code:'mpay', name:'MPAY 码支付', fields:[
  {key:'api_url',label:'网关地址',type:'text',required:true},
  {key:'pid',label:'应用 PID',type:'text',required:true},
  {key:'key',label:'应用 KEY',type:'password',required:true,sensitive:true},
]};
async function check(browser, width, base) {
  const context = await browser.newContext({viewport:{width,height:960}});
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors=[], posts=[];
  page.on('pageerror',e=>errors.push(e.message));
  await page.addInitScript(()=>{
    localStorage.setItem('token',JSON.stringify('local-test'));
    localStorage.setItem('zcard_token','local-test');
  });
  let channel, saved;
  await context.route('**/*',async route=>{
    const r=route.request(), url=new URL(r.url()), p=url.pathname;
    if (r.url()===gateway) {
      posts.push([r.method(),r.postData()]);
      return route.fulfill({contentType:'text/html',body:'fixture'});
    }
    if (url.origin!==base) return route.abort(); // keep optional icon CDNs offline
    if (!p.startsWith('/api/')) return route.continue();
    let data={items:[],entries:[],orders:[],total:0};
    if (p.endsWith('/auth/profile')) data={admin:{id:1,username:'fixture'},permissions:['*']};
    if (p.endsWith('/payment/drivers')) data={drivers:[driver]};
    if (p.endsWith('/admin/payment/channels')) {
      if(r.method()==='POST') data=channel={...r.postDataJSON(),id:42};
      else data={channels:channel?[channel]:[]};
    }
    if (p.endsWith('/admin/payment/channels/42')) {
      saved=r.postDataJSON();
      Object.assign(channel,saved,{config_json:'{"pid":"1001","key":"****","api_url":"https://pay.example.com"}',configured_fields:['api_url','pid','key']});
      data=channel;
    }
    if (p.endsWith('/me')) data={id:1,username:'test'};
    if (p.endsWith('/wallet')) data={available_cents:1000};
    if (p.endsWith('/supplier/accounts')) data={accounts:[{id:19,status:'approved',name:'fixture',balance_cache:0}]};
    if (p.endsWith('/storefront/payment/channels')) data={channels:[{name:'MPAY',driver:'mpay',code:'mpay',methods:[{code:'wxpay',name:'微信支付'}]}]};
    if (p.endsWith('/orders/mpay-test')) data={order_no:'mpay-test',status:'pending_payment',total_cents:10000,items:[{product_id:1,quantity:1,product_name:'fixture'}],expires_at:Math.floor(Date.now()/1000)+600};
    if (p.endsWith('/payment/quote')) data={base_cents:10000,fee_cents:0,total_cents:10000,quote_key:'fixture',channel:'mpay',method:'wxpay'};
    if (p.endsWith('/payments') || p.endsWith('/recharge')) {
      const input=r.postDataJSON();
      assert.equal(input.channel,'mpay'); assert.equal(input.method,'wxpay');
      data={type:'params',payload:JSON.stringify({url:gateway,method:'POST',params:{pid:'1001',type:'wxpay',sign:'test-sign',name:'订单 A+B',money:'100.00',notify_url:base+'/payments/callback/mpay?channel_id=42'}})};
    }
    return route.fulfill({json:data});
  });
  try {
    await page.goto(base+'/admin/payment-channel');
    await page.getByRole('button',{name:'添加渠道',exact:true}).click();
    const add=page.locator('.n-modal').filter({hasText:'添加支付渠道'});
    await add.getByRole('checkbox').filter({hasText:'MPAY'}).click();
    await add.getByRole('button',{name:/添加所选/}).click();
    const config=page.locator('.n-modal').filter({hasText:/配置「MPAY/});
    await config.waitFor();
    const field=label=>config.locator('.n-form-item').filter({has:page.locator('.n-form-item-label',{hasText:label})}).locator('input');
    await field('网关地址').fill('https://pay.example.com');
    await field('应用 PID').fill('1001');
    await field('应用 KEY').fill('test-key');
    assert.equal(await field('应用 KEY').getAttribute('type'),'password');
    assert.deepEqual(JSON.parse(channel.methods_json).map(m=>m.code),['alipay','wxpay','unionpay','bank']);
    await config.getByText('wxpay',{exact:true}).locator('..').locator('..').getByRole('switch').first().click();
    const box=await config.boundingBox();
    assert(box.x>=0 && box.x+box.width<=width+1);
    await config.getByRole('button',{name:'保存',exact:true}).click();
    await config.waitFor({state:'hidden'});
    assert.deepEqual(JSON.parse(saved.methods_json).filter(m=>m.enabled).map(m=>m.params.type),['wxpay']);
    assert.equal(JSON.parse(saved.config_json).pid,'1001');
    await page.getByRole('button',{name:'配置',exact:true}).click();
    await config.waitFor();
    assert.equal(await field('应用 KEY').count(),0);
    await config.getByRole('button',{name:'更换应用 KEY'}).click();
    await field('应用 KEY').fill('discard-this-draft');
    await config.getByRole('button',{name:'取消更换'}).click();
    await config.getByRole('button',{name:'保存',exact:true}).click();
    await config.waitFor({state:'hidden'});
    assert.equal('key' in JSON.parse(saved.config_json),false);
    const submit=async selector=>{
      const [popup]=await Promise.all([page.waitForEvent('popup'),page.locator(selector).click()]);
      await popup.waitForLoadState(); await popup.close();
      const [method, body]=posts.at(-1);
      assert.equal(method,'POST');
      const params=new URLSearchParams(body);
      assert.equal(params.get('name'),'订单 A+B');assert.equal(params.get('sign'),'test-sign');
      assert.equal(params.has('key'),false);
      assert.equal(params.get('notify_url'),base+'/payments/callback/mpay?channel_id=42');
      await page.getByText(/按 MPAY 收银台|shown by MPAY/).first().waitFor();
    };
    await page.goto(base+'/payment/mpay-test?pwd=fixture');
    await submit('.pay-submit');
    await submit('.pay-btn-row button:first-child');
    assert.deepEqual(posts[0],posts[1]);
    await page.goto(base+'/member?tab=recharge&sign=other&trade_status=TRADE_SUCCESS&out_trade_no=ZP0123');
    await page.locator('.rc-custom input').fill('100');
    assert.equal(new URL(page.url()).searchParams.get('sign'),'other');
    await submit('.rc-submit');
    await page.goto(base+'/member?tab=supplier&sign=test&sign_type=MD5&trade_status=TRADE_SUCCESS&trade_no=P2026121700000000001&out_trade_no=ZP'+'a'.repeat(30));
    await page.locator('.account-item button.btn').first().click();
    assert.equal(new URL(page.url()).search,'?tab=supplier');
    await page.locator('.tier-card.custom').click();
    await page.locator('.custom-input input').fill('100');
    await page.locator('.recharge-submit').click();
    await submit('button:has-text("跳转收银台")');
    assert.equal(posts.length,4);assert.deepEqual(errors,[]);
    console.log('PASS MPAY admin, purchase, reopen, member and supplier',width);
  } catch(e) {
    console.error(errors,page.url(),(await page.locator('body').innerText()).slice(-400)); throw e;
  } finally {await context.close();}
}
(async()=>{
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const browser=await chromium.launch({headless:true,...(process.env.CHROME_PATH?{executablePath:process.env.CHROME_PATH}:{})});
  try {for (const width of [1440,390]) await check(browser,width,'http://127.0.0.1:'+server.address().port);}
  finally{await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;}).finally(()=>server.close());
