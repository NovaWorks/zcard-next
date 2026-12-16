package payment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

func TestRechargeReceiptReview(t *testing.T) {
	for _, tc := range []struct {
		name, currency string
		amount         int64
		want           string
	}{
		{"under", "CNY", 9900, "差额 -1.00"}, {"over", "CNY", 10200, "差额 2.00"}, {"currency", "USD", 10000, "币种"}, {"zero decimal", "JPY", 103, "差额 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, r, _, _, _, _ := newCallbackEnv(t)
			ctx := context.Background()
			r.outbox = data.NewOutboxWriter(d)
			ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(10000).SetGiftAmount(500).SaveX(ctx)
			b := d.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000)
			if tc.currency == "JPY" {
				b.SetChargedUnits(100).SetChargedPrecision(0).SetChargedCurrency("JPY").SetExchangeRate(1)
			}
			p := b.SaveX(ctx)
			f := CallbackFact{Channel: "epay", Amount: tc.amount, Currency: tc.currency, Success: true, ChannelOrderNo: "private-transaction", Raw: json.RawMessage(`{"secret":"private"}`)}
			for range 2 {
				if err := r.HandleCallback(ctx, p.ID, f); err == nil {
					t.Fatal("unexpected acceptance")
				}
			}
			got := d.Client.Payment.GetX(ctx, p.ID)
			if got.Status != "pending" || !strings.Contains(got.ReviewReason, tc.want) || !got.PaidAt.IsZero() || len(got.Raw) != 0 {
				t.Fatal(got.Status, got.ReviewReason)
			}
			if tc.currency == "USD" && strings.Contains(got.ReviewReason, "差额") {
				t.Fatal("different currencies compared")
			}
			if d.Client.WalletTransaction.Query().CountX(ctx) != 0 || d.Client.RechargeOrder.GetX(ctx, ro.ID).Status != "pending" {
				t.Fatal("settlement changed")
			}
			rows, err := r.ListPayments(ctx, "", "", 0, 10, true)
			if err != nil || len(rows) != 1 || rows[0].ID != p.ID {
				t.Fatal("missing review", err)
			}
			ev := d.Client.OutboxEvent.Query().OnlyX(ctx)
			audit := d.Client.SecurityAuditLog.Query().OnlyX(ctx)
			if ev.Type != events.RechargeReview || strings.Contains(string(ev.Payload), "private") || audit.Action != events.RechargeReview {
				t.Fatal("unsafe review")
			}
		})
	}
}

func TestRechargeReviewAdditionalPayment(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	r.outbox = data.NewOutboxWriter(d)
	ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(10000).SaveX(ctx)
	first := d.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000).SetStatus("success").SaveX(ctx)
	d.Client.RechargeOrder.UpdateOne(ro).SetPaymentID(first.ID).SetStatus("success").SaveX(ctx)
	p := d.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000).SaveX(ctx)
	f := CallbackFact{Channel: "epay", Amount: 10000, Currency: "CNY", Success: true}
	for range 2 {
		if err := r.HandleCallback(ctx, p.ID, f); err == nil || !strings.Contains(err.Error(), "RECHARGE_NOT_PENDING") {
			t.Fatal(err)
		}
	}
	if d.Client.RechargeOrder.GetX(ctx, ro.ID).PaymentID != first.ID || d.Client.Payment.GetX(ctx, first.ID).ReviewReason != "" || d.Client.Payment.GetX(ctx, p.ID).ReviewReason == "" || d.Client.WalletTransaction.Query().CountX(ctx) != 0 {
		t.Fatal("review must only concern the second attempt")
	}
	if d.Client.OutboxEvent.Query().OnlyX(ctx).Type != events.RechargeReview {
		t.Fatal("unexpected event")
	}
}

func TestRechargeAmbiguousReceiptReview(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	r.outbox = data.NewOutboxWriter(d)
	ro := d.Client.RechargeOrder.Create().SetUserID(1).SetAmount(10000).SaveX(ctx)
	p := d.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000).SetChargedUnits(100).SetChargedCurrency("USD").SetChargedPrecision(2).SetExchangeRate(0).SaveX(ctx)
	f := CallbackFact{Channel: "epay", Amount: 100, Currency: "USD", Success: true}
	for range 2 {
		if err := r.HandleCallback(ctx, p.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	got := d.Client.Payment.GetX(ctx, p.ID)
	if got.Status != "success" || got.ReviewReason == "" || d.Client.WalletTransaction.Query().CountX(ctx) != 0 || d.Client.OutboxEvent.Query().Where(outboxevent.Type(events.RechargeReview)).CountX(ctx) != 1 || d.Client.OutboxEvent.Query().CountX(ctx) != 1 || d.Client.SecurityAuditLog.Query().CountX(ctx) != 1 {
		t.Fatal("ambiguous receipt must only request review")
	}
}
