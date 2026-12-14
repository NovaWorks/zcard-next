import { amountUnits } from './precise';

/** DB/API amounts are always hundredths of the base currency. Display precision
 * and exchange rates must never change form input/output units. */
export function displayPrecision(value: unknown): number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= 8 ? value : 2;
}

function decimalParts(value: string): { numerator: bigint; denominator: bigint } {
  const match = /^([+-]?)(\d+)(?:\.(\d+))?(?:e([+-]?\d+))?$/i.exec(value.trim());
  if (!match || value.length > 100) throw new RangeError('金额格式不正确');
  const exponent = Number(match[4] || 0) - (match[3]?.length || 0);
  if (!Number.isInteger(exponent) || Math.abs(exponent) > 30) throw new RangeError('金额超出范围');
  let numerator = BigInt(match[2] + (match[3] || '')) * (match[1] === '-' ? -1n : 1n);
  let denominator = 1n;
  if (exponent >= 0) numerator *= 10n ** BigInt(exponent);
  else denominator = 10n ** BigInt(-exponent);
  return { numerator, denominator };
}

export function toCents(value: number | string): number {
  const { numerator, denominator } = decimalParts(String(value));
  const scaled = numerator * 100n;
  if (scaled % denominator !== 0n) throw new RangeError('金额最多精确到分（小数点后两位）');
  const cents = Number(scaled / denominator);
  if (!Number.isSafeInteger(cents)) throw new RangeError('金额超出范围');
  return cents;
}

export function fromCents(value: number): number {
  return Number.isSafeInteger(value) ? value / 100 : 0;
}

export function formatCents(value: number, precision: number, rate = '1'): string {
  const digits = displayPrecision(precision);
  const cents = BigInt(Number.isSafeInteger(value) ? value : 0);
  let exchange = { numerator: 1n, denominator: 1n };
  try { const parsed = decimalParts(rate); if (parsed.numerator > 0n) exchange = parsed; } catch { /* same-currency fallback */ }
  return formatFraction(cents * exchange.numerator, 100n * exchange.denominator, digits);
}

// Round the exact settlement value only for display. Legacy cents can be rounded up.
export function formatSettlementAmount(value: string | undefined, precision: number): string | undefined {
  if (typeof value !== 'string') return;
  const negative = value.startsWith('-');
  const units = amountUnits(negative ? value.slice(1) : value);
  if (units === null) return;
  return formatFraction(negative ? -units : units, 100000n, displayPrecision(precision));
}

// Add decimal prices before applying the configured display precision.
export function formatDecimalTotal(values: string[], precision: number): string | undefined {
  if (!values.length) return;
  try {
    const parts = values.map(decimalParts);
    const denominator = parts.reduce((max, part) => part.denominator > max ? part.denominator : max, 1n);
    const numerator = parts.reduce((sum, part) => sum + part.numerator * (denominator / part.denominator), 0n);
    if (numerator <= 0n || parts.some(part => part.numerator <= 0n)) return;
    return formatFraction(numerator, denominator, displayPrecision(precision));
  } catch {
    return;
  }
}

function formatFraction(value: bigint, denominator: bigint, digits: number): string {
  const numerator = value * 10n ** BigInt(digits);
  const abs = numerator < 0n ? -numerator : numerator;
  const rounded = (abs * 2n + denominator) / (denominator * 2n);
  const str = rounded.toString().padStart(digits + 1, '0');
  // Keep up to the configured precision, trimming only zeros beyond two places.
  // Explicit zero/one-place currency displays retain their original format.
  const fraction = digits > 2 ? str.slice(-digits, -digits + 2) + str.slice(-digits + 2).replace(/0+$/, '') : str.slice(-digits);
  const body = digits ? `${str.slice(0, -digits)}.${fraction}` : str;
  return numerator < 0n && rounded !== 0n ? `-${body}` : body;
}
