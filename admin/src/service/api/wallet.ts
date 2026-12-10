import { request } from "../request";

// ── 钱包管理 ──

export interface WalletBalance {
 available_amount?:string;locked_amount?:string;total_amount?:string;
  user_id: number;
  available_cents: number;
  locked_cents: number;
  total_cents: number;
}

export interface WalletTransaction {
  currency?: string;
 amount?:string;balance_before?:string;balance_after?:string;
  display_reference?: string;
  id: number;
  direction: string;
  type: string;
  amount_cents: number;
  balance_before_cents: number;
  balance_after_cents: number;
  reference: string;
  remark: string;
  created_at: number;
}

/** 查询指定用户余额 */
export function fetchWalletBalance(userId: number) {
  return request({
    url: `/api/v1/admin/wallet/${userId}`,
  });
}

/** 手动调账（正=入账 负=扣减） */
export function adjustWalletBalance(
  userId: number,
  data: { amount_cents: number; reason: string },
) {
  return request({
    url: `/api/v1/admin/wallet/${userId}/adjust`,
    method: "post",
    data,
  });
}

/** 积分调整（正=增加 负=扣减），返回调整后积分余额 */
export function adjustWalletPoints(userId: number, points: number, reason: string) {
  return request({
    url: `/api/v1/admin/wallet/${userId}/adjust-points`,
    method: "post",
    data: { user_id: userId, points, reason },
  });
}

/** 查询指定用户流水（分页） */
export function fetchWalletTransactions(
  userId: number,
  params?: { page?: number; page_size?: number },
) {
  return request({
    url: `/api/v1/admin/wallet/${userId}/transactions`,
    method: "get",
    params,
  });
}

// ── 提现单（wallet:withdraw / withdraw_review）──

export function fetchWithdrawals(params?: { status?: string; page?: number; page_size?: number }) {
  return request({ url: "/api/v1/admin/wallet/withdrawals", params });
}

export function reviewWithdrawal(id: number, approve: boolean, reason?: string) {
  return request({ url: `/api/v1/admin/wallet/withdrawals/${id}/review`, method: "post", data: { approve, reason } });
}

export function payWithdrawal(id: number, receipt?: string) {
  return request({ url: `/api/v1/admin/wallet/withdrawals/${id}/pay`, method: "post", data: { receipt } });
}

// ── 礼品卡（giftcard:read / write）──

export function fetchGiftcardBatches(page = 1, pageSize = 20) {
  return request({ url: "/api/v1/admin/wallet/giftcard-batches", params: { page, page_size: pageSize } });
}

export function deleteGiftcardBatch(id: number | string) {
  return request({ url: `/api/v1/admin/wallet/giftcard-batches/${id}`, method: "delete" });
}

export function createGiftcardBatch(data: { batch_no: string; name: string; amount_cents: number; quantity: number }) {
  return request({ url: "/api/v1/admin/wallet/giftcard-batches", method: "post", data });
}
