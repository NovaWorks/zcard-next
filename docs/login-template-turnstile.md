# 登录模板与人机验证

本次新增内置商城的「黑金分栏」登录页，参考用户提供的 xiareng.cc 登录截图。桌面端为宣传区与登录表单分栏，手机端为单栏表单。默认保留经典表单，不自动修改现有站点设置。

## 启用

1. 后台「系统设置 → 模板」将「登录页模板」设为「黑金分栏」，保存。可填写宣传标题和说明；留空使用默认文案。站点名称和 Logo 使用站点基础设置。
2. 在 Cloudflare Turnstile 创建小组件，将商城实际域名加入允许的主机名。
3. 后台「系统设置 → 安全」填写 Site Key 和 Secret Key，选择「Cloudflare Turnstile 人机验证」，开启「登录验证码」及其他需要保护的场景，保存。
4. 重新加载登录页，完成验证后登录。正式站点请使用该站点的小组件密钥。

登录页样式与验证方式独立：经典表单同样可以使用 Turnstile，黑金分栏也支持原图形验证码。后台登录保持原来的图形验证码。

此登录模板由内置 Classic 商城提供。第三方商城主题自行渲染登录和验证码界面，需支持以下公开配置与凭证契约才能使用 Turnstile；本次未修改第三方主题包。开启前应确认所用主题兼容。

## 设置与接口契约

| 配置 | 取值 | 默认值 |
| --- | --- | --- |
| `template.login_template` | `classic` / `brand` | `classic` |
| `template.login_title` | 宣传标题，最多 500 字 | 空，使用默认文案 |
| `template.login_description` | 宣传说明，最多 500 字 | 空，使用默认文案 |
| `security.captcha_provider` | `image` / `turnstile` / `geetest` | `image` |
| `security.turnstile_site_key` | 公开小组件密钥 | 空 |
| `security.turnstile_secret_key` | 服务端密钥，后台读取脱敏 | 空 |
| `security.geetest_captcha_id` | 极验 4 验证 ID，公开 | 空 |
| `security.geetest_captcha_key` | 极验 4 验证密钥，后台读取脱敏 | 空 |

前台登录、注册/注册发码、找回密码发码、游客下单分别沿用 `captcha_login`、`captcha_register`、`captcha_reset`、`captcha_order` 开关。关闭的场景不加载验证组件。

保留已有请求字段：图形验证码传原 ID 和答案；Turnstile 传 `captcha_id: "turnstile"`、`captcha_code: "<token>"`，组件设置 `action: "storefront"`。供应商或第三方主题适配无需新增请求字段。客户端指定 ID 不决定验证方式，服务端以后台设置为准，不能用图形验证码绕过已开启的 Turnstile。

服务端调用固定的 Cloudflare Siteverify 地址，校验成功状态和 `action`，限制 token 长度为 2048 字符，HTTP 请求最多等待 10 秒。密钥缺失、设置读取失败、网络故障和无效响应均拒绝提交。Secret Key 不进入公开配置，后台返回 `****`，原样保存不会覆盖已有密钥。

组件支持脚本加载失败重试、令牌过期/错误清除、失败提交后换新、组件卸载时销毁和旧回调失效。容器小于 300px 时使用 compact 小组件。注册发码成功后换新，找回密码第二步保留再次验证入口。结算对话框独立验证，确定失败时换新；下单结果未确认时保留原请求凭证和幂等恢复流程。

Cloudflare 接入依据：[客户端渲染](https://developers.cloudflare.com/turnstile/get-started/client-side-rendering/)、[服务端校验](https://developers.cloudflare.com/turnstile/get-started/server-side-validation/)、[官方测试密钥](https://developers.cloudflare.com/turnstile/troubleshooting/testing/)。官方测试密钥的 Siteverify 响应不包含 action，因此本项目的 action 校验通过模拟响应单测验证；不要把测试小组件加载成功当作正式域名的服务端验收。

## 本地验证

- 前后台 TypeScript 检查、生产构建、Go captcha/settings/identity/order 回归、captcha race 检查。
- 浏览器 320 / 375 / 768 / 1024 / 1630px：缺少验证阻止提交，过期和旧回调失效，失败自动换新，Enter 提交、密码显隐、登录后回跳。
- 注册发码后不能复用令牌完成注册；找回密码后仍可完成新验证用于重发。
- Cloudflare 官方测试小组件：1630 / 375 / 320px 实际脚本加载、测试令牌回传、无水平溢出。
- 旧图形验证码：前台/后台 1280 / 390px 位数、字符格式、失败换图回归。
- 相关文案及语言切换检查通过。全量 `npm run test:i18n` 仍被原有接码页面缺少「选择服务」英文翻译阻塞，该缺失在本次改动前的 HEAD 中也存在。

浏览器回归：构建 storefront 的 `build:theme` 后运行 `scripts/test_login_turnstile_ui.cjs`。可设置 `PLAYWRIGHT_MODULE`、`CHROME_PATH`、`EVIDENCE_DIR`；`REAL_TURNSTILE=1` 额外运行 Cloudflare 官方测试小组件。浏览器认证 API 使用本地模拟服务，不连接线上账户。

未使用生产域名密钥验收；版本发布不包含生产站点升级。

## 极验 4（滑块、点选等）

后台「系统设置 → 安全 → 前台验证方式」选择「极验 4（滑块 / 点选等）」，填写极验控制台提供的第四代验证 ID 和验证密钥，并开启所需场景。交互类型在极验账户的验证策略中配置。验证方式独立于登录页模板。

客户端加载官方 `https://static.geetest.com/v4/gt4.js`，挂载时初始化，在用户点击安全验证按钮后通过 bind 模式拉起官方验证窗口。成功后读取 `lot_number`、`captcha_output`、`pass_token`、`gen_time`，沿用 `captcha_id: "geetest"` 与 `captcha_code: "<四字段 JSON>"` 提交。注册发码、找回密码及游客下单共用此契约。

服务端只使用后台配置的验证 ID 和密钥，对 lot_number 做 HMAC-SHA256，向固定 HTTPS 地址 `https://gcaptcha4.geetest.com/validate` 提交四字段和 sign_token。仅在 status 与 result 均为 success 时允许业务继续；缺失字段、畸形 JSON、过大凭证、错误时间戳、超时、非 200、损坏响应和厂商拒绝均拒绝提交。客户端不能指定服务端验证地址或密钥，极验密钥不会进入公开配置。

SDK 加载/初始化失败可重试，旧实例回调不能恢复凭证，业务失败后重建验证。极验凭证过期或重复使用由二次校验拒绝后要求重新验证。结算页面在主动拉起验证时暂时将原生模态对话框转为普通对话框，确保厂商验证弹层可交互；取消、成功或出错后恢复模态状态。

极验接口依据：[Web API](https://docs.geetest.com/gt4/apirefer/api/web)、[服务端二次校验](https://docs.geetest.com/gt4/deploy/server)、[快速接入指南](https://docs.geetest.com/gt4/quick_integration_guide)。

通过 `CAPTCHA_PROVIDER=geetest` 运行同一浏览器回归脚本。极验 SDK 和二次校验使用受控模拟验证接口契约、签名、密钥隔离、重试、结算弹层及幂等恢复。未提供正式极验 ID/密钥，未验收生产账号的真实滑块/点选挑战和厂商成功校验。
