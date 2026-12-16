package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/notificationlog"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
)

func TestTelegramRechargeLedgerReview(t *testing.T) {
	for _, name := range []string{"missing", "wrong owner", "wrong currency", "wrong delta", "precise mismatch", "wrong amount", "wrong type", "wrong direction", "pricing mismatch", "receipt mismatch", "unknown rate", "held supply"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r := newNotifyRepo(t)
			c := r.data.Client
			env, ro, p := memberRechargeFixture(t, r)
			w := c.WalletTransaction.Update()
			switch name {
			case "missing":
				c.WalletTransaction.Delete().ExecX(ctx)
			case "wrong owner":
				w.SetUserID(999).SaveX(ctx)
			case "wrong currency":
				w.SetCurrency("USD").SaveX(ctx)
			case "wrong delta":
				w.SetBalanceAfter(10599).SaveX(ctx)
			case "precise mismatch":
				w.SetAmountUnits(10500000).SetBalanceBeforeUnits(100000).SetBalanceAfterUnits(10600001).SaveX(ctx)
			case "wrong amount":
				w.SetAmount(10000).SaveX(ctx)
			case "wrong type":
				w.SetType("refund").SaveX(ctx)
			case "wrong direction":
				w.SetDirection("out").SaveX(ctx)
			case "receipt mismatch":
				c.Payment.UpdateOne(p).SetChargedAmount(9999).SaveX(ctx)
			case "unknown rate":
				c.Payment.UpdateOne(p).SetChargedUnits(7777).SetChargedCurrency("USD").SetChargedPrecision(2).SetExchangeRate(0).SaveX(ctx)
			case "pricing mismatch":
				c.Payment.UpdateOne(p).SetAmount(10020).SaveX(ctx)
			case "held supply":
				c.RechargeOrder.UpdateOne(ro).SetTarget("supply").SetSupplierAccountID(73).SaveX(ctx)
				c.SupplierAccount.Create().SetID(73).SetOwnerUserID(ro.UserID).SetName("private").SetAPIKey("private").SetAPISecret([]byte("private")).SaveX(ctx)
				c.SupplierLedgerEntry.Create().SetAccountID(73).SetAmount(10500).SetType("recharge_held").SetCurrency("AUD").SetReference(fmt.Sprintf("recharge:%d", p.ID)).SaveX(ctx)
			}
			// Accounting checks remain active without any bot configuration.
			d := NewDispatcher(r)
			for range 2 {
				if err := d.EnqueueTelegramMember(ctx, env); err != nil {
					t.Fatal(err)
				}
			}
			if c.Payment.GetX(ctx, p.ID).ReviewReason == "" || c.NotificationLog.Query().CountX(ctx) != 0 || c.SecurityAuditLog.Query().CountX(ctx) != 1 {
				t.Fatal("review lost or duplicated")
			}
			ev := c.OutboxEvent.Query().Where(outboxevent.Type(events.RechargeReview)).OnlyX(ctx)
			s := memberTelegramSettings()
			s.values["notify.telegram_recharge_review_enabled"] = "true"
			s.values["notify.telegram_supply_recharge_enabled"] = "true"
			d = NewDispatcher(r, NewTelegramChannel(s))
			c.Payment.UpdateOne(p).SetReviewReason("private callback <token>").SaveX(ctx)
			bus := data.NewDispatcher(r.data, nil)
			d.RegisterTelegramMembers(bus)
			for range 2 {
				if err := bus.Dispatch(ctx, events.Envelope{EventID: ev.ID, Type: ev.Type, Payload: ev.Payload}); err != nil {
					t.Fatal(err)
				}
				if err := d.EnqueueTelegramMember(ctx, env); err != nil {
					t.Fatal(err)
				}
			}
			logs := c.NotificationLog.Query().AllX(ctx)
			if len(logs) != 2 {
				t.Fatal(len(logs))
			}
			for _, l := range logs {
				if l.EventType != events.RechargeReview || l.BizID != p.ID || strings.Contains(l.Body, "到账") || strings.Contains(l.Body, "private") || strings.Contains(l.Body, "member") || strings.Contains(l.Body, "105.00") {
					t.Fatal("unsafe review", l.Body)
				}
			}
		})
	}
}

func TestRechargeDeliveryRevalidation(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	c := r.data.Client
	env, ro, p := memberRechargeFixture(t, r)
	c.WalletTransaction.Update().SetAmountUnits(10500000).SetBalanceBeforeUnits(100125).SetBalanceAfterUnits(10600125).SaveX(ctx)
	c.Payment.UpdateOne(p).SetAmount(10100).SetChargedAmount(10100).SetFee(100).SaveX(ctx)
	channel := NewTelegramChannel(memberTelegramSettings())
	channel.client = &http.Client{Transport: telegramTransport(func(*http.Request) (*http.Response, error) { t.Fatal("stale success sent"); return nil, nil })}
	d := NewDispatcher(r, channel)
	if err := d.EnqueueTelegramMember(ctx, env); err != nil {
		t.Fatal(err)
	}
	second := c.OutboxEvent.Create().SetModule("payment").SetType(env.Type).SetAggregateID(env.AggregateID).SetDedupeKey("separate-event").SetPayload(env.Payload).SaveX(ctx)
	env.EventID = second.ID
	if err := d.EnqueueTelegramMember(ctx, env); err != nil {
		t.Fatal(err)
	}
	logs := c.NotificationLog.Query().AllX(ctx)
	if len(logs) != 2 {
		t.Fatalf("expected one per topic, got %d", len(logs))
	}
	for _, l := range logs {
		if l.BizID != ro.ID || strings.Contains(l.Body, "member") || strings.Contains(l.Body, "106.00") || !strings.Contains(l.Body, "105.00 AUD") {
			t.Fatal("invalid message", l.Body)
		}
	}
	c.WalletTransaction.Update().SetBalanceAfterUnits(10600126).SaveX(ctx)
	if err := d.deliverTelegramDue(ctx); err != nil {
		t.Fatal(err)
	}
	if c.NotificationLog.Query().Where(notificationlog.StatusEQ(notificationlog.StatusSkipped)).CountX(ctx) != 2 || c.SecurityAuditLog.Query().CountX(ctx) != 1 {
		t.Fatal("stale jobs not suppressed")
	}
}

func TestRechargeReviewRollbackAndResolution(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	c := r.data.Client
	_, _, p := memberRechargeFixture(t, r)
	rollback := errors.New("abort")
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		if err := data.FlagRechargeReview(ctx, r.data, p, data.ReviewLedger, "人工核对"); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) || c.SecurityAuditLog.Query().CountX(ctx) != 0 || c.OutboxEvent.Query().Where(outboxevent.Type(events.RechargeReview)).CountX(ctx) != 0 || c.Payment.GetX(ctx, p.ID).ReviewReason != "" {
		t.Fatal("review survived rollback", err)
	}
	if err := data.FlagRechargeReview(ctx, r.data, p, data.ReviewLedger, "人工核对"); err != nil {
		t.Fatal(err)
	}
	ev := c.OutboxEvent.Query().Where(outboxevent.Type(events.RechargeReview)).OnlyX(ctx)
	s := memberTelegramSettings()
	s.values["notify.telegram_recharge_review_enabled"] = "true"
	s.values["notify.telegram_recharge_enabled"] = "false"
	channel := NewTelegramChannel(s)
	channel.client = &http.Client{Transport: telegramTransport(func(*http.Request) (*http.Response, error) { t.Fatal("resolved review was sent"); return nil, nil })}
	d := NewDispatcher(r, channel)
	if err := d.EnqueueTelegramMember(ctx, events.Envelope{Type: ev.Type, EventID: ev.ID, Payload: ev.Payload}); err != nil {
		t.Fatal(err)
	}
	c.Payment.UpdateOne(p).SetReviewReason("").SaveX(ctx)
	if err := d.deliverTelegramDue(ctx); err != nil {
		t.Fatal(err)
	}
	if c.NotificationLog.Query().Where(notificationlog.StatusEQ(notificationlog.StatusSkipped)).CountX(ctx) != 2 || c.SecurityAuditLog.Query().CountX(ctx) != 1 {
		t.Fatal("resolution lost audit or sent stale jobs")
	}
}

func TestRechargeCrossCurrencyCredit(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	env, _, p := memberRechargeFixture(t, r)
	r.data.Client.Payment.UpdateOne(p).SetChargedCurrency("JPY").SetChargedUnits(9300).SetChargedPrecision(0).SetExchangeRate(93).SaveX(ctx)
	d := NewDispatcher(r, NewTelegramChannel(memberTelegramSettings()))
	if err := d.EnqueueTelegramMember(ctx, env); err != nil {
		t.Fatal(err)
	}
	logs := r.data.Client.NotificationLog.Query().AllX(ctx)
	if len(logs) != 2 || !strings.Contains(logs[0].Body, "105.00 AUD") || strings.Contains(logs[0].Body, "JPY") {
		t.Fatal("gateway units confused with ledger credit")
	}
}
