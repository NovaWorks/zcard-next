/** Exact settlement arithmetic. Undefined uses legacy cents; malformed decimals never fall back. */
export function amountUnits(value?: string, cents?: number): bigint | null {
 if (value === undefined || value === "") return Number.isSafeInteger(cents) && cents! >= 0 ? BigInt(cents!) * 1000n : null;
 const match = /^(\d{1,16})(?:\.(\d{1,5}))?$/.exec(value);
 if (!match) return null;
 return BigInt(match[1]) * 100000n + BigInt((match[2] || "").padEnd(5,"0"));
}
export function exactDecimal(value?: string): string | undefined {
 const units = amountUnits(value); if (units === null) return;
 return `${units / 100000n}.${String(units % 100000n).padStart(5,"0")}`;
}
export const sameAmount = (a?: string, b?: string) => amountUnits(a) !== null && amountUnits(a) === amountUnits(b);
export const fractionalCent = (value?: string) => { const units=amountUnits(value); return units!==null && units%1000n!==0n; };
