// Build admin first. Local API fixtures only; no provider key or live purchase.
// 覆盖：插件渠道驱动的凭据表单、驱动状态提示、受限入口禁用；切换驱动清空凭据草稿；
// 驱动列表取不到时的提示；插件页对包缺失驱动的影响范围入口、原因文案与停用确认里的渠道数。
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path'), http = require('node:http');
const { chromium, expect } = require(process.env.PLAYWRIGHT_MODULE || '@playwright/test');
const root = path.resolve(__dirname, '../admin/dist');
const server = http.createServer((req, res) => {
 let file = path.join(root, new URL(req.url, 'http://localhost').pathname.replace(/^\/admin\/?/, ''));
 if (!fs.existsSync(file) || fs.statSync(file).isDirectory()) file = path.join(root, 'index.html');
 res.setHeader('Content-Type', ({'.html':'text/html','.js':'application/javascript','.css':'text/css'})[path.extname(file)] || 'application/octet-stream');
 res.end(fs.readFileSync(file));
});
const drivers = [
 {plugin_id:'dujiao-driver',version:'0.1.0',state:'active',reason:'',spec:{displayName:'独角数卡',instructions:'填写上游后台生成的 API Key 与 API Secret。',credentials:[
  {key:'api_key',label:'API Key',secret:false,required:true},{key:'api_secret',label:'API Secret',secret:true,required:true}],optional:['categories','callback']}},
 {plugin_id:'revoked-driver',version:'0.2.0',state:'blocked',reason:'security_revoked',spec:{displayName:'吊销驱动',instructions:'',credentials:[],optional:[]}},
 // 安装包缺失但仍有渠道在用：后端以阻断、package_missing 列出，没有清单信息。
 {plugin_id:'missing-driver',version:'',state:'blocked',reason:'package_missing',spec:{displayName:'',instructions:'',credentials:[],optional:[]}},
];
const baseRow = {status:'active',base_url:'https://up.example.com',exchange_rate:1,price_markup_percent:0,price_markup_amount:0,price_rounding_mode:'none',auto_sync_price:true,stock_mode:'real',settings:'{}'};
(async () => {
 await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
 const browser = await chromium.launch({headless:true,...(process.env.CHROME_PATH ? {executablePath:process.env.CHROME_PATH} : {})});
 try {
  for (const width of [1440, 390]) {
   const page = await browser.newPage({viewport:{width,height:1000}}); page.setDefaultTimeout(12000);
   const errors = [], writes = [], pings = []; let created;
   page.on('pageerror', e => errors.push(e.message));
   await page.addInitScript(() => {localStorage.setItem('token',JSON.stringify('local-test'));localStorage.setItem('refreshToken',JSON.stringify('local-refresh'));});
   await page.route('**/api/v1/**', async route => {
    const req = route.request(), p = new URL(req.url()).pathname;
    let data = {items:[],entries:[],total:0,connections:[],tasks:[],categories:[],products:[],pending:{}};
    if (p.endsWith('/auth/profile')) data = {admin:{id:1,username:'local-test'},permissions:['*']};
    if (p.endsWith('/plugins/drivers')) data = {drivers};
    if (p.endsWith('/supply/connections')) {
     if (req.method() === 'POST') {const body=req.postDataJSON();writes.push(body);created={...baseRow,...body,id:13};data=created;}
     else {const rows=[{...baseRow,id:11,name:'吊销渠道',driver:'plugin:revoked-driver'},{...baseRow,id:12,name:'遗失渠道',driver:'plugin:gone-driver'},{...baseRow,id:14,name:'缺包渠道',driver:'plugin:missing-driver'},...(created?[created]:[])];data={connections:rows,total:rows.length};}
    }
    if (/\/supply\/connections\/\d+\/ping$/.test(p)) {pings.push(p);data={ok:true,site_name:'x',balance_cents:-1};}
    await route.fulfill({json:data});
   });
   await page.goto(`http://127.0.0.1:${server.address().port}/admin/channel`);

   // 1. 受限与未安装的插件渠道：显示原因，测试连接/导入/同步入口禁用
   const revoked = page.locator('.n-data-table-tr').filter({hasText:'吊销渠道'});
   const gone = page.locator('.n-data-table-tr').filter({hasText:'遗失渠道'});
   await expect(revoked).toContainText('插件因安全原因被停止执行');
   await expect(gone).toContainText('插件未安装');
   // 包缺失的驱动显示真实原因，不是“未安装”。
   const missing = page.locator('.n-data-table-tr').filter({hasText:'缺包渠道'});
   await expect(missing).toContainText('插件安装包缺失');
   await expect(missing).not.toContainText('插件未安装');
   if (width === 390) {
    for (const row of [revoked, gone]) {
     await row.getByRole('button',{name:'操作 ▾',exact:true}).click();
     for (const label of ['测试连接','导入商品'])
      await expect(page.locator('.n-dropdown-option-body--disabled').filter({hasText:new RegExp(`^${label}$`)}).first()).toBeVisible();
     await page.keyboard.press('Escape');
     await page.mouse.click(5, 5);
    }
   } else {
    await expect(gone).toContainText('插件未安装（gone-driver）');
    await expect(revoked).toContainText('吊销驱动（插件）');
    for (const row of [revoked, gone])
     for (const name of ['测试','导入商品','同步 ▾']) await expect(row.getByRole('button',{name,exact:true})).toBeDisabled();
   }
   assert.equal(pings.length,0);

   // 2. 新增：下拉里有“插件渠道”分组，只有 active 的驱动可选
   await page.getByRole('button',{name:'新增渠道',exact:true}).click();
   const dialog=page.locator('.n-modal').filter({hasText:'新增渠道'});
   await dialog.getByPlaceholder('如：主站独角').fill('插件测试渠道');
   await dialog.locator('.n-base-selection').first().click();
   // 选项列表是虚拟滚动，先滚到底部才会渲染插件分组
   await page.locator('.n-base-select-menu .v-vl').evaluate(el => {el.scrollTop = el.scrollHeight;});
   await expect(page.getByText('插件渠道',{exact:true})).toBeVisible();
   await expect(page.locator('.n-base-select-option--disabled').filter({hasText:'吊销驱动（插件）'})).toBeVisible();
   await expect(page.locator('.n-base-select-option--disabled').filter({hasText:'独角数卡（插件）'})).toHaveCount(0);
   await page.getByText('独角数卡（插件）',{exact:true}).click();

   // 3. 按驱动声明渲染凭据表单，内置驱动专用区块不出现
   // 新建插件渠道时提示需要单进程部署（与驱动说明是两个独立提示）
   await expect(dialog.locator('.n-alert').filter({hasText:'插件渠道需要单进程部署'})).toBeVisible();
   await expect(dialog.locator('.n-alert').filter({hasText:'填写上游后台生成的 API Key 与 API Secret。'})).toBeVisible();
   const field = label => dialog.locator('.n-form-item').filter({has:page.locator('.n-form-item-label').getByText(label,{exact:true})});
   await expect(field('API Key').locator('input')).toHaveAttribute('type','text');
   await expect(field('API Secret').locator('input')).toHaveAttribute('type','password');
   for (const text of ['独立服务页面','ACG 库存来源','目录国家 ID','已核实按次计费的套餐服务编号'])
    await expect(dialog.getByText(text,{exact:true})).toHaveCount(0);
   const box=await dialog.boundingBox();assert(box.x>=0 && box.x+box.width<=width,'channel dialog overflows');

   // 4/5. 缺少必填项不发请求；补全后 credentials 只含声明的字段
   await dialog.getByPlaceholder('https://up.example.com').fill('https://dujiao.example.com');
   await field('API Key').locator('input').fill('k-1');
   await dialog.getByRole('button',{name:'创建',exact:true}).click();
   await expect(page.getByText('请填写必填项：API Secret',{exact:true})).toBeVisible();
   assert.equal(writes.length,0);
   await field('API Secret').locator('input').fill('s-1');
   await dialog.getByRole('button',{name:'创建',exact:true}).click();
   await dialog.waitFor({state:'hidden'});
   await expect(page.getByText('插件测试渠道',{exact:true})).toBeVisible();
   assert.equal(writes.length,1);
   assert.equal(writes[0].driver,'plugin:dujiao-driver');assert.equal(writes[0].base_url,'https://dujiao.example.com');
   assert.deepEqual(JSON.parse(writes[0].credentials),{api_key:'k-1',api_secret:'s-1'});

   // 6. 插件驱动与内置驱动互相切换时清空凭据草稿，另一种表单里填的键值不会被一并提交
   const pick = async label => {
    await dialog.locator('.n-base-selection').first().click();
    await page.locator('.n-base-select-menu .v-vl').evaluate((el, bottom) => {el.scrollTop = bottom ? el.scrollHeight : 0;}, label.endsWith('（插件）'));
    await page.locator('.n-base-select-menu').getByText(label,{exact:true}).click();
   };
   await page.getByRole('button',{name:'新增渠道',exact:true}).click();
   await dialog.getByPlaceholder('如：主站独角').fill('切换测试渠道');
   await dialog.getByPlaceholder('https://up.example.com').fill('https://zcard.example.com');
   await pick('独角数卡（插件）');
   await field('API Key').locator('input').fill('k-plugin');
   await pick('ZCard（自有协议）');
   await expect(field('Api Key').locator('input')).toHaveValue('');
   await field('Api Secret').locator('input').fill('zs-1');
   await pick('独角数卡（插件）');
   await expect(field('API Secret').locator('input')).toHaveValue('');
   await pick('ZCard（自有协议）');
   await expect(field('Api Secret').locator('input')).toHaveValue('');
   await field('Api Key').locator('input').fill('zk-1');
   await dialog.getByRole('button',{name:'创建',exact:true}).click();
   await dialog.waitFor({state:'hidden'});
   assert.equal(writes.length,2);
   assert.equal(writes[1].driver,'zcard');
   assert.deepEqual(JSON.parse(writes[1].credentials),{api_key:'zk-1'});
   assert.deepEqual(errors,[]);await page.close();console.log(`PASS plugin driver channel form, status and disabled entries width=${width}`);
  }

  // 7. 驱动列表取不到：插件渠道显示读取失败，不冒充“未安装”；插件页对包缺失的驱动照样给出影响范围入口
  {
   const page = await browser.newPage({viewport:{width:1440,height:1000}}); page.setDefaultTimeout(12000);
   const errors = []; page.on('pageerror', e => errors.push(e.message));
   await page.addInitScript(() => {localStorage.setItem('token',JSON.stringify('local-test'));localStorage.setItem('refreshToken',JSON.stringify('local-refresh'));});
   const pluginRow = {plugin_id:'missing-driver',desired_enabled:true,desired_generation:'2',observed_generation:'2',desired_digest:'d1',observed_digest:'',operation_id:'',phase:'failed',
    block_reasons:['package_missing'],reconciliation_pending:false,uninstalled:false,approved_scopes:['supply.adapter'],runtime_available:false};
   await page.route('**/api/v1/**', async route => {
    const p = new URL(route.request().url()).pathname;
    if (p.endsWith('/plugins/drivers')) return route.fulfill({status:500,json:{code:500,reason:'INTERNAL',message:'boom'}});
    let data = {items:[],entries:[],total:0,connections:[],tasks:[],categories:[],products:[],pending:{}};
    if (p.endsWith('/auth/profile')) data = {admin:{id:1,username:'local-test'},permissions:['*']};
    if (p.endsWith('/supply/connections')) {const rows=[{...baseRow,id:12,name:'遗失渠道',driver:'plugin:gone-driver'},{...baseRow,id:14,name:'缺包渠道',driver:'plugin:missing-driver'}];data={connections:rows,total:rows.length};}
    if (p.endsWith('/admin/plugins')) data = {plugins:[pluginRow],instance_management_allowed:true};
    if (p.endsWith('/plugins/missing-driver/impact')) data = {affected_total:0,visible_product_ids:[],truncated:false};
    if (p.endsWith('/plugins/missing-driver/driver-impact')) data = {connections:[{id:'14',name:'缺包渠道'}],open_orders_total:3,open_order_ids:['31','32','33'],truncated:false};
    await route.fulfill({json:data});
   });
   await page.goto(`http://127.0.0.1:${server.address().port}/admin/channel`);
   for (const name of ['遗失渠道','缺包渠道']) {
    const row = page.locator('.n-data-table-tr').filter({hasText:name});
    await expect(row).toContainText('无法读取插件驱动列表');
    await expect(row).not.toContainText('插件未安装');
   }
   await page.goto(`http://127.0.0.1:${server.address().port}/admin/plugin?tab=installed`);
   const card = page.locator('.plugin-card').filter({hasText:'missing-driver'});
   await card.getByRole('button',{name:'受影响的在途订单',exact:true}).click();
   const modal = page.locator('.n-modal').filter({hasText:'受影响的渠道与在途订单'});
   await expect(modal).toContainText('插件安装包缺失');
   await expect(modal).not.toContainText('因安全原因');
   await expect(modal).toContainText('缺包渠道');
   await expect(modal).toContainText('31, 32, 33');
   await page.keyboard.press('Escape');
   await modal.waitFor({state:'hidden'});
   await card.getByRole('button',{name:'停用',exact:true}).click();
   await expect(page.locator('.n-dialog')).toContainText('该插件被 1 个渠道使用，其下有 3 个未完结订单。');
   assert.deepEqual(errors,[]);await page.close();console.log('PASS driver list failure and package-missing driver impact');
  }

  // 8. 裁定 R42：渠道影响范围取不到时不拦停用——确认框照常出现并说明暂时无法获取，确认后照常发出停用请求
  {
   const page = await browser.newPage({viewport:{width:1440,height:1000}}); page.setDefaultTimeout(12000);
   const errors = [], operations = []; page.on('pageerror', e => errors.push(e.message));
   await page.addInitScript(() => {localStorage.setItem('token',JSON.stringify('local-test'));localStorage.setItem('refreshToken',JSON.stringify('local-refresh'));});
   const pluginRow = {plugin_id:'dujiao-driver',desired_enabled:true,desired_generation:'3',observed_generation:'3',desired_digest:'d3',observed_digest:'d3',operation_id:'',phase:'reconciled',
    block_reasons:[],reconciliation_pending:false,uninstalled:false,approved_scopes:['supply.adapter'],runtime_available:true};
   await page.route('**/api/v1/**', async route => {
    const req = route.request(), p = new URL(req.url()).pathname;
    if (p.endsWith('/plugins/dujiao-driver/driver-impact')) return route.fulfill({status:500,json:{code:500,reason:'INTERNAL',message:'boom'}});
    let data = {items:[],entries:[],total:0,connections:[],tasks:[],categories:[],products:[],pending:{}};
    if (p.endsWith('/auth/profile')) data = {admin:{id:1,username:'local-test'},permissions:['*']};
    if (p.endsWith('/plugins/drivers')) data = {drivers};
    if (p.endsWith('/admin/plugins')) data = {plugins:[pluginRow],instance_management_allowed:true};
    if (p.endsWith('/plugins/dujiao-driver/impact')) data = {affected_total:0,visible_product_ids:[],truncated:false};
    if (p.endsWith('/plugins/dujiao-driver/operations') && req.method() === 'POST') {const body=req.postDataJSON();operations.push(body);data={operation_id:body.operation_id,phase:'reconciled'};}
    await route.fulfill({json:data});
   });
   await page.goto(`http://127.0.0.1:${server.address().port}/admin/plugin?tab=installed`);
   const card = page.locator('.plugin-card').filter({hasText:'dujiao-driver'});
   await card.getByRole('button',{name:'停用',exact:true}).click();
   const confirmDialog = page.locator('.n-dialog');
   await expect(confirmDialog).toContainText('渠道影响范围暂时无法获取');
   await confirmDialog.getByRole('button',{name:'确认执行',exact:true}).click();
   await expect.poll(() => operations.length).toBe(1);
   assert.equal(operations[0].action,'disable');assert.equal(operations[0].plugin_id,'dujiao-driver');
   assert.deepEqual(errors,[]);await page.close();console.log('PASS disable proceeds when driver impact is unavailable');
  }
 } finally {await browser.close();await new Promise(resolve=>server.close(resolve));}
})().catch(e=>{console.error(e);server.close();process.exitCode=1;});
