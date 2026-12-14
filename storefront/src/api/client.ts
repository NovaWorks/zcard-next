import { purchaseError } from "./purchase-error";
import { shallowRef } from 'vue';
import { apiError, languageHeaders } from '@/i18n';
import { t as $t } from '@/i18n';
import { displayPrecision, formatCents, formatDecimalTotal, formatSettlementAmount, fromCents, toCents } from '../../../packages/money/index';
import { loadPublicConfig } from '../config';
import { readJSON } from './read';
// 前台 API 客户端：fetch 封装，金额一律「分」int64。
// 认证（）：user realm JWT 存 localStorage，请求自动带 Bearer；
// 会话失效或店铺关闭游客下单时跳转登录。

// SSG 构建（vite-ssg）时服务端无同源 API：经 VITE_SSG_API 指向构建机可达的 API
// （如 http://127.0.0.1:8000）；客户端恒用同源相对路径。
const BASE = import.meta.env.SSR
  ? `${import.meta.env.VITE_SSG_API || 'http://127.0.0.1:8000'}/api/v1/storefront`
  : '/api/v1/storefront';
const TOKEN_KEY = 'zcard_token';
const CURRENCY_KEY = 'zcard_currency';

export function getToken(): string | null {
  if (import.meta.env.SSR) return null;
  try {
    return localStorage.getItem(TOKEN_KEY);
  } catch {
    return null; // 存储不可用（隐私模式等）：视为游客
  }
}

export function setToken(token: string) {
  localStorage.setItem(TOKEN_KEY, token);
}

export function clearToken() {
  localStorage.removeItem(TOKEN_KEY);
}

interface ApiResult<T> {
  reason?: string;
  status?: number;
  data: T | null;
  error: string | null;
}

async function request<T>(method: string, path: string, body?: unknown, params?: Record<string, string | number | boolean | undefined>, silent = false, headers: Record<string,string> = {}): Promise<ApiResult<T>> {
  if (method === 'GET' && path === '/config') {
    try { return { data: await loadPublicConfig(true) as T, error: null }; }
    catch { return { data: null, get error() { return $t("店铺配置加载失败，请稍后重试"); } }; }
  }
  let url = `${BASE}${path}`;
  if (params) {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== '') q.set(k, String(v));
    }
    const qs = q.toString();
    if (qs) url += `?${qs}`;
  }
  // Only these idempotent reads retry; retain member pricing through Authorization.
  const publicRead = method === 'GET' && ['/products', '/categories', '/banners', '/posts'].includes(path);
  const token = getToken();
  if (publicRead) {
    try { return { data: await readJSON<T>(url, { headers: { ...languageHeaders(), ...(token ? { Authorization: `Bearer ${token}` } : {}) } }), error: null }; }
    catch { return { data: null, get error() { return $t("加载失败，请检查网络后重试"); } }; }
  }
  try {
    const res = await fetch(url, {
      method,
      headers: {
        ...languageHeaders(),
        ...(body ? { 'Content-Type': 'application/json' } : {}),
        ...(token ? { Authorization: `Bearer ${token}` } : {}), ...headers
      },
      body: body ? JSON.stringify(body) : undefined
    });
    const text = await res.text();
    let json: any = null;
    try {
      json = text ? JSON.parse(text) : null;
    } catch {
      json = text;
    }
    if (!res.ok) {
      if (res.status === 401 && token) clearToken();
      if (res.status === 401 && !silent && (token || json?.reason === 'order.GUEST_CHECKOUT_DISABLED')) {
        const redirect = encodeURIComponent(location.pathname + location.search + location.hash);
        location.href = `/login?redirect=${redirect}`;
      }
      return { data: null, status: res.status, reason: typeof json?.reason === "string" ? json.reason : undefined, error: purchaseError(json?.reason) || apiError(json, res.status) };
    }
    return { data: json as T, error: null };
  } catch (e: any) {
    return { data: null, error: $t('加载失败，请检查网络后重试') };
  }
}

export const api = {
  get: <T>(path: string, params?: Record<string, string | number | boolean | undefined>) => request<T>('GET', path, undefined, params),
  post: <T>(path: string, body: unknown, headers?: Record<string,string>) => request<T>('POST', path, body, undefined, false, headers),
  delete_: <T>(path: string) => request<T>('DELETE', path),
  // silent 变体：401 只清 token 不跳登录（游客可降级端点在调用方处理）
  getSilent: <T>(path: string, params?: Record<string, string | number | boolean | undefined>, headers?: Record<string,string>) => request<T>('GET', path, undefined, params, true, headers),
  postSilent: <T>(path: string, body: unknown) => request<T>('POST', path, body, undefined, true),
  deleteSilent: <T>(path: string) => request<T>('DELETE', path, undefined, undefined, true)
};

// ── 金额工具（铁律 15：API 一律 int64「分」，显示 /100 为元、提交 *100 为分）──
// 符号与小数位取后台默认货币（i18n.base_currency → /storefront/currencies）；
// 未加载完成回退 ¥/2。显示与输入独立：显示可补位，提交按十进制精确换算并拒绝不足一分。
// 全站金额显示/提交必须经本组函数，禁止内联 `/ 100` 或硬编码符号（架构测试守护）。

export interface CurrencyMeta {
  symbol: string;
  position: string; // prefix | suffix
  precision: number; // 小数位（CNY=2、JPY=0）
  code: string; // 币种代码（CNY/USD…；切换器展示与本地存储键）
  rate: string; // 换算率（decimal 字符串：1 基准货币 = rate 该币；基准币 = "1"）
}

const DEFAULT_META: CurrencyMeta = { symbol: '¥', position: 'prefix', precision: 2, code: 'CNY', rate: '1' };

let currencyMeta: CurrencyMeta = { ...DEFAULT_META };
const baseCurrencyMeta = shallowRef<CurrencyMeta>({ ...DEFAULT_META });
export function getBaseCurrency(): CurrencyMeta { return { ...baseCurrencyMeta.value }; }

export function setCurrency(meta: Partial<CurrencyMeta>) {
  currencyMeta = { ...DEFAULT_META, ...meta };
  currencyMeta.precision = displayPrecision(currencyMeta.precision);
}

export function getCurrency(): CurrencyMeta {
  return { ...currencyMeta };
}

export function formatLedgerMoney(cents: number, currency?: string): string {
  return currency ? formatCents(cents, 2) + " " + currency : formatBaseMoney(cents);
}

export function formatBaseMoney(cents: number, minPrecision = 0): string {
  const meta = getBaseCurrency();
  const amount = formatCents(cents, Math.max(meta.precision, minPrecision));
  return meta.position === 'suffix' ? `${amount}${meta.symbol}` : `${meta.symbol}${amount}`;
}

// Use the order currency without applying the shopper's display exchange rate.
export function formatBaseAmount(value: string | undefined, cents = 0, currency?: string): string {
  const meta = getBaseCurrency();
  const precision = currency && currency !== meta.code
    ? currencyList.find(c => c.code === currency)?.precision ?? 2
    : meta.precision;
  return formatSettlementAmount(value, precision) ?? formatCents(Number(cents), precision);
}

export function formatBaseExact(value: string | undefined, cents = 0, currency?: string): string {
  const meta = getBaseCurrency();
  const amount = formatBaseAmount(value, cents, currency);
  if (currency && currency !== meta.code) return `${currency} ${amount}`;
  return meta.position === 'suffix' ? `${amount}${meta.symbol}` : `${meta.symbol}${amount}`;
}

export function formatBaseDecimalTotal(values: (string | undefined)[]): string | undefined {
  if (!values.every((value): value is string => typeof value === 'string')) return;
  const meta = getBaseCurrency();
  const amount = formatDecimalTotal(values, meta.precision);
  if (amount === undefined) return;
  return meta.position === 'suffix' ? `${amount}${meta.symbol}` : `${meta.symbol}${amount}`;
}

export function formatPaymentAmount(quote: { total_amount?: string; total_cents: number; charged_currency?: string; charged_units?: number; charged_precision?: number }): string {
  if (!quote.charged_currency || quote.charged_currency === getBaseCurrency().code) return formatBaseExact(quote.total_amount, quote.total_cents);
  const units = String(quote.charged_units ?? 0);
  const precision = Number(quote.charged_precision ?? 0);
  if (!/^\d+$/.test(units) || !Number.isInteger(precision) || precision < 0 || precision > 8) return formatBaseExact(quote.total_amount, quote.total_cents);
  const padded = units.padStart(precision + 1, '0');
  const amount = precision ? `${padded.slice(0, -precision)}.${padded.slice(-precision)}` : padded;
  return `${quote.charged_currency} ${amount}`;
}

// fenToYuan 分 → 元字符串（不含符号；纯整数运算，禁止浮点参与）。
// undefined/NaN 兜底 0（proto3 零值字段省略 → undefined 传入时显示 0.00 而非 NaN）。
export function fenToYuan(cents: number): string {
  return formatCents(cents, currencyMeta.precision);
}

export function yuanToFen(yuan: number): number {
  return toCents(yuan ?? 0);
}

export function centsToYuan(cents: number): number {
  return fromCents(cents);
}

// Display conversion is independent of base-currency form values.
function displayAmount(cents: number): string {
  return formatCents(cents, currencyMeta.precision, currencyMeta.rate);
}

// formatMoney 带符号格式化（显示唯一入口；符号位置感知）。
export function formatMoney(cents: number): string {
  const v = displayAmount(cents);
  return currencyMeta.position === 'suffix' ? `${v}${currencyMeta.symbol}` : `${currencyMeta.symbol}${v}`;
}

// formatSignedMoney 有符号金额（流水：正数带 +，负数自带 -）。
export function formatSignedMoney(cents: number): string {
  const v = displayAmount(cents);
  const body = cents > 0 ? `+${v}` : v;
  return currencyMeta.position === 'suffix' ? `${body}${currencyMeta.symbol}` : `${currencyMeta.symbol}${body}`;
}

// initCurrency 启动加载货币（公开配置 i18n.base_currency + i18n.display_currency + 启用货币表；
// 用户本地选择 zcard_currency 优先，其次站点显示货币，再基础货币——多币种展示换算，结算恒基准币；
// 失败回退 ¥）。选择集 listCurrencies() 供顶部切换器渲染；selectCurrency 切换后刷新生效。
let initPromise: Promise<void> | null = null;
let currencyList: (CurrencyMeta & { code: string })[] = [];

export function listCurrencies(): CurrencyMeta[] {
  return currencyList;
}

export function selectCurrency(code: string) {
  if (!code) return;
  localStorage.setItem(CURRENCY_KEY, code);
  if (code !== currencyMeta.code) window.location.reload(); // 低频操作：整页刷新保证全站一致
}

export function initCurrency(): Promise<void> {
  if (!initPromise) {
    initPromise = (async () => {
      try {
        const [cfgRes, curRes] = await Promise.all([
          api.get<any>('/config'),
          api.get<{ currencies: CurrencyMeta[] }>('/currencies')
        ]);
        let baseCode = 'CNY';
        let displayCode = '';
        const entries: { key: string; value_json: string }[] = cfgRes.data?.entries || [];
        for (const entry of entries) {
          if (entry.key !== 'i18n.base_currency' && entry.key !== 'i18n.display_currency') continue;
          try {
            const v = JSON.parse(entry.value_json ?? '');
            if (typeof v === 'string' && v) {
              if (entry.key === 'i18n.base_currency') baseCode = v;
              else displayCode = v;
            }
          } catch {
            /* 非法配置回退默认 */
          }
        }
        const all = (curRes.data?.currencies || []) as any[];
        currencyList = all.map((c) => ({
          code: c.code, symbol: c.symbol, position: c.position,
          precision: displayPrecision(c.precision ?? 0), rate: String(c.rate_json ?? '1'),
        }));
        baseCurrencyMeta.value = { ...(currencyList.find(c => c.code === baseCode) || { ...DEFAULT_META, code: baseCode }), rate: '1' };
        currencyList = currencyList.map(c => c.code === baseCode ? { ...c, rate: '1' } : c);
        let stored: string | null = null;
        try { stored = localStorage.getItem(CURRENCY_KEY); } catch { /* Keep the site default when storage is unavailable. */ }
        const picked =
          currencyList.find((c) => c.code === stored) ||
          currencyList.find((c) => c.code === displayCode) || // 站点默认展示货币（结算仍基准币）
          currencyList.find((c) => c.code === baseCode) ||
          { code: baseCode, symbol: '¥', position: 'prefix', precision: 2, rate: '1' };
        setCurrency(picked);
      } catch {
        /* 加载失败回退默认 ¥/2 */
      }
    })();
  }
  return initPromise;
}

// 兼容已保存的充值备注：只转换系统生成的整段文案，金额跟随当前货币。
// 原始流水与账务金额保持不变，其他人工备注原样显示。
export function formatTransactionRemark(remark?: string): string {
  if (!remark) return '';
  const match = /^(充值到账|对接账户自助充值到账)（(?:用户 #(\d+)，)?本金\s*(\d+)\s*分\s*[+＋]\s*赠送\s*(\d+)\s*分）$/.exec(remark);
  if (!match) return remark;
  const principal = Number(match[3]);
  const gift = Number(match[4]);
  const total = principal + gift;
  if (![principal, gift, total].every(Number.isSafeInteger)) return remark;
  const amount = gift > 0
    ? $t("{0}（本金 {1}＋赠送 {2}）", [formatMoney(total), formatMoney(principal), formatMoney(gift)])
    : formatMoney(principal);
  return `${$t(match[1])} ${amount}${match[2] ? $t("（用户 #{0}）", [match[2]]) : ''}`;
}

export const TRANSACTION_TYPES: Record<string, string> = {
  get adjust() { return $t("人工调账"); }, get recharge() { return $t("余额充值"); }, get order_pay() { return $t("订单支付"); }, get payment() { return $t("订单支付"); },
  get order_refund() { return $t("订单退款"); }, get refund() { return $t("订单退款"); }, get ticket_urgent() { return $t("工单付费加急"); },
  get commission() { return $t("分销佣金入账"); }, get commission_debt() { return $t("佣金欠款扣回"); }, get commission_reversal() { return $t("佣金退回"); },
  get withdraw() { return $t("提现"); }, get freeze() { return $t("余额冻结"); }, get unfreeze() { return $t("余额解冻"); }, get giftcard() { return $t("礼品卡兑换"); },
  get earn_recharge() { return $t("充值赠送积分"); }, get redeem() { return $t("积分兑换"); },
};
export function transactionType(type?: string): string {
  return TRANSACTION_TYPES[type || ''] || $t("其他收支");
}
export function transactionAmount(row: { direction: string; amount_cents: number }): number {
  return (row.direction === 'out' ? -1 : 1) * Math.abs(row.amount_cents);
}
export function transactionReference(row: { id?: number; display_reference?: string; reference?: string }): string {
  if (row.display_reference) return row.display_reference;
  const [kind, id] = (row.reference || '').split(':');
  const labels: Record<string, string> = { get order_pay() { return $t("订单"); }, get order_refund() { return $t("退款记录"); }, get ticket_urgent() { return $t("工单"); }, get recharge() { return $t("充值支付记录"); }, get giftcard() { return $t("礼品卡"); }, get commission() { return $t("佣金记录"); }, get adjust() { return $t("调账记录"); } };
  return labels[kind] && id ? `${labels[kind]} ${kind === 'ticket_urgent' ? '' : '#'}${id}` : $t("流水 #{0}", [row.id || '—']);
}
export function transactionRemark(row: { id?: number; type?: string; remark?: string; reference?: string; display_reference?: string }): string {
  const remark = row.remark?.trim();
  if (!remark || remark === row.reference) return transactionType(row.type);
  if (TRANSACTION_TYPES[remark]) return TRANSACTION_TYPES[remark];
  if (/^(order_pay|order_refund|ticket_urgent|recharge|giftcard|commission|adjust):[^\s]+$/.test(remark)) {
    return transactionReference({ ...row, reference: remark, display_reference: remark === row.reference ? row.display_reference : undefined });
  }
  return formatTransactionRemark(row.remark);
}
