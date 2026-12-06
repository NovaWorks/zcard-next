# 插件沙箱页面通道协议（zcard-bridge v1）

插件的沙箱页面（`uiPages`，前台 `storefront.floating`、后台 `admin.page`）运行在
`<iframe sandbox="allow-scripts allow-forms">` 里，是不透明来源：拿不到商城的 Cookie、存储、页面，
也不能自己发网络请求（`connect-src 'none'`）。页面与宿主之间只有 `postMessage` 这一条通道，格式如下。

- 前台宿主：`server/web/pluginui/bridge-host.js`（打进 `/plugin-ui/loader.js`）。
- 后台宿主：`admin/src/components/plugin/bridge-host.ts`（Task 7）。
- 后台宿主与插件侧 SDK `zcard-bridge.js`（Task 8）必须照本文实现，字段名、取值逐字一致。

## 1. 消息信封

所有消息都是普通对象（结构化克隆），必须带：

| 字段 | 值 |
|---|---|
| `proto` | 固定字符串 `"zcard-bridge"` |
| `v` | 协议版本，整数 `1` |
| `kind` | `"request"`（页面 → 宿主）、`"response"`（宿主 → 页面）、`"event"`（宿主 → 页面） |

`proto` 不对的消息双方都直接忽略（页面里可能还有别的 `postMessage` 往来）。`proto` 对而 `v` 不是 `1` 的请求，
宿主回 `bridge.UNSUPPORTED_VERSION` 错误。

### 1.1 请求（页面 → 宿主）
```json
{"proto":"zcard-bridge","v":1,"kind":"request","id":"r1","method":"call","params":{"route":"send","body":{"text":"你好"}}}
```
- `id`：非空字符串，≤ 64 字符，由页面生成、在本页面内不重复（递增计数即可）；宿主原样带回。没有合法 `id` 的请求直接忽略。
- `method`：见第 2 节；`params`：对象，没有参数时可省略。
- 页面发送：`window.parent.postMessage(msg, "*")`。

### 1.2 响应（宿主 → 页面）
```json
{"proto":"zcard-bridge","v":1,"kind":"response","id":"r1","ok":true,"result":{"...":"..."}}
{"proto":"zcard-bridge","v":1,"kind":"response","id":"r1","ok":false,"error":{"code":"plugin.ROUTE_REJECTED","message":"……","status":422}}
```
- 每个请求恰好一个响应。宿主用 `iframe.contentWindow.postMessage(msg, "*")` 回复：沙箱页面是不透明来源，
  只能用 `"*"`；所以**任何消息里都不放令牌**（会员令牌、访客标识、后台令牌都只在宿主页面里使用）。
- 错误对象 `error`：
  - `code`：字符串。宿主自己的错误以 `bridge.` 开头（见第 3 节）；服务端返回的错误用其 `reason`（如 `plugin.ROUTE_FORBIDDEN`）。
  - `message`：给人看的中文说明，可直接展示。
  - `status`：服务端 HTTP 状态码；宿主自己的错误没有此字段，只有 `bridge.BAD_RESPONSE` 例外（带上返回非 JSON 的那次响应的状态码）。

### 1.3 事件（宿主 → 页面）
```json
{"proto":"zcard-bridge","v":1,"kind":"event","event":"visibility","data":{"visible":false}}
```
- `visibility`：`data.visible` 表示窗口当前是否可见。前台悬浮窗首次打开时才加载页面，之后关闭只隐藏、页面继续运行
  （可据此降低轮询频率，并用 `setBadge` 提示未读）。后台页面可以不发此事件。
- 页面必须忽略不认识的事件。

## 2. 方法

| method | params | result |
|---|---|---|
| `call` | `{"route": 接口ID, "body"?: 任意 JSON, "method"?: "POST" \| "GET", "query"?: {键: 字符串}}` | 插件接口返回的 `body`（JSON；没有时为 `null`） |
| `context` | 无 | 见 2.2 |
| `resize` | `{"width"?: 整数, "height"?: 整数}`（像素） | `{"width": 实际宽, "height": 实际高}` |
| `setBadge` | `{"count": 非负整数}` | `null` |
| `close` | 无 | `null` |
| `toast` | `{"message": 字符串, "type"?: "info" \| "success" \| "error"}` | `null` |

### 2.1 `call`
- 只能调用**本插件**、且在界面清单里属于**本页面**的 `bridge` 接口（清单 `pages[].bridge`）；
  其余一律 `bridge.ROUTE_NOT_ALLOWED`，不发任何请求。
- 默认 `POST`，请求体为 `JSON.stringify(body ?? null)`，序列化后超过 256 KiB 报 `bridge.BAD_REQUEST`。
  `GET` 不带请求体，`query` 的值必须是字符串，拼成查询串（后台记录页轮询请用 `GET`，避免写审计）。
- 前台宿主请求 `/api/v1/plugins/{pluginId}/routes/{route}`，带访客标识 `X-Zcard-Visitor`；
  只有官方 Classic 主题下才带会员令牌（`localStorage.zcard_token`），第三方主题一律按访客。
  后台宿主请求 `/api/v1/admin/plugins/{pluginId}/routes/{route}`，带后台登录态。
- 访客标识失效（401 `plugin.VISITOR_INVALID`）时宿主自动重新签发并重试一次，页面无感知。
- 2xx：`ok:true`，`result` 为响应 JSON；其余：`ok:false`，`error` 取服务端的 `reason`、`message` 与状态码。
- 插件接口的回复 `status` 不得是 401 或 407（宿主的登录态信号，后台会据此续期、登出）：运行时把它当作不合规回复（503 `plugin.ROUTE_UNAVAILABLE`）。插件表示“无权”请用 403。
- 后台宿主代发的请求不进入后台的会话续期与登出流程：即使网关本身回 401，页面也只收到 `bridge.HTTP_401`（或服务端 `reason`），后台登录态由管理员自己的下一次请求按正常流程处理。

### 2.2 `context`
前台：
```json
{"surface":"storefront","pluginId":"telegram-support","pageId":"chat","locale":"zh-CN","theme":{"primaryColor":"#2563eb"},"visitorId":"<32 位 hex>"}
```
- `visitorId` 与插件脚本里 `req.caller.visitorId` 相同，不是令牌。会员信息不经通道给出：
  声明了 `storefront:member:read` 的插件在接口脚本里读 `req.caller.member`。
- `theme.primaryColor` 取不到时为空字符串。

后台：`surface` 为 `"admin"`，没有 `visitorId`，另有当前管理员 `admin`，其余字段相同：
```json
{"surface":"admin","pluginId":"telegram-support","pageId":"records","locale":"zh-CN","theme":{"primaryColor":"#646cff"},"admin":{"id":"1","roleId":"1"}}
```
- `admin.id`、`admin.roleId` 是字符串，只用于展示；接口脚本里以 `req.caller.admin`（`{id, role}`，`role` 为角色代码）为准。

后台宿主（`admin/src/components/plugin/bridge-host.ts`）：`resize` 只调整高度（240–4000），`setBadge` 不显示，
`close` 回到插件列表，`toast` 用后台的消息提示；后台页面所在的路由是 `/plugin-page/{pluginId}/{pageId}`，需要 `plugin:use`。

### 2.3 `resize` / `setBadge` / `close` / `toast`
- `resize`：宿主把尺寸限制在可用范围内（前台宽 240–720（且不超过视口宽减 24）、高 240 至视口内悬浮按钮上方的可用高度），返回实际值。后台宿主可只调整高度。
- `setBadge`：`0` 隐藏角标，大于 99 显示 `99+`。前台显示在悬浮按钮上。
- `close`：前台收起悬浮窗（页面不销毁）；后台宿主自行决定（例如返回插件列表）。
- `toast`：宿主用纯文本显示（`textContent`，最长 200 字符，超出截断），约 3 秒后消失。

## 3. 宿主错误码

| code | 情形 |
|---|---|
| `bridge.UNSUPPORTED_VERSION` | `v` 不是 1 |
| `bridge.UNKNOWN_METHOD` | 没有这个方法 |
| `bridge.BAD_REQUEST` | 参数类型不对、请求体过大、`query` 值不是字符串 |
| `bridge.ROUTE_NOT_ALLOWED` | 接口不属于本插件本页面的 `bridge` 接口 |
| `bridge.BUSY` | 同一页面同时进行的 `call` 超过 16 个 |
| `bridge.NETWORK` | 网络错误；后台宿主等待超过 35 秒（服务端请求时限 30 秒）也报此码，message 为“请求超时” |
| `bridge.BAD_RESPONSE` | 服务端返回的不是 JSON |
| `bridge.HTTP_{状态码}` | 服务端返回错误但没有 `reason`（如反代返回的 502），例如 `bridge.HTTP_502` |

## 4. 宿主必须做的检查

1. `event.source === iframe.contentWindow`，否则忽略（不看 `event.origin`，沙箱页面恒为 `"null"`）；
2. 每个 iframe 在创建时绑定插件 ID 与页面 ID，消息里不带、也不接受插件 ID；
3. `call` 的接口必须在该页面的 `bridge` 列表里；
4. 回复只发给该 iframe 的 `contentWindow`，消息里不含任何令牌；
5. 页面自己跳转（`location` 改到别的地址，含同源其他页面）后，新文档仍在同一个 iframe 里、`event.source` 不变：
   宿主在 iframe 第二次 `load` 时断开通道（不再响应请求、不再发事件），前台收起面板、下次打开时从入口重建，
   后台提示重新加载。插件页面不要自己跳转；要换内容请在入口页面内切换。注意新文档在 `load` 之前发出的请求
   仍可能被处理，这只是缩小窗口的纵深防御，不能把通道交给不受信任的页面。

插件侧 SDK 应核对 `event.source === window.parent`，只处理 `proto`、`v` 匹配的消息。
