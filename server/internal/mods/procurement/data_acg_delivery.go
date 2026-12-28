package procurement

import (
	"context"
	"errors"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/procurementorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/cardpurchase"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// The product preference alone never authorizes counting a single ciphertext
// as N cards. Stamp only the receipt that was actually accepted as a bundle.
const bundleKey = "card_bundle_received"

// A downstream order receives one payload only when its provider explicitly
// confirms the exact number of units. Never infer this from len(cards)==1.
func (s *ProcureService) finalizeZCardBundle(ctx context.Context, po *ent.ProcurementOrder, qty int32, cards []string, amount int64) error {
	oi, err := s.repo.OrderItemInfo(ctx, po.OrderItemID)
	if err != nil {
		return err
	}
	pi, err := s.repo.ItemByProcurement(ctx, po.ID)
	if err != nil {
		return err
	}
	if po.UpstreamSourceSnapshot["driver"] != "zcard" || qty < 2 || qty != oi.Quantity || qty != pi.Quantity || len(cards) != 1 || strings.TrimSpace(cards[0]) == "" {
		return s.repo.MarkManual(ctx, po.ID, "上游整单交付数量或内容不符，请核实原单")
	}
	return s.finalizeReceipt(ctx, po.ID, oi.ProductID, oi.SubsiteID, cards, amount, true)
}

func (r *ProcureRepo) markCardBundle(ctx context.Context, po *ent.ProcurementOrder) error {
	snap := po.UpstreamSourceSnapshot
	if snap == nil {
		snap = map[string]any{}
	}
	if snap["driver"] != "zcard" {
		snap["driver"] = "acg_faka"
	}
	snap[bundleKey] = true
	return data.Client(ctx, r.data).ProcurementOrder.UpdateOneID(po.ID).SetUpstreamSourceSnapshot(snap).Exec(ctx)
}

func (s *ProcureService) finalizeACG(ctx context.Context, po *ent.ProcurementOrder, receipt *supplyport.ACGReceipt, lines []string, amount int64) error {
	oi, err := s.repo.OrderItemInfo(ctx, po.OrderItemID)
	if err != nil {
		return err
	}
	part, err := s.repo.ItemByProcurement(ctx, po.ID)
	if err != nil {
		return err
	}
	if part.Quantity != oi.Quantity {
		return s.repo.MarkManual(ctx, po.ID, "异次元采购数量与订单不一致，请核实原单")
	}
	if receipt.RequestNo != "" && receipt.RequestNo != po.DedupeKey {
		return s.repo.MarkManual(ctx, po.ID, "异次元查单请求号不一致，请核实原采购单")
	}
	whole := oi.Quantity > 1 && po.UpstreamSourceSnapshot["driver"] == "acg_faka" && po.UpstreamSourceSnapshot[cardpurchase.ACGWholeDelivery] == true
	switch {
	case strings.TrimSpace(receipt.Secret) == "" || oi.Quantity < 1:
		return errors.New("异次元交付内容或数量无效")
	case oi.Quantity == 1:
		lines = []string{receipt.Secret}
	case whole && receipt.Confirmed && len(lines) >= int(oi.Quantity):
		lines = []string{receipt.Secret}
	case whole || len(lines) != int(oi.Quantity):
		// Preserve all formatting while waiting for the operator. Never silently
		// interpret a short response or a paid-only response as a complete bundle.
		sealed, err := s.cipher.Seal(receipt.Secret, oi.ProductID, oi.SubsiteID)
		if err != nil {
			return err
		}
		reason := "异次元卡密行数与购买数量不符，请核实原单后恢复多行发货或人工补发"
		if whole && !receipt.Confirmed {
			reason = "异次元未提供完整发货状态，请核实原单后恢复多行发货"
		}
		return data.Tx(ctx, s.repo.data, func(ctx context.Context) error {
			if err := s.repo.MarkManual(ctx, po.ID, reason); err != nil {
				return err
			}
			old, err := s.repo.ReceivedContent(ctx, po.ID)
			if err != nil {
				return err
			}
			if len(old) > 0 {
				return ErrConcurrentUpdate
			}
			return s.repo.AttachReceivedContent(ctx, po.ID, [][]byte{sealed})
		})
	}
	return s.finalizeReceipt(ctx, po.ID, oi.ProductID, oi.SubsiteID, lines, amount, whole)
}

// recoverACG is an explicit admin operation. Query the original trade outside
// the transaction, then verify against the first encrypted receipt under lock.
// No purchase, refund or automatic retry path is reachable from this operation.
func (s *ProcureService) recoverACG(ctx context.Context, po *ent.ProcurementOrder) error {
	c := data.Client(ctx, s.repo.data)
	it, err := c.OrderItem.Get(ctx, po.OrderItemID)
	if err != nil {
		return err
	}
	if it.SubsiteID != tenancy.FromContext(ctx).SubsiteID || it.FulfillmentType != "upstream" || it.DeliveryKind != "card" || it.Quantity < 1 || po.UpstreamOrderID == "" || po.UpstreamRefundID != "" {
		return errors.New("没有可恢复的异次元原单")
	}
	switch po.Status {
	case procurementorder.StatusManual, procurementorder.StatusPolling, procurementorder.StatusSubmitted, procurementorder.StatusFulfilled:
	default:
		return ErrTransitionDenied
	}
	conn, err := c.SupplyConnection.Get(ctx, po.ConnectionID)
	if err != nil {
		return err
	}
	if driver, _ := po.UpstreamSourceSnapshot["driver"].(string); conn.Driver != "acg_faka" || (driver != "" && driver != "acg_faka") {
		return errors.New("原供货渠道不匹配")
	}
	pi, err := s.repo.ItemByProcurement(ctx, po.ID)
	if err != nil {
		return err
	}
	if pi.Quantity != it.Quantity || len(pi.ReceivedContent) == 0 {
		return errors.New("缺少可比对的采购回执，请核实后人工补发")
	}
	count, err := s.repo.deliveredCount(ctx, it.ID, it.Quantity)
	if err != nil {
		return err
	}
	if count >= int(it.Quantity) && po.Status == procurementorder.StatusFulfilled {
		return nil
	}
	if count != 0 || it.CanceledQuantity != 0 || it.FulfillmentStatus == "refunded" || it.FulfillmentStatus == "delivered" {
		return errors.New("已发货、已取消或已退款的商品不能恢复整单交付")
	}
	info, err := s.gw.Query(ctx, po.ConnectionID, po.UpstreamOrderID)
	if err != nil {
		return errors.New("异次元原单查询失败，原回执已保留")
	}
	if info == nil || info.Status != "delivered" || info.ACG == nil || strings.TrimSpace(info.ACG.Secret) == "" || len(info.Cards) < int(it.Quantity) {
		return errors.New("原单尚未发货或有效行数不足，请核实后人工补发")
	}
	if info.ACG.RequestNo != "" && info.ACG.RequestNo != po.DedupeKey {
		return errors.New("原单请求号不一致，已停止恢复")
	}
	return data.PurchaseRetry(ctx, s.repo.data, func(ctx context.Context) error {
		c := data.Client(ctx, s.repo.data)
		if err := c.Order.UpdateOneID(it.OrderID).AddVersion(0).Exec(ctx); err != nil {
			return err
		}
		current, err := s.repo.Get(ctx, po.ID)
		if err != nil {
			return err
		}
		fresh, err := c.OrderItem.Get(ctx, it.ID)
		if err != nil {
			return err
		}
		if fresh.OrderID != it.OrderID || fresh.Quantity != it.Quantity || fresh.ProductID != it.ProductID || fresh.SubsiteID != it.SubsiteID || fresh.CanceledQuantity != 0 || fresh.FulfillmentStatus == "refunded" || fresh.FulfillmentStatus == "delivered" {
			return ErrConcurrentUpdate
		}
		if current.Status != po.Status || current.OrderItemID != it.ID || current.ConnectionID != po.ConnectionID || current.UpstreamOrderID != po.UpstreamOrderID || current.UpstreamRefundID != "" {
			return ErrConcurrentUpdate
		}
		if err := s.repo.lockManualRecovery(ctx, current); err != nil {
			return err
		}
		busy, err := c.RefundOrder.Query().Where(refundorder.OrderID(it.OrderID), refundorder.StatusIn("created", "processing")).Exist(ctx)
		if err != nil {
			return err
		}
		if busy {
			return errors.New("退款待核对，不能恢复发货")
		}
		saved, err := s.repo.ReceivedContent(ctx, po.ID)
		if err != nil {
			return err
		}
		if len(saved) == 0 || (len(saved) != 1 && len(saved) != len(info.Cards)) {
			return errors.New("回执数量已变化，已停止恢复")
		}
		for i, ct := range saved {
			plain, e := s.cipher.Open(ct, it.ProductID, it.SubsiteID)
			if e != nil || (len(saved) == 1 && plain != info.ACG.Secret) || (len(saved) > 1 && plain != info.Cards[i]) {
				return errors.New("原单内容与本地采购回执不一致，已停止恢复")
			}
		}
		sealed, err := s.cipher.Seal(info.ACG.Secret, it.ProductID, it.SubsiteID)
		if err != nil {
			return err
		}
		if current.Status == procurementorder.StatusManual {
			n, err := c.ProcurementOrder.Update().Where(procurementorder.ID(po.ID), procurementorder.StatusEQ(current.Status)).SetStatus(procurementorder.StatusPolling).Save(ctx)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConcurrentUpdate
			}
		}
		if it.Quantity > 1 {
			if err := s.repo.markCardBundle(ctx, current); err != nil {
				return err
			}
		}
		if err := s.repo.AttachReceivedContent(ctx, po.ID, [][]byte{sealed}); err != nil {
			return err
		}
		return s.deliverReceipt(ctx, po.ID, info.Amount)
	})
}
