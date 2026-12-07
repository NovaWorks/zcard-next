// 市场结账小窗：打开窗口与校验小窗消息。纯函数，不依赖 Vue，便于单测。
// 安全要点：
// - 只有结账小窗保留 opener（决定 7），其他弹窗照旧切断；
// - 小窗消息只是“可以开始查了”的信号，阶段一律以服务端进度为准；
// - 结账地址可能带配对码片段，不写日志、不存储。

export const CHECKOUT_MESSAGE_TYPE = "zcard-market-checkout";
export const CHECKOUT_WINDOW_NAME = "zcard-market-checkout";
const NONCE = /^[a-f0-9]{32}$/;
// 与服务端重试接口的订单号格式一致。
const ORDER_ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;

/** 一次结账的内存态（刷新页面即丢失，之后只靠查询发现付款）。 */
export interface CheckoutSession {
  popup: Window | null;
  marketOrigin: string;
  nonce: string;
  url: string;
  closedSeen: boolean;
}

/** 从结账地址解析市场来源；只接受 http(s)，其他一律返回空串。 */
export function checkoutOrigin(url: string): string {
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" && u.protocol !== "http:") return "";
    if (u.username || u.password) return "";
    return u.origin;
  } catch {
    return "";
  }
}

/** 新建结账会话；地址或随机数不合格时返回 undefined（调用方关闭空窗）。 */
export function checkoutSession(
  url: string | undefined,
  nonce: string | undefined,
  popup: Window | null,
): CheckoutSession | undefined {
  if (!url || !nonce || !NONCE.test(nonce)) return undefined;
  const marketOrigin = checkoutOrigin(url);
  if (!marketOrigin) return undefined;
  return { popup, marketOrigin, nonce, url, closedSeen: false };
}

interface SignalEvent {
  origin: string;
  source: unknown;
  data: unknown;
}

/**
 * 校验小窗消息。返回 null 表示不是本次结账的信号（一律忽略）；
 * 否则返回订单号（格式不对时为空串，仍可作为信号触发一次查询）。
 * 条件：来源等于市场 origin、发送窗口就是本次打开的小窗、类型与随机数都对。
 */
export function checkoutSignal(
  event: SignalEvent,
  session: CheckoutSession,
): string | null {
  if (!session.popup || event.source !== session.popup) return null;
  if (!session.marketOrigin || event.origin !== session.marketOrigin)
    return null;
  const data = event.data as Record<string, unknown> | null;
  if (!data || typeof data !== "object") return null;
  if (data.type !== CHECKOUT_MESSAGE_TYPE) return null;
  if (typeof data.nonce !== "string" || data.nonce !== session.nonce)
    return null;
  return typeof data.orderId === "string" && ORDER_ID.test(data.orderId)
    ? data.orderId
    : "";
}

function features() {
  const width = 480,
    height = 760;
  const left = Math.max(0, window.screenX + (window.outerWidth - width) / 2);
  const top = Math.max(0, window.screenY + (window.outerHeight - height) / 2);
  return `popup,width=${width},height=${height},left=${left},top=${top}`;
}

/**
 * 在点击回调里同步打开结账小窗（避开弹窗拦截）。默认先开空白页，拿到地址后再
 * location.replace；注意这里不置空 opener，小窗要靠它回传信号。
 */
export function openCheckoutWindow(url = "about:blank"): Window | null {
  return window.open(url, CHECKOUT_WINDOW_NAME, features());
}
