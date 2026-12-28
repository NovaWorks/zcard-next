package procurement

// 采购单仓储（/）：两表 CRUD + 状态机 CAS（非法迁移拒绝）。
//
// 状态机（）：
// pending → submitted（受理，记 upstream_order_id）
// pending → fulfilled（同步拿货成功）
// pending → rejected（永久错误：无映射/下架/余额不足）
// submitted → polling → fulfilled / rejected
// rejected → refunding → refunded（auto_refund 失败策略）| manual（人工终态）
// polling → manual（24h 卡死转人工）

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/platform/cardpurchase"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/platform/upstreamsource"
)

// 哨兵错误。
var (
	ErrNotFound          = errors.New("procurement: 采购单不存在")
	ErrTransitionDenied  = errors.New("procurement: 非法状态迁移")
	ErrConcurrentUpdate  = errors.New("procurement: 并发更新冲突")
	ErrDuplicatePurchase = errors.New("procurement: 该订单项已存在采购单")
)

// ProcureRepo 采购仓储。
type ProcureRepo struct {
	data *data.Data
}

// NewProcureRepo 构造。
func NewProcureRepo(d *data.Data) *ProcureRepo { return &ProcureRepo{data: d} }

// 合法迁移表（并发三通道汇聚同一终态只生效一次：CAS + 迁移表双保险）。
var allowedTransitions = map[string]map[string]bool{
	"pending":   {"manual": true, "submitted": true, "fulfilled": true, "rejected": true, "polling": true},
	"submitted": {"polling": true, "fulfilled": true, "rejected": true, "refunding": true, "manual": true},
	"polling":   {"fulfilled": true, "rejected": true, "refunding": true, "manual": true},
	"rejected":  {"refunding": true, "manual": true, "refunded": true},
	"refunding": {"refunded": true, "manual": true},
}

// transition 状态机 CAS（乐观锁 + 迁移表；并发到达同一终态只生效一次）。
func (r *ProcureRepo) transition(ctx context.Context, id uint64, from, to string, mutate func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne) error {
	cur, err := data.Client(ctx, r.data).ProcurementOrder.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		return err
	}
	if string(cur.Status) != from {
		return ErrTransitionDenied
	}
	if !allowedTransitions[from][to] {
		return fmt.Errorf("%w: %s → %s", ErrTransitionDenied, from, to)
	}
	upd := data.Client(ctx, r.data).ProcurementOrder.UpdateOneID(id).
		Where(procurementorder.StatusEQ(procurementorder.Status(from))).
		SetStatus(procurementorder.Status(to))
	if mutate != nil {
		upd = mutate(upd)
	}
	saved, err := upd.Save(ctx)
	if err != nil {
		return err
	}
	if saved == nil {
		return ErrConcurrentUpdate // 并发已迁移
	}
	return nil
}

// CreatePending 创建采购单（幂等：order_item_id 唯一 → 重复返回 ErrDuplicatePurchase）。
func (r *ProcureRepo) CreatePending(ctx context.Context, orderItemID, connectionID uint64, productCode string, quantity int32, failStrategy string, traceID string, sku ...string) (*ent.ProcurementOrder, error) {
	var p *ent.ProcurementOrder
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		// ACG checks request_no across ALL downstream accounts and stores CHAR(19).
		// Persist 95 random bits once; local order_item_id uniqueness independently
		// prevents concurrent payment events from creating another purchase.
		dedupe := rand.Text()[:19]
		upstreamSKU := ""
		if len(sku) > 0 {
			upstreamSKU = sku[0]
		}
		pageID := ""
		original, err := data.Client(ctx, r.data).OrderItem.Get(ctx, orderItemID)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if original != nil {
			pageID = upstreamsource.SnapshotPageID(original.UpstreamSourceSnapshot, connectionID, productCode)
		}
		source, err := data.CaptureUpstreamSource(ctx, data.Client(ctx, r.data), connectionID, productCode, upstreamSKU, "purchase", pageID)
		if err != nil {
			return err
		}
		if original != nil && source["driver"] == "acg_faka" {
			snap := original.UpstreamSourceSnapshot
			if snap[cardpurchase.ACGWholeDelivery] == true && snap["driver"] == source["driver"] && snap["connection_id"] == source["connection_id"] && snap["product_code"] == productCode && snap["sku_id"] == upstreamSKU {
				source[cardpurchase.ACGWholeDelivery] = true
			}
		}
		p, err = data.Client(ctx, r.data).ProcurementOrder.Create().
			SetOrderItemID(orderItemID).
			SetUpstreamSourceSnapshot(source).
			SetConnectionID(connectionID).
			SetStatus(procurementorder.StatusPending).
			SetFailStrategy(procurementorder.FailStrategy(failStrategy)).
			SetDedupeKey(dedupe).
			SetTraceID(traceID).
			Save(ctx)
		if err != nil {
			if ent.IsConstraintError(err) {
				return ErrDuplicatePurchase
			}
			return err
		}
		// 采购项（sku 快照）
		_, err = data.Client(ctx, r.data).ProcurementItem.Create().
			SetProcurementID(p.ID).
			SetUpstreamSku(productCode).
			SetQuantity(quantity).
			Save(ctx)
		if err != nil {
			return err
		}
		return nil
	})
	return p, err
}

// Get 采购单详情。
func (r *ProcureRepo) Get(ctx context.Context, id uint64) (*ent.ProcurementOrder, error) {
	p, err := data.Client(ctx, r.data).ProcurementOrder.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return p, nil
}

// GetByDownstreamOrderNo 按下游单号查采购单（回调接收定位用； E）。
func (r *ProcureRepo) GetByDownstreamOrderNo(ctx context.Context, downstreamOrderNo string) (*ent.ProcurementOrder, error) {
	po, err := data.Client(ctx, r.data).ProcurementOrder.Query().
		Where(procurementorder.DedupeKeyEQ(downstreamOrderNo)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return po, nil
}

// GetByOrderItem 按订单项查采购单（幂等判据）。
func (r *ProcureRepo) GetByOrderItem(ctx context.Context, orderItemID uint64) (*ent.ProcurementOrder, error) {
	p, err := data.Client(ctx, r.data).ProcurementOrder.Query().
		Where(procurementorder.OrderItemID(orderItemID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return p, nil
}

// List 采购单分页（按状态过滤）。
func (r *ProcureRepo) List(ctx context.Context, status string, page, pageSize int, orderNo ...string) ([]*ent.ProcurementOrder, int, error) {
	q := data.Client(ctx, r.data).ProcurementOrder.Query().Order(ent.Desc(procurementorder.FieldID))
	if len(orderNo) > 0 && strings.TrimSpace(orderNo[0]) != "" {
		c := data.Client(ctx, r.data)
		orders, err := c.Order.Query().Where(order.OrderNoEQ(strings.TrimSpace(orderNo[0]))).IDs(ctx)
		if err != nil {
			return nil, 0, err
		}
		ids, err := c.OrderItem.Query().Where(orderitem.OrderIDIn(orders...)).IDs(ctx)
		if err != nil {
			return nil, 0, err
		}
		q.Where(procurementorder.OrderItemIDIn(ids...))
	}
	if status != "" {
		q = q.Where(procurementorder.StatusEQ(procurementorder.Status(status)))
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return rows, total, err
}

// ListPollable only admits due work; unclaimed pending rows get a five-minute crash grace.
func (r *ProcureRepo) ListPollable(ctx context.Context, limit int) ([]*ent.ProcurementOrder, error) {
	now := time.Now().UTC()
	return data.Client(ctx, r.data).ProcurementOrder.Query().Where(
		procurementorder.StatusIn(procurementorder.StatusPending, procurementorder.StatusSubmitted, procurementorder.StatusPolling),
		procurementorder.Or(procurementorder.NextRetryAtLTE(now), procurementorder.And(procurementorder.NextRetryAtIsNil(), procurementorder.CreatedAtLT(now.Add(-5*time.Minute)))),
	).Order(ent.Asc(procurementorder.FieldNextRetryAt), ent.Asc(procurementorder.FieldID)).Limit(limit).All(ctx)
}

// MarkSubmitted 受理（pending → submitted，记 upstream_order_id + 退避）。
func (r *ProcureRepo) MarkSubmitted(ctx context.Context, id uint64, upstreamOrderID string, nextRetryAt time.Time) error {
	return r.transition(ctx, id, "pending", "submitted", func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne {
		return upd.SetUpstreamOrderID(upstreamOrderID).SetNextRetryAt(nextRetryAt)
	})
}

// MarkPolling submitted/pending → polling（轮询前）。
func (r *ProcureRepo) MarkPolling(ctx context.Context, id uint64) error {
	return r.transition(ctx, id, "submitted", "polling", func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne {
		return upd.SetLastPollAt(time.Now().UTC())
	})
}

// MarkFulfilled 采购完成（submitted/polling/pending → fulfilled）。
func (r *ProcureRepo) MarkFulfilled(ctx context.Context, id uint64) error {
	// 允许 pending/submitted/polling 三个来源（同步拿货/轮询/巡检汇聚）
	for _, from := range []string{"pending", "submitted", "polling"} {
		err := r.transition(ctx, id, from, "fulfilled", nil)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrTransitionDenied) && !errors.Is(err, ErrConcurrentUpdate) {
			return err
		}
	}
	return ErrTransitionDenied
}

// MarkRejected 永久错误（→ 失败策略分流）。
func (r *ProcureRepo) MarkRejected(ctx context.Context, id uint64, reason string) error {
	for _, from := range []string{"pending", "submitted", "polling"} {
		err := r.transition(ctx, id, from, "rejected", func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne {
			return upd.SetLastError(reason)
		})
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrTransitionDenied) && !errors.Is(err, ErrConcurrentUpdate) {
			return err
		}
	}
	return ErrTransitionDenied
}

// MarkRefunding rejected → refunding（auto_refund 分流开始）。
func (r *ProcureRepo) MarkRefunding(ctx context.Context, id uint64) error {
	return r.transition(ctx, id, "rejected", "refunding", nil)
}

// MarkRefunded refunding → refunded（上游退款成功）。
func (r *ProcureRepo) MarkRefunded(ctx context.Context, id uint64, upstreamRefundID string) error {
	return r.transition(ctx, id, "refunding", "refunded", func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne {
		return upd.SetUpstreamRefundID(upstreamRefundID)
	})
}

// MarkManual → manual（人工终态：失败策略分流 / 24h 卡死）。
func (r *ProcureRepo) MarkManual(ctx context.Context, id uint64, reason string) error {
	return data.Tx(ctx, r.data, func(ctx context.Context) error {
		client := data.Client(ctx, r.data)
		po, err := client.ProcurementOrder.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := r.lockManualRecovery(ctx, po); err != nil {
			return err
		}
		if po.Status == procurementorder.StatusFulfilled {
			n, err := client.ProcurementOrder.Update().Where(procurementorder.ID(id), procurementorder.StatusEQ(po.Status)).SetStatus(procurementorder.StatusManual).SetLastError(reason).Save(ctx)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConcurrentUpdate
			}
		} else if err := r.markManual(ctx, id, reason); err != nil {
			return err
		}
		it, err := client.OrderItem.Get(ctx, po.OrderItemID)
		if ent.IsNotFound(err) {
			return nil
		} // Keep orphaned historic procurements actionable.
		if err != nil {
			return err
		}
		o, err := client.Order.Get(ctx, it.OrderID)
		if err != nil {
			return err
		}
		switch o.Status {
		case order.StatusPaid, order.StatusFulfilling, order.StatusPartiallyDelivered:
		default:
			return nil
		}
		if err := client.OrderItem.UpdateOneID(it.ID).SetFulfillmentStatus("manual").Exec(ctx); err != nil {
			return err
		}
		return client.OrderStatusEvent.Create().SetOrderID(o.ID).SetFromStatus(string(o.Status)).SetToStatus(string(o.Status)).SetEvent("fulfillment_manual").SetOperator("system").SetReason(fitEventReason(reason)).Exec(ctx)
	})
}

// maxEventReasonBytes 是订单状态事件 reason 列的字节上限。
const maxEventReasonBytes = 255

// fitEventReason 转人工的原因可能带着上游原因（last_error 保留全文），写进订单状态事件时按字节截断，不切坏多字节字符。
func fitEventReason(reason string) string {
	if len(reason) <= maxEventReasonBytes {
		return reason
	}
	end := 0
	for i := range reason {
		if i > maxEventReasonBytes {
			break
		}
		end = i
	}
	return reason[:end]
}

func (r *ProcureRepo) markManual(ctx context.Context, id uint64, reason string) error {
	for _, from := range []string{"pending", "rejected", "submitted", "polling", "refunding"} {
		err := r.transition(ctx, id, from, "manual", func(upd *ent.ProcurementOrderUpdateOne) *ent.ProcurementOrderUpdateOne {
			return upd.SetLastError(reason)
		})
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrTransitionDenied) && !errors.Is(err, ErrConcurrentUpdate) {
			return err
		}
	}
	return ErrTransitionDenied
}

// BumpRetry 退避推进（retry_count+1，next_retry_at 后移）。
func (r *ProcureRepo) BumpRetry(ctx context.Context, id uint64, nextRetryAt time.Time, lastErr string) error {
	_, err := data.Client(ctx, r.data).ProcurementOrder.UpdateOneID(id).
		AddRetryCount(1).
		SetLastPollAt(time.Now().UTC()).
		SetNextRetryAt(nextRetryAt).
		SetLastError(lastErr).
		Save(ctx)
	return err
}

// AttachReceivedContent 落采购项密文（到手即加密 ：received_content 全密文）。
func (r *ProcureRepo) AttachReceivedContent(ctx context.Context, procurementID uint64, contents [][]byte) error {
	item, err := data.Client(ctx, r.data).ProcurementItem.Query().
		Where(procurementitem.ProcurementID(procurementID)).
		Only(ctx)
	if err != nil {
		return err
	}
	// 单 SKU 采购项：多卡密以行序列化存储（JSON 数组 of base64）
	rows := make([]string, 0, len(contents))
	for _, c := range contents {
		rows = append(rows, encodeB64(c))
	}
	_, err = data.Client(ctx, r.data).ProcurementItem.UpdateOneID(item.ID).
		SetReceivedContent(rows).
		Save(ctx)
	return err
}

// ReceivedContent 读采购项密文（[][]byte）。
func (r *ProcureRepo) ReceivedContent(ctx context.Context, procurementID uint64) ([][]byte, error) {
	item, err := data.Client(ctx, r.data).ProcurementItem.Query().
		Where(procurementitem.ProcurementID(procurementID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(item.ReceivedContent))
	for _, s := range item.ReceivedContent {
		out = append(out, decodeB64(s))
	}
	return out, nil
}

// EnsureTraceID 采购单 trace_id（排障贯穿）。
func (r *ProcureRepo) EnsureTraceID(ctx context.Context, id uint64, traceID string) error {
	if traceID == "" {
		return nil
	}
	_, err := data.Client(ctx, r.data).ProcurementOrder.UpdateOneID(id).SetTraceID(traceID).Save(ctx)
	return err
}

// ItemByProcurement 采购项（sku 快照/成本）。
func (r *ProcureRepo) ItemByProcurement(ctx context.Context, procurementID uint64) (*ent.ProcurementItem, error) {
	item, err := data.Client(ctx, r.data).ProcurementItem.Query().
		Where(procurementitem.ProcurementID(procurementID)).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return item, nil
}

// OrderItemInfo 订单项上下文（order_id / product_id / subsite_id——交付出口与加密 AAD 需要）。
type OrderItemInfo struct {
	ProductName, SkuName string
	OrderID              uint64
	ProductID            uint64
	SubsiteID            uint64
	Quantity             int32
}

// OrderItemInfo 按 order_item_id 查订单项上下文。
func (r *ProcureRepo) OrderItemInfo(ctx context.Context, orderItemID uint64) (*OrderItemInfo, error) {
	it, err := data.Client(ctx, r.data).OrderItem.Get(ctx, orderItemID)
	if err != nil {
		return nil, err
	}
	return &OrderItemInfo{ProductName: it.ProductName, SkuName: it.SkuName, OrderID: it.OrderID, ProductID: it.ProductID, SubsiteID: it.SubsiteID, Quantity: it.Quantity}, nil
}

// OrderIDOf 采购单 → 订单 ID（失败策略退款需要；经 order_item 反查）。
func (r *ProcureRepo) OrderIDOf(ctx context.Context, procurementID uint64) (uint64, error) {
	po, err := r.Get(ctx, procurementID)
	if err != nil {
		return 0, err
	}
	it, err := data.Client(ctx, r.data).OrderItem.Get(ctx, po.OrderItemID)
	if err != nil {
		return 0, err
	}
	return it.OrderID, nil
}
