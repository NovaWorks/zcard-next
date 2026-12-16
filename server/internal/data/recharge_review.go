package data

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/securityauditlog"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

// Keep the operator's review detail in payment records. The outbox only
// carries local identifiers and a category, never callback data or credentials.
const (
	RechargeReviewPrefix = "充值复核："
	ReviewReceipt        = "receipt"
	ReviewLedger         = "ledger"
	ReviewDuplicate      = "duplicate"
	ReviewHold           = "hold"
)

// FlagRechargeReview never changes settlement state or replaces an existing
// decision. Racing with a successful callback must not reopen that payment.
func FlagRechargeReview(ctx context.Context, d *Data, p *ent.Payment, kind, detail string) error {
	if p.RechargeOrderID == 0 || p.OrderID != 0 || p.SubsiteID != 0 {
		return nil
	}
	return Tx(ctx, d, func(ctx context.Context) error {
		n, err := Client(ctx, d).Payment.Update().Where(payment.ID(p.ID), payment.RechargeOrderID(p.RechargeOrderID), payment.StatusEQ(p.Status), payment.ReviewReasonEQ("")).SetReviewReason(RechargeReviewPrefix + detail).Save(ctx)
		if err != nil || n == 0 {
			return err
		}
		return recordRechargeReview(ctx, d, p, kind, detail)
	})
}

// RecordRechargeReview runs inside the transaction that first sets review_reason.
func RecordRechargeReview(ctx context.Context, d *Data, p *ent.Payment, kind string) error {
	return recordRechargeReview(ctx, d, p, kind, "")
}

func recordRechargeReview(ctx context.Context, d *Data, p *ent.Payment, kind, detail string) error {
	if p.RechargeOrderID == 0 || p.OrderID != 0 || p.SubsiteID != 0 {
		return nil
	}
	fields := map[string]any{"payment_id": p.ID, "recharge_id": p.RechargeOrderID, "category": kind, "subsite_id": p.SubsiteID}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	// Save the generated comparison for operators even if a later, valid
	// receipt clears the live flag. Never copy an arbitrary review_reason.
	if detail != "" {
		fields["detail"] = detail
	}
	if err := Client(ctx, d).SecurityAuditLog.Create().SetActorType(securityauditlog.ActorTypeSystem).SetAction(events.RechargeReview).SetMetadata(fields).Exec(ctx); err != nil {
		return err
	}
	return NewOutboxWriter(d).Write(ctx, "payment", events.RechargeReview, fmt.Sprintf("recharge:%d", p.RechargeOrderID), fmt.Sprintf("recharge_review:%d:%s", p.ID, kind), payload)
}
