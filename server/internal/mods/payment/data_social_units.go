package payment

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/socialoperation"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"time"
)

func (r *PaymentRepoImpl) refundSocialUnits(ctx context.Context, row *ent.SocialTask, o *ent.Order) (uint64, error) {
	c := data.Client(ctx, r.data)
	if e := c.Order.UpdateOneID(o.ID).AddVersion(0).Exec(ctx); e != nil {
		return 0, e
	}
	it, e := c.OrderItem.Get(ctx, row.OrderItemID)
	if e != nil {
		return 0, e
	}
	if it.OrderID != o.ID || it.DeliveryKind != "social_service" || row.SubsiteID != o.SubsiteID || !money.SupplySettlementCurrency(o.BaseCurrency) || o.CommerceVersion != 0 || row.UserID != o.UserID || money.ResolveUnits(it.PaidUnits, it.PaidAmount) != money.ResolveUnits(row.RetailPaidUnits, row.RetailPaidAmount) {
		return 0, refundInvalid("精确服务订单身份异常")
	}
	paid, e := c.Payment.Query().Where(payment.OrderID(o.ID), payment.StatusEQ(payment.StatusSuccess), payment.ReviewReason("")).Only(ctx)
	if e != nil || !paymentMatchesOrderCurrency(paid, o) || money.ResolveUnits(paid.AmountUnits, paid.Amount)-money.UnitsFromCents(paid.Fee) != o.TotalUnits {
		return 0, refundInvalid("精确服务付款凭证异常")
	}
	target, e := data.SocialTaskRefundTargetUnits(row)
	if e != nil {
		return 0, e
	}
	entitlement, e := data.SocialRetailRefundLimitUnits(ctx, c, o.ID)
	if e != nil {
		return 0, e
	}
	if o.BaseCurrency == "USD" {
		currency, err := r.paymentBaseCurrency(ctx, paid)
		if err != nil || currency != o.BaseCurrency {
			return 0, refundInvalid("精确服务付款币种不符")
		}
	}
	if o.UserID == 0 || o.BaseCurrency == "USD" && paid.DriverSnapshot != "wallet" {
		if row.RefundID == 0 && target > row.RetailRefundedUnits {
			key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("social-gateway-units:%s:%d", row.ID, target))))
			receipt, err := c.RefundOrder.Create().SetOrderID(o.ID).SetAmount(money.CeilCents(target - row.RetailRefundedUnits)).SetAmountUnits(target - row.RetailRefundedUnits).SetChannel(refundorder.ChannelGateway).SetRequestKey(key).SetReason("服务精确退款已确认，请核对原支付渠道").SetStatus(refundorder.StatusCreated).Save(ctx)
			if err != nil {
				return 0, err
			}
			row.RefundID = receipt.ID
		}
		return row.RefundID, c.SocialTask.UpdateOneID(row.ID).SetRetailRefundState("pending").SetRefundID(row.RefundID).SetPhase("review").SetLeaseUntil(0).SetLastError("guest_gateway_refund_review").Exec(ctx)
	}
	previous := money.ResolveUnits(row.RetailRefundedUnits, row.RetailRefundedAmount)
	if target < previous {
		return 0, refundInvalid("精确退款额度倒退")
	}
	refundQuery := c.RefundOrder.Query().Where(refundorder.OrderID(o.ID))
	if r.data.Dialect != db.SQLite {
		refundQuery.ForUpdate()
	}
	refunds, e := refundQuery.All(ctx)
	if e != nil {
		return 0, e
	}
	refunded := int64(0)
	for _, rf := range refunds {
		if rf.Status == refundorder.StatusCreated || rf.Status == refundorder.StatusProcessing {
			return 0, refundInvalid("已有退款待核对")
		}
		if rf.Status == refundorder.StatusSucceeded {
			u := money.ResolveUnits(rf.AmountUnits, rf.Amount)
			if !money.ValidUnits(u) || u > o.TotalUnits-refunded {
				return 0, refundInvalid("历史精确退款金额异常")
			}
			refunded += u
		}
	}
	if refunded > entitlement || refunded > o.TotalUnits {
		return 0, refundInvalid("精确退款超过已确认额度")
	}
	credit := min(target-previous, entitlement-refunded)
	refundID := row.RefundID
	if credit > 0 {
		if r.wallet == nil {
			return 0, refundInvalid("余额账本不可用")
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("social_units:%s:%s:%d", row.ID, row.RefundReference, target))))
		receipt, e := c.RefundOrder.Create().SetOrderID(o.ID).SetAmount(money.CeilCents(credit)).SetAmountUnits(credit).SetChannel(refundorder.ChannelWallet).SetRequestKey(key).SetReason("服务供货已确认精确退款").SetStatus(refundorder.StatusSucceeded).Save(ctx)
		if e != nil {
			return 0, e
		}
		refundID = receipt.ID
		if e = r.wallet.CreditInTx(ctx, walletport.Entry{UserID: o.UserID, Direction: "in", Type: "refund", AmountUnits: credit, OrderID: o.ID, Reference: fmt.Sprintf("order_refund:%d", refundID), Remark: "服务订单 " + o.OrderNo + " 退款 " + money.FormatUnits(credit)}); e != nil {
			return 0, e
		}
		full := refunded+credit == o.TotalUnits
		next := o.Status
		event := "refund_partial"
		update := c.Order.UpdateOneID(o.ID).AddVersion(1)
		if full {
			next = "refunded"
			event = "refunded"
			update.SetStatus(next)
		}
		if e = update.Exec(ctx); e != nil {
			return 0, e
		}
		if _, e = c.OrderStatusEvent.Create().SetOrderID(o.ID).SetFromStatus(string(o.Status)).SetToStatus(string(next)).SetEvent(event).SetOperator("system").SetReason("退至会员余额 " + money.FormatUnits(credit) + "，累计 " + money.FormatUnits(refunded+credit)).Save(ctx); e != nil {
			return 0, e
		}
		if full {
			if _, e = c.OrderItem.Update().Where(orderitem.OrderID(o.ID)).SetFulfillmentStatus("refunded").Save(ctx); e != nil {
				return 0, e
			}
			if r.outbox != nil {
				raw, _ := json.Marshal(map[string]any{"order_id": o.ID, "order_no": o.OrderNo, "refund_id": refundID, "refund_ratio": 10000, "amount": o.TotalAmount, "amount_units": o.TotalUnits, "user_id": o.UserID})
				if e = r.outbox.Write(ctx, "order", events.OrderRefunded, o.OrderNo, "order:"+o.OrderNo+":refunded", raw); e != nil {
					return 0, e
				}
			}
		}
	}
	phase, status := "query", "partially_refunded"
	if target == money.ResolveUnits(row.RetailPaidUnits, row.RetailPaidAmount) {
		status = "succeeded"
		pending, err := c.SocialOperation.Query().Where(socialoperation.TaskID(row.ID), socialoperation.StatusIn("pending", "unknown")).Exist(ctx)
		if err != nil {
			return 0, err
		}
		if !pending {
			phase = "done"
		}
	}
	if e = c.OrderItem.UpdateOneID(it.ID).SetRefundedAmount(money.CeilCents(target)).SetRefundedUnits(target).Exec(ctx); e != nil {
		return 0, e
	}
	e = c.SocialTask.UpdateOneID(row.ID).SetRetailRefundedAmount(money.CeilCents(target)).SetRetailRefundedUnits(target).SetRetailRefundState(status).SetRefundID(refundID).SetPhase(phase).SetLeaseUntil(0).SetAttempts(0).SetNextRunAt(time.Now().Add(10 * time.Second).Unix()).SetLastError("").Exec(ctx)
	return refundID, e
}
