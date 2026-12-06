import { request } from "../request";

// ── 订单管理 ──

export function fetchOrders(params?: {
  status?: string;
  shipping_status?: string;
  cursor?: number;
  limit?: number;
  keyword?: string;
  start_time?: number;
  end_time?: number;
  time_field?: string;
  channel_id?: number;
  channel_code?: string;
  product_id?: number;
}) {
  return request({
    url: "/api/v1/admin/orders",
    method: "get",
    params,
  });
}

export function deleteOrders(orderNos: string[]) {
  return request({
    url: "/api/v1/admin/orders/delete",
    method: "post",
    data: { order_nos: orderNos },
  });
}

export function fetchOrder(orderNo: string) {
  return request({
    url: `/api/v1/admin/orders/${orderNo}`,
  });
}

export function cancelOrder(orderNo: string, reason: string) {
  return request({
    url: `/api/v1/admin/orders/${orderNo}/cancel`,
    method: "post",
    data: { reason },
  });
}

// ── 退款（payment 域，order:refund 超管专属）──

export function createRefund(data: {
  request_key?: string;
  item_allocations_json?: string;
  external_confirmed?: boolean;
  external_reference?: string;
  expected_refunded_cents: number;
  expected_refunded_fee_cents?: number;
  fee_cents?: number;
  order_no: string;
  amount_cents: number;amount?:string; cost_amount?:string; paid_amount?:string; refunded_amount?:string;
  channel: string; // wallet | gateway | upstream
  reason?: string;
}) {
  return request({ url: "/api/v1/admin/refunds", method: "post", data });
}

export function fetchRefunds(status?: string, order_no?: string, before_id?: number) {
  return request({ url: "/api/v1/admin/refunds", params: {status, order_no, before_id} });
}

// ── 履约（fulfillment 域）──

export function fetchPendingDeliveries(page = 1, pageSize = 20) {
  return request({
    url: "/api/v1/admin/fulfillment/pending",
    params: { page, page_size: pageSize },
  });
}

export function manualDeliver(
  orderNo: string,
  data: {
    order_item_id?: number;
    service_content?: string;
    content?: string;
    logistics_no?: string;
    remark?: string;
  },
) {
  return request({ url: `/api/v1/admin/fulfillment/${orderNo}/deliver`, method: "post", data });
}

export function fetchDeliveries(orderNo: string, page = 1, pageSize = 20, orderItemId?: number) {
  return request({
    url: "/api/v1/admin/fulfillment",
    params: { order_no: orderNo, page, page_size: pageSize, order_item_id: orderItemId },
  });
}

export function startService(orderNo: string, itemId: number) {
  return request({
    url: `/api/v1/admin/fulfillment/${orderNo}/start`,
    method: "post",
    data: { order_item_id: itemId },
  });
}
