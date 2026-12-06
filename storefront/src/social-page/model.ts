import { amountUnits, sameAmount } from "../../../packages/money/precise";
import type { SocialSchema } from "../api/social";

export const MAX_BATCH_ROWS = 20;
export interface ProductBatchRow { id: string; link: string; quantity: string }

export function supportsProductBatch(schema: SocialSchema): boolean {
  const key = schema.quantity.field || "quantity";
  return schema.purchasable && schema.quantity.mode === "explicit" &&
    schema.fields.some(field => field.key === "link" && field.type === "url") &&
    schema.fields.every(field => !field.required || ["link", key].includes(field.key));
}

// Choose only service-valid quantities, including providers with a nonzero step base.
export function randomQuantity(schema: SocialSchema, minimum: string, maximum: string, random = Math.random): string {
  const min = Number(minimum), max = Number(maximum), q = schema.quantity;
  const field = schema.fields.find(f => f.key === (q.field || "quantity"));
  const lower = Math.max(1, Number(q.min ?? 1), Number(field?.min ?? 1));
  const upper = Math.min(Number(q.max ?? Number.MAX_SAFE_INTEGER), Number(field?.max ?? Number.MAX_SAFE_INTEGER));
  const step = Number(q.step ?? 1), base = Number(q.step_base ?? 0);
  if (!/^\d+$/.test(minimum) || !/^\d+$/.test(maximum) || !Number.isSafeInteger(min) || !Number.isSafeInteger(max) || min < lower || max > upper || min > max || !Number.isSafeInteger(step) || step <= 0)
    throw new Error("请填写服务允许范围内的最小值和最大值");
  const first = base + Math.ceil((min - base) / step) * step;
  const last = base + Math.floor((max - base) / step) * step;
  if (first > last) throw new Error("该数量范围内没有符合步长的数量");
  return String(first + Math.floor(random() * (Math.floor((last - first) / step) + 1)) * step);
}

export function importProductLinks(text: string): { link: string; quantity: string }[] {
  if (text.length > 100_000) throw new Error("批量内容过长");
  const lines = text.split(/\r?\n/).map(line => line.trim()).filter(Boolean);
  if (!lines.length) throw new Error("请填写订单内容");
  if (lines.length > MAX_BATCH_ROWS) throw new Error("每批最多 20 单，请分批提交");
  return lines.map((line, index) => {
    const parts = line.split(/[|\t]/).map(value => value.trim());
    if (parts.length > 2 || !parts[0]) throw new Error(`第 ${index + 1} 行：请填写链接，可在链接后用 | 分隔数量`);
    try { const url = new URL(parts[0]); if (!["http:", "https:"].includes(url.protocol)) throw new Error(); }
    catch { throw new Error(`第 ${index + 1} 行：请填写有效的 HTTP/HTTPS 链接`); }
    return { link: parts[0], quantity: parts[1] || "" };
  });
}
export interface BatchInput {
  line: number;
  productId: number;
  link: string;
  quantity: string;
}
export interface PurchaseIntent {
  productId: number;
  name: string;
  quoteId: string;
  requestId: string;
  amount: number;
  calculatedAmount?: string;
  payableAmount?: string;
  expiresAt: number;
  orderNo?: string;
  channel?: string;
  paid?: boolean;
  terminal?: boolean;
  error?: string;
  details?: { label: string; value: string }[];
}

export function parseBatch(text: string): BatchInput[] {
  if (text.length > 100_000) throw new Error("批量内容过长");
  const lines = text
    .split(/\r?\n/)
    .map((text, index) => ({ text, line: index + 1 }))
    .filter((row) => row.text.trim());
  if (!lines.length) throw new Error("请填写订单内容");
  if (lines.length > MAX_BATCH_ROWS)
    throw new Error(`每批最多 ${MAX_BATCH_ROWS} 单，请分批提交`);
  return lines.map(({ text, line }) => {
    const parts = text.split("|").map((value) => value.trim());
    if (parts.length !== 3 || !/^S[1-9]\d*$/i.test(parts[0]))
      throw new Error(`第 ${line} 行：请按 本站服务编号 | 链接 | 数量 填写`);
    const productId = Number(parts[0].slice(1));
    if (!Number.isSafeInteger(productId))
      throw new Error(`第 ${line} 行：服务编号无效`);
    try {
      const url = new URL(parts[1]);
      if (
        !["http:", "https:"].includes(url.protocol) ||
        !url.hostname ||
        parts[1].length > 4096
      )
        throw new Error();
    } catch {
      throw new Error(`第 ${line} 行：请填写有效的 HTTP/HTTPS 链接`);
    }
    if (
      !/^\d+$/.test(parts[2]) ||
      !Number.isSafeInteger(Number(parts[2])) ||
      Number(parts[2]) <= 0
    )
      throw new Error(`第 ${line} 行：数量须为正整数`);
    return { line, productId, link: parts[1], quantity: parts[2] };
  });
}

export function validateParameters(
  schema: SocialSchema,
  values: Record<string, string>,
): Record<string, string> {
  const errors: Record<string, string> = {};
  for (const field of schema.fields) {
    const value = values[field.key] ?? "";
    if (!value.trim()) {
      if (field.required) errors[field.key] = "请填写此项";
      continue;
    }
    if (field.max_length && [...value].length > field.max_length)
      errors[field.key] = "内容超过允许长度";
    if (field.type === "integer") {
      const n = Number(value);
      if (
        !/^-?\d+$/.test(value) ||
        !Number.isSafeInteger(n) ||
        (field.min !== undefined && n < Number(field.min)) ||
        (field.max !== undefined && n > Number(field.max))
      )
        errors[field.key] = "请输入范围内的整数";
    }
    if (field.type === "url") {
      try {
        const url = new URL(value);
        if (!["http:", "https:"].includes(url.protocol)) throw new Error();
      } catch {
        errors[field.key] = "请填写有效的 HTTP/HTTPS 链接";
      }
    }
    if (field.type === "enum" && !field.options?.includes(value))
      errors[field.key] = "请选择有效选项";
    if (field.type === "lines") {
      const lines = value.split("\n");
      if (field.disallow_blank_lines && lines.some((line) => !line.trim()))
        errors[field.key] = "请删除空行或末尾换行";
      const count =
        schema.quantity.lines_field === field.key &&
        schema.quantity.line_policy === "all"
          ? lines.length
          : lines.filter((line) => line.trim()).length;
      if (
        (field.min_items !== undefined && count < Number(field.min_items)) ||
        (field.max_items !== undefined && count > Number(field.max_items))
      )
        errors[field.key] = "填写行数不符合服务范围";
    }
  }
  const quantity = schema.quantity;
  if (quantity.mode === "explicit") {
    const key = quantity.field || "quantity",
      n = Number(values[key]);
    if (
      (quantity.min !== undefined && n < Number(quantity.min)) ||
      (quantity.max !== undefined && n > Number(quantity.max))
    )
      errors[key] = "请输入范围内的整数";
    if (
      quantity.step !== undefined &&
      (Number(quantity.step) <= 0 ||
        (n - Number(quantity.step_base ?? 0)) % Number(quantity.step) !== 0)
    )
      errors[key] = "服务数量不符合允许的步长";
  }
  if (
    quantity.mode === "range_per_event" &&
    Number(values[quantity.min_field || ""]) >
      Number(values[quantity.max_field || ""])
  )
    errors[quantity.max_field || "max"] = "最小数量不能大于最大数量";
  return errors;
}

export function batchParameters(
  schema: SocialSchema,
  row: BatchInput,
): Record<string, string> {
  const key = schema.quantity.field || "quantity";
  if (
    !schema.purchasable ||
    schema.quantity.mode !== "explicit" ||
    !schema.fields.some(
      (field) => field.key === "link" && field.type === "url",
    ) ||
    schema.fields.some(
      (field) => field.required && !["link", key].includes(field.key),
    )
  )
    throw new Error("该服务需要额外资料，请使用单笔下单");
  const values = { link: row.link, [key]: row.quantity };
  const errors = validateParameters(schema, values);
  if (Object.keys(errors).length) throw new Error(Object.values(errors)[0]);
  return values;
}

export function quoteUnits(rows: PurchaseIntent[]): bigint {
 let total=0n;
 for(const row of rows){const u=amountUnits(row.payableAmount,row.amount);
  if(u===null || u<=0n || !Number.isSafeInteger(row.amount) || Number((u+999n)/1000n)!==row.amount) throw new Error("订单金额无效"); total+=u;}
 if(total>BigInt(Number.MAX_SAFE_INTEGER)*1000n)throw new Error("订单总额超出支持范围"); return total;
}
export function quoteTotal(rows: PurchaseIntent[]): number { return Number((quoteUnits(rows)+999n)/1000n); }
export function quoteExact(rows: PurchaseIntent[]): string | undefined {
 if(!rows.length || rows.every(row=>row.payableAmount===undefined))return;
 const u=quoteUnits(rows);return `${u/100000n}.${String(u%100000n).padStart(5,"0")}`;
}

// Proto JSON omits numeric zero values, including a zero wallet fee.
export function walletQuoteMatches(
  quote: { fee_cents?: number; total_cents: number; base_cents: number;total_amount?:string;base_amount?:string },
  amount: number,
 exact?:string,
): boolean {
  return (
    Number(quote.fee_cents ?? 0) === 0 &&
    Number(quote.total_cents) === amount &&
    Number(quote.base_cents) === amount &&
    (exact===undefined || (sameAmount(quote.total_amount,exact) && sameAmount(quote.base_amount,exact)))
  );
}
