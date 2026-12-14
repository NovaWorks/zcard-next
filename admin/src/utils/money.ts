import { displayPrecision, formatCents, formatSettlementAmount, fromCents, toCents } from '../../../packages/money/index';
// 金额工具（铁律 15：DB/API 一律 int64「分」，前端显示 /100 为元、提交 *100 为分）。
// 符号与小数位取后台默认货币（settings i18n.base_currency → currencies 表）；
// 未加载完成回退 ¥/2。显示与输入独立：两位之后按有效位显示，提交按十进制精确换算并拒绝不足一分。
// 全站金额显示/提交必须经本文件，禁止内联 `xxx / 100` 或硬编码符号（架构测试守护）。

import { reactive } from "vue";
import { fetchSettings, fetchCurrencies } from "@/service/api";
import { localStg } from "@/utils/storage";

export interface CurrencyMeta {
  code: string;
  symbol: string; // 货币符号（¥/$）
  position: string; // prefix | suffix
  precision: number; // 小数位（CNY=2、JPY=0）
}

const DEFAULT_META: CurrencyMeta = { code: "CNY", symbol: "¥", position: "prefix", precision: 2 };

const current = reactive<CurrencyMeta>({ ...DEFAULT_META });
const currencyPrecisions = reactive(new Map<string, number>());

export function setCurrency(meta: Partial<CurrencyMeta>) {
  Object.assign(current, DEFAULT_META, meta);
  current.precision = displayPrecision(current.precision);
}

export function getCurrency(): CurrencyMeta {
  return { ...current };
}

export function currencyUnit(): string {
  return current.code;
}

// fenToYuan 分 → 元字符串（不含符号；纯整数运算，禁止浮点参与）。
export function fenToYuan(cents: number): string {
  return formatCents(cents, current.precision);
}

export function yuanToFen(yuan: number): number {
  return toCents(yuan ?? 0);
}

export function centsToYuan(cents: number): number {
  return fromCents(cents);
}

// formatMoney 带符号格式化（显示唯一入口；符号位置感知）。
export function formatMoney(cents: number, currency?: string): string {
  if (currency && currency !== current.code) return `${formatCents(cents, currencyPrecisions.get(currency) ?? 2)} ${currency}`;
  const v = fenToYuan(cents);
  return current.position === "suffix" ? `${v}${current.symbol}` : `${current.symbol}${v}`;
}

// formatSignedMoney 有符号金额（流水/调账：正数带 +，负数 fenToYuan 自带 -）。
export function formatSignedMoney(cents: number): string {
  const v = fenToYuan(cents);
  const body = cents > 0 ? `+${v}` : v;
  return current.position === "suffix" ? `${body}${current.symbol}` : `${current.symbol}${body}`;
}

// ── 默认货币加载（后台 i18n.base_currency → /admin/currencies 符号/位置/小数位）──

let initPromise: Promise<void> | null = null;

export function initCurrency(force = false): Promise<void> {
  if (force) initPromise = null;
  if (!initPromise) {
    // 未登录（登录页）时跳过：本初始化走需鉴权的 admin 接口，401 会触发
    // 全局登出级联（onBackendFail → resetStore），曾把刚登录成功的会话清掉。
    // 登录成功后由 auth store 以 force=true 重新初始化。
    if (!localStg.get("token")) {
      initPromise = Promise.resolve();
      return initPromise;
    }
    initPromise = (async () => {
      try {
        const [settingsRes, currencyRes] = await Promise.all([
          fetchSettings("i18n"),
          fetchCurrencies(),
        ]);
        let baseCode = "CNY";
        const items: any[] = ((settingsRes as any)?.data as any)?.items || [];
        const entry = items.find((it: any) => it.key === "base_currency");
        if (entry?.value_json) {
          try {
            const v = JSON.parse(entry.value_json);
            if (typeof v === "string" && v) baseCode = v;
          } catch {
            /* 非法配置回退默认 */
          }
        }
        const list: any[] = ((currencyRes as any)?.data as any)?.currencies || [];
        currencyPrecisions.clear();
        for (const item of list) currencyPrecisions.set(item.code, displayPrecision(item.precision ?? 0));
        const cur = list.find((c: any) => c.code === baseCode);
        current.code = baseCode;
        if (cur) {
          setCurrency({ code: baseCode, symbol: cur.symbol, position: cur.position, precision: cur.precision ?? 0 });
        }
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
    ? `${formatMoney(total)}（本金 ${formatMoney(principal)}＋赠送 ${formatMoney(gift)}）`
    : formatMoney(principal);
  return `${match[1]} ${amount}${match[2] ? `（用户 #${match[2]}）` : ''}`;
}

export const TRANSACTION_TYPES: Record<string, string> = {
  adjust: '人工调账', recharge: '余额充值', order_pay: '订单支付', payment: '订单支付',
  order_refund: '订单退款', refund: '订单退款', ticket_urgent: '工单付费加急',
  commission: '分销佣金入账', commission_debt: '佣金欠款扣回', commission_reversal: '佣金退回',
  withdraw: '提现', freeze: '余额冻结', unfreeze: '余额解冻', giftcard: '礼品卡兑换',
  earn_recharge: '充值赠送积分', redeem: '积分兑换',
};
export function transactionType(type?: string): string {
  return TRANSACTION_TYPES[type || ''] || '其他收支';
}
export function transactionAmount(row: { direction: string; amount_cents: number }): number {
  return (row.direction === 'out' ? -1 : 1) * Math.abs(row.amount_cents);
}
export function transactionReference(row: { id?: number; display_reference?: string; reference?: string }): string {
  if (row.display_reference) return row.display_reference;
  const [kind, id] = (row.reference || '').split(':');
  const labels: Record<string, string> = { order_pay: '订单', order_refund: '退款记录', ticket_urgent: '工单', recharge: '充值支付记录', giftcard: '礼品卡', commission: '佣金记录', adjust: '调账记录' };
  return labels[kind] && id ? `${labels[kind]} ${kind === 'ticket_urgent' ? '' : '#'}${id}` : `流水 #${row.id || '—'}`;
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

export function formatExactMoney(value: string | undefined, cents = 0, currency?: string): string {
  const historical = currency && currency !== current.code ? currency : undefined;
  const precision = historical ? currencyPrecisions.get(historical) ?? 2 : current.precision;
  const amount = formatSettlementAmount(value, precision);
  if (amount === undefined) return formatMoney(cents, currency);
  if (historical) return `${historical} ${amount}`;
  return current.position === "suffix" ? `${amount}${current.symbol}` : `${current.symbol}${amount}`;
}
export function formatExactTransaction(row: {amount?:string;amount_cents:number;direction:string;currency?:string}): string {
 if(row.amount===undefined)return formatSignedMoney(transactionAmount(row));
 return (["out","debit","expense","sub","adjust_out"].includes(row.direction)?"-":"+")+formatExactMoney(row.amount,row.amount_cents,row.currency);
}

// 插件市场报价使用远端契约的币种与 int64 分，与本店可配置的基础币种无关；
// 以字符串保持 int64 精确，不经过浮点。
export function formatMarketCents(value: string): string {
  if (!/^-?[0-9]+$/.test(value)) return "—";
  const cents = BigInt(value);
  const amount = cents < 0n ? -cents : cents;
  return `${cents < 0n ? "-" : ""}${amount / 100n}.${String(amount % 100n).padStart(2, "0")}`;
}
