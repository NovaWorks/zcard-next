// 插件脚本可见的宿主接口与数据类型。
// - 驱动插件（supply.adapter.v1）：host 的 http/crypto/encoding/json/cache/log/fail 与各操作的数据类型。
//   字段名与宿主契约包 plugincontract/supply.go 的 JSON 标签逐一对应；金额一律是整数“分”，上游标识一律是字符串。
// - 界面插件（http.route.v1，第三代清单）：全局 routes 与可选的 onConfigure，另有 host.store、host.config、host.reject，
//   见文件末尾“插件接口”一节；页面一侧的通道见 BRIDGE_PROTOCOL.md 与 zcard-bridge.js。
// 下单钩子（order.pre_create.v1）的 VM 里没有 host。

type Enc = "utf8" | "hex" | "base64";
type HashAlg = "md5" | "sha1" | "sha256" | "sha512";

/** 宿主函数抛出的错误带 hostCode；脚本可以捕获后自行决定，不捕获时本次操作按“脚本执行失败”处理。 */
type HostErrorCode =
  | "HOST_DESTINATION_DENIED"
  | "HOST_REQUEST_INVALID"
  | "HOST_REQUEST_LIMIT"
  | "HOST_RESPONSE_TOO_LARGE"
  | "HOST_BAD_ENCODING"
  | "HOST_TIMEOUT"
  | "HOST_NETWORK"
  // 以下只在插件接口与 onConfigure 里出现（host.store）：
  | "HOST_STORE_UNAVAILABLE"
  | "HOST_STORE_QUOTA"
  | "HOST_STORE_FAILED";
interface HostError extends Error {
  hostCode: HostErrorCode;
}

/** host.fail 可用的错误码。 */
type DriverErrorCode =
  | "PRODUCT_DELETED"
  | "PRODUCT_UNAVAILABLE"
  | "INSUFFICIENT_BALANCE"
  | "NO_STOCK"
  | "DUPLICATE_SUBMIT"
  | "RATE_LIMITED"
  | "NOT_SUPPORTED"
  | "CREDENTIALS_INVALID"
  | "PURCHASE_NOT_ACCEPTED"
  | "PURCHASE_UNCERTAIN";

declare const host: {
  http: {
    /**
     * 目的地只能是渠道地址的同源地址，或清单 net:host:* 声明的域名（仅 https、443 端口）。
     * 方法限 GET/POST/PUT/PATCH/DELETE/HEAD；不跟随重定向（3xx 原样返回）；不自动重试。
     * 不可设置 Host、Content-Length、Transfer-Encoding、Connection 请求头。
     * 响应头名字为小写、每个名字只保留第一个值；响应体必须是 UTF-8 文本。
     * 单次请求总超时 30 秒（含读完响应体），但上游 10 秒内不回响应头就会先以 HOST_TIMEOUT 失败（传输层的响应头时限）。
     */
    request(req: { method: string; url: string; headers?: Record<string, string>; body?: string }):
      { status: number; headers: Record<string, string>; body: string };
  };
  crypto: {
    hash(alg: HashAlg, data: string, dataEnc?: Enc): string;                       // 小写 hex
    hmac(alg: HashAlg, key: string, data: string, keyEnc?: Enc, dataEnc?: Enc): string; // 小写 hex
    aes(op: "encrypt" | "decrypt", mode: "cbc" | "gcm", keyB64: string, ivB64: string, dataB64: string, aadB64?: string): string; // base64；CBC 用 PKCS#7 填充；GCM 的密文末尾带 16 字节标签
    rsaSign(alg: "sha1" | "sha256" | "sha512", privateKeyPem: string, data: string, dataEnc?: Enc): string; // base64，PKCS#1 v1.5
    rsaVerify(alg: "sha1" | "sha256" | "sha512", publicKeyPem: string, data: string, signatureB64: string, dataEnc?: Enc): boolean;
    equal(a: string, b: string): boolean;   // 常数时间比较
    randomHex(bytes: number): string;       // 1..64
  };
  encoding: { convert(data: string, from: Enc, to: Enc): string };
  json: { parse(text: string): unknown };   // 超出安全范围的整数给字符串
  cache: {
    // 按“插件 + 渠道地址 + 连接信息”隔离，只在内存里；每个空间最多 32 个键，键 1..64 字符，值不超过 4 KiB。
    get(key: string): string | null;
    set(key: string, value: string, ttlSeconds: number): void; // ttl 1..3600
    delete(key: string): void;
  };
  // 每次调用最多 20 条、合计 4 KiB，超出的丢弃；凭据值会被替换成 ***。
  log: { info(message: string): void; warn(message: string): void };
  /** 只给驱动用；在插件接口与 onConfigure 里调用按脚本执行失败处理，那里请用 host.reject。 */
  fail(code: DriverErrorCode, message?: string): never;
  /** 以下三项只在插件接口与 onConfigure 里存在，类型见文件末尾。 */
  reject?: HostReject;
  config?: HostConfig;
  store?: HostStore;
};

// ---- supply.adapter.v1 的数据类型 ----

/** 每个操作的第一个参数：渠道连接信息。credentials 的键来自清单 driver.credentials。 */
interface SupplyConnection {
  baseUrl: string;
  credentials: Record<string, string>;
}

interface SupplyPing {
  siteName?: string;
  protocolVersion?: string;
  balanceCents: number; // -1 表示未知
  currency?: string;
}

interface SupplyCategory {
  id: string;
  name: string;
  parentId?: string;
}

interface SupplyCategories {
  items: SupplyCategory[];
}

interface SupplySKU {
  id: string;
  code?: string;
  name?: string;
  priceCents: number;
  stock: number; // -1 无限，-2 未知
  active: boolean;
  specValues?: Record<string, string>;
}

interface SupplyProduct {
  id: string;
  name: string;
  categoryId?: string;
  priceCents: number; // 本账号的单件拿货价（上游币种，分），宿主记为渠道成本（FactoryPrice）
  description?: string;
  cover?: string;
  active: boolean;
  stock: number;
  skus?: SupplySKU[]; // 给出就必须列全在售规格（宿主当作完整的规格清单）；规格未知时不要给这个字段
}

interface SupplyListInput {
  page: number;
  pageSize: number;
  includeInactive: boolean;
}

interface SupplyProducts {
  total: number;
  hasMore?: boolean;
  includesInactive?: boolean;
  items: SupplyProduct[];
}

interface SupplyStockInput {
  productId: string;
  skuId?: string;
}

interface SupplyStock {
  stock: number;
}

interface SupplyOrderInput {
  productId: string;
  skuId?: string;
  quantity: number;
  orderNo: string; // 幂等键
  traceId?: string;
  callbackUrl?: string;
}

type SupplyOrderStatus =
  | "pending"
  | "delivered"
  | "rejected"
  | "failed"
  | "refunded"
  | "partially_refunded"
  | "refunding"
  | "canceled"
  | "expired";

interface SupplyOrder {
  upstreamOrderId: string;
  status: SupplyOrderStatus; // createOrder 只能返回 "delivered" 或 "pending"
  amountCents: number;
  cards?: string[];
}

interface SupplyOrderQuery {
  upstreamOrderId: string;
}

interface SupplyCallbackInput {
  method: string;
  path: string;
  rawQuery: string;
  headers: Record<string, string>; // 键是小写的头名，同名头只取第一个值
  // 原始请求体按 UTF-8 文本交给驱动：不是合法 UTF-8 的字节会被替换成 U+FFFD，
  // 按原始字节计算的签名必然对不上，这类回调一律验签失败。
  body: string;
}

interface SupplyCallback {
  orderNo: string;
  status: SupplyOrderStatus;
  amountCents?: number;
  cards?: string[];
  replayKey?: string; // 给出时宿主做短窗去重
}

/** 驱动脚本声明的全局对象。可选操作只在清单 driver.optional 声明后才会被调用。 */
declare var driver: {
  ping(c: SupplyConnection, i: null): SupplyPing;
  listProducts(c: SupplyConnection, i: SupplyListInput): SupplyProducts;
  getStock(c: SupplyConnection, i: SupplyStockInput): SupplyStock;
  createOrder(c: SupplyConnection, i: SupplyOrderInput): SupplyOrder;
  getOrder(c: SupplyConnection, i: SupplyOrderQuery): SupplyOrder;
  listCategories?(c: SupplyConnection, i: null): SupplyCategories; // optional: "categories"
  refundOrder?(c: SupplyConnection, i: SupplyOrderQuery): object | null; // optional: "refund"
  verifyCallback?(c: SupplyConnection, i: SupplyCallbackInput): SupplyCallback; // optional: "callback"
};

// ---- 插件接口（http.route.v1，第三代清单）----
//
// 脚本声明全局对象 routes：清单 routes 里每个接口 ID 一个同名函数（准备时逐个检查，缺一个就装不上）；
// 可选的全局函数 onConfigure。不要在顶层调用 host。接口与 onConfigure 都只能同步执行（没有 Promise）。
// 在接口与 onConfigure 里，host 的 http/crypto/encoding/json/cache/log 照常可用，差别是：
// - host.http 没有渠道地址，只能请求 https、443 端口、清单 net:host:* 声明过的域名；每次调用最多 8 次出站请求；
// - host.cache 按插件隔离（所有接口共用），只在内存里；
// - 脚本执行时间上限 500ms（等待网络与存储不计入），单次调用总时长 20 秒。
// 默认的执行名额、队列与驱动、下单钩子分开，前台流量打满时只会让插件接口排队或得到 503。

/** 宿主认定的调用方。不要信任请求体里自称的身份。 */
interface RouteCaller {
  kind: "visitor" | "member" | "admin" | "webhook";
  /** 前台访客标识（32 位 hex，不是令牌）；后台与 webhook 为空字符串。 */
  visitorId: string;
  /**
   * 只在清单声明 storefront:member:read、管理员确认且访客已登录（官方 Classic 主题）时给出。
   * nickname：会员自己设置的昵称；当前用户资料没有昵称字段，宿主一律给空字符串。宿主不会把登录名、邮箱、手机号放进这里；
   * 插件把昵称发往第三方（如 Telegram）前仍应自行检查，昵称为空或像邮箱、手机号时改用不含个人信息的称呼。
   */
  member: { id: number; nickname: string } | null;
  /** 后台调用方；role 是角色代码。 */
  admin: { id: number; role: string } | null;
}

/** 接口入参（深冻结，只读）。 */
interface RouteRequest {
  method: "GET" | "POST";          // 宿主只接受这两种
  headers: Record<string, string>; // 小写名字，只取第一个值；宿主已去掉 Authorization、Cookie 等凭据头
  query: Record<string, string>;   // 只取第一个值
  body: unknown;                   // JSON 请求体（POST 只收 JSON）；GET 或没有请求体时为 null。大小由清单 maxBodyBytes 约束（默认 16 KiB，最大 256 KiB）
  caller: RouteCaller;
  subsiteId: number;               // host.store 绑定的分站
}

/**
 * 接口出参：必须返回对象，其余属性忽略；返回 null 或抛错按失败处理（调用方得到 503 plugin.ROUTE_UNAVAILABLE）。
 * - status：100–599，缺省 200。不得是 401 或 407（那是宿主的登录态信号，运行时按不合规回复处理，得到 503）；
 *   表示“无权”请用 403。非 2xx 时页面通道得到的错误码是 body.reason（字符串时）或 bridge.HTTP_{status}，
 *   给人看的文字取 body.message。
 * - body：任意 JSON，缺省 null；整个出参序列化后不超过 256 KiB。
 * - headers：名字必须小写，只能是 cache-control 或 x-plugin- 开头，最多 16 个，值不含换行。
 * 设置里 secret 类型字段的值会被替换成 ***（body 与 headers 都会）。
 */
interface RouteReply {
  status?: number;
  body?: unknown;
  headers?: Record<string, string>;
}

/**
 * 立即结束本次调用，把 message（遮蔽敏感值后截断到 256 字符）作为给人看的原因：
 * 在接口里调用方得到 422 plugin.ROUTE_REJECTED；在 onConfigure 里设置不保存，原因显示在设置页。
 * message 必须是字符串，否则按脚本执行失败处理。调用之前已经写进 host.store 的内容不会回滚，请先校验再写。
 */
type HostReject = (message: string) => never;

interface HostConfig {
  /** 读当前设置（已按 JSON 解析，含清单默认值）；键不存在时为 null。secret 字段脚本能读到明文，不要写进日志或回复。 */
  get(key: string): unknown;
}

/** host.store 返回的记录；时间为毫秒时间戳。 */
interface StoreRecord {
  collection: string;
  key: string;
  ref: string;
  seq: number;
  payload: unknown;
  expiresAt: number | null;
  createdAt: number;
  updatedAt: number;
}

/**
 * 插件记录存储：按插件与分站隔离，脚本选不了。每次调用最多 50 次操作，超出抛 HOST_REQUEST_LIMIT。
 * 集合名 1–32 个字符（字母、数字、_.:-，首字符为字母或数字）；键、计数器名 1–64 字节；ref 至多 64 字节；
 * payload 序列化后至多 16 KiB。每个插件每个分站至多 10 万条、合计 64 MiB，超出抛 HOST_STORE_QUOTA。
 * 参数不合法抛 HOST_REQUEST_INVALID；数据库出错抛 HOST_STORE_FAILED 或 HOST_TIMEOUT。
 */
interface HostStore {
  /** 未过期的记录；不存在或已过期为 null。 */
  get(collection: string, key: string): StoreRecord | null;
  /** 按 (collection, key) 新建或整条覆盖。ttl 单位秒（1 秒到 10 年），不给则永不过期。 */
  put(record: { collection: string; key: string; ref?: string; seq?: number; payload: unknown; ttl?: number }): void;
  /** 删除前存在且未过期时为 true。 */
  delete(collection: string, key: string): boolean;
  /** 按 seq 升序列出 ref 相同、seq 大于 afterSeq 的未过期记录；limit 1–100，缺省 100。seq 可以用 incr 生成。 */
  list(collection: string, ref?: string, afterSeq?: number, limit?: number): StoreRecord[];
  /** 未过期的记录数。 */
  count(collection: string): number;
  /** 原子自增计数器并返回新值（从 1 开始）。 */
  incr(counter: string): number;
}

/** 插件接口：调用形式 routes[id](req)。 */
declare var routes: Record<string, (req: RouteRequest) => RouteReply>;

/**
 * 可选：管理员保存设置时调用。config 是待保存的设置（含默认值，敏感字段是明文），site 是站点信息：
 * - siteUrl：系统设置里的站点地址（去掉末尾 /），没有设置时为空字符串；需要 https 回调地址的插件自己检查并 host.reject；
 * - webhooks：清单里每个 audience 为 webhook 的接口 → 完整地址 {siteUrl}/api/v1/plugins/{插件ID}/routes/{接口ID}；
 *   siteUrl 为空时是空对象。
 * 抛错或 host.reject 时设置不保存；返回值忽略。可以使用 host.http（例如向第三方登记回调地址）与 host.store，
 * 但它们的副作用在保存失败时不会回滚。
 */
declare function onConfigure(config: Record<string, unknown>, site: { siteUrl: string; webhooks: Record<string, string> }): void;
