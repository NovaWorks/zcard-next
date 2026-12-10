package payment

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/socialoperation"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/socialtask"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"time"
)

// RefundSocial credits only the increase in confirmed cumulative entitlement.
// Native order refunds, wallet entries and the task checkpoint commit atomically.
func (r *PaymentRepoImpl) RefundSocial(ctx context.Context, taskID string) (refundID uint64, err error) {
	err = data.Tx(ctx, r.data, func(ctx context.Context) error {
		c := data.Client(ctx, r.data)
		if e := c.SocialTask.UpdateOneID(taskID).AddVersion(0).Exec(ctx); e != nil {
			return e
		}
		row, e := c.SocialTask.Get(ctx, taskID)
		if e != nil {
			return e
		}
		if row.Role != "retail" {
			return refundInvalid("非零售服务退款")
		}
		o, e := c.Order.Get(ctx, row.OrderID)
		if e != nil {
			return e
		}
		if o.TotalUnits > 0 {
			refundID, e = r.refundSocialUnits(ctx, row, o)
			return e
		}
		items, e := c.OrderItem.Query().Where(orderitem.OrderID(o.ID)).All(ctx)
		if e != nil {
			return e
		}
		var item *ent.OrderItem
		for _, it := range items {
			if it.ID == row.OrderItemID {
				item = it
			}
		}
		if item == nil || item.DeliveryKind != "social_service" || o.UserID != row.UserID || o.SubsiteID != row.SubsiteID || !money.SupplySettlementCurrency(o.BaseCurrency) || o.CommerceVersion != 0 || item.PaidAmount != row.RetailPaidAmount {
			return refundInvalid("服务零售订单身份或金额异常")
		}
		if e := c.Order.UpdateOneID(o.ID).AddVersion(0).Exec(ctx); e != nil {
			return e
		}
		paid, e := c.Payment.Query().Where(payment.OrderID(o.ID), payment.StatusEQ(payment.StatusSuccess), payment.ReviewReason("")).Only(ctx)
		if e != nil || !paymentMatchesOrderCurrency(paid, o) || paid.Amount-paid.Fee != o.TotalAmount {
			return refundInvalid("服务实付款凭证异常")
		}
		target, e := data.SocialTaskRefundTarget(row)
		if e != nil {
			return e
		}
		entitlement, has, e := data.SocialRetailRefundLimit(ctx, c, o.ID)
		if e != nil {
			return e
		}
		if !has {
			return refundInvalid("服务订单凭证缺失")
		}
		if o.UserID == 0 {
			// No wallet belongs to a guest. Queue a gateway refund for manual review;
			// never mark the buyer as credited before a verified refund receipt.
			if row.RefundID == 0 && target > row.RetailRefundedAmount {
				key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("social-guest:%s:%d", row.ID, target))))
				receipt, e := c.RefundOrder.Create().SetOrderID(o.ID).SetAmount(target - row.RetailRefundedAmount).SetChannel(refundorder.ChannelGateway).SetRequestKey(key).SetReason("游客服务退款已确认，请核实原支付渠道后退款").SetStatus(refundorder.StatusCreated).Save(ctx)
				if e != nil {
					return e
				}
				refundID = receipt.ID
			} else {
				refundID = row.RefundID
			}
			return c.SocialTask.UpdateOneID(row.ID).SetRetailRefundState("pending").SetRefundID(refundID).SetPhase("review").SetLeaseUntil(0).SetLastError("guest_gateway_refund_review").Exec(ctx)
		}
		rows, e := c.RefundOrder.Query().Where(refundorder.OrderID(o.ID)).All(ctx)
		if e != nil {
			return e
		}
		var refunded int64
		for _, rf := range rows {
			if rf.Status == refundorder.StatusCreated || rf.Status == refundorder.StatusProcessing {
				return refundInvalid("已有退款待核对")
			}
			if rf.Status == refundorder.StatusSucceeded {
				if rf.Amount < 0 || rf.Amount > o.TotalAmount-refunded {
					return refundInvalid("历史退款金额异常")
				}
				refunded += rf.Amount
			}
		}
		if refunded > entitlement {
			return refundInvalid("退款超过已确认服务额度，请核对")
		}
		refundID = row.RefundID
		if target < row.RetailRefundedAmount {
			return refundInvalid("服务退款额度倒退，请核对")
		}
		credit := min(target-row.RetailRefundedAmount, entitlement-refunded)
		if credit > 0 {
			receipt, e := r.RefundToWallet(ctx, o.ID, credit, &refunded, "服务供货已确认退款", 0)
			if e != nil {
				return e
			}
			refundID = receipt.ID
			key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("social_refund:%s:%s:%d", row.ID, row.RefundReference, target))))
			if e = c.RefundOrder.UpdateOneID(receipt.ID).SetRequestKey(key).SetUpstreamRefundID(fmt.Sprintf("%x", sha256.Sum256([]byte(row.RefundReference)))).Exec(ctx); e != nil {
				return e
			}
		}
		phase := "query"
		status := "partially_refunded"
		if target == row.RetailPaidAmount {
			status = "succeeded"
			pending, e := c.SocialOperation.Query().Where(socialoperation.TaskID(row.ID), socialoperation.StatusIn("pending", "unknown")).Exist(ctx)
			if e != nil {
				return e
			}
			if !pending {
				phase = "done"
			}
		}
		if e = c.OrderItem.UpdateOneID(row.OrderItemID).SetRefundedAmount(target).Exec(ctx); e != nil {
			return e
		}
		return c.SocialTask.Update().Where(socialtask.ID(row.ID), socialtask.Role("retail")).SetRetailRefundedAmount(target).SetRetailRefundState(status).SetRefundID(refundID).SetPhase(phase).SetLeaseUntil(0).SetAttempts(0).SetLastError("").SetNextRunAt(time.Now().Add(10 * time.Second).Unix()).Exec(ctx)
	})
	return
}
