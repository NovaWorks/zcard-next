// 驱动插件（supply.adapter.v1）可见的宿主接口与各操作的数据类型。
// 字段名与宿主契约包 plugincontract/supply.go 的 JSON 标签逐一对应；金额一律是整数“分”，上游标识一律是字符串。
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
  | "HOST_NETWORK";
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
  fail(code: DriverErrorCode, message?: string): never;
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
