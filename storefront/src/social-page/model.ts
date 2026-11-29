import type { SocialSchema } from "../api/social";

export const MAX_BATCH_ROWS = 20;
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

export function quoteTotal(rows: PurchaseIntent[]): number {
  let total = 0;
  for (const row of rows) {
    if (
      !Number.isSafeInteger(row.amount) ||
      row.amount <= 0 ||
      !Number.isSafeInteger(total + row.amount)
    )
      throw new Error("订单总额超出支持范围");
    total += row.amount;
  }
  return total;
}

// Proto JSON omits numeric zero values, including a zero wallet fee.
export function walletQuoteMatches(
  quote: { fee_cents?: number; total_cents: number; base_cents: number },
  amount: number,
): boolean {
  return (
    Number(quote.fee_cents ?? 0) === 0 &&
    Number(quote.total_cents) === amount &&
    Number(quote.base_cents) === amount
  );
}
