package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/notificationlog"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

func memberTelegramSettings() fakeSettings {
	s := telegramSettings()
	s.values["notify.telegram_order_enabled"] = "false"
	s.values["notify.telegram_register_enabled"] = "true"
	s.values["notify.telegram_recharge_enabled"] = "true"
	s.values["notify.telegram_targets"] = `[{"chat_id":"-10011","topic_id":7},{"chat_id":"-10011","topic_id":8}]`
	s.values["site.name"] = `"Store <test>"`
	return s
}

func memberRechargeFixture(t *testing.T, r *NotifyRepo) (events.Envelope, *ent.RechargeOrder, *ent.Payment) {
	t.Helper()
	ctx := context.Background()
	u := r.data.Client.User.Create().SetUsername("member<b>").SetEmail("fixture@example.com").SetPhone("13900139000").SaveX(ctx)
	ro := r.data.Client.RechargeOrder.Create().SetUserID(u.ID).SetBaseCurrency("AUD").SetAmount(10000).SetGiftAmount(500).SaveX(ctx)
	p := r.data.Client.Payment.Create().SetRechargeOrderID(ro.ID).SetChannel("epay").SetAmount(10000).SetChargedAmount(10000).
		SetStatus("success").SetPricingSnapshot(json.RawMessage(`{"base_currency":"AUD"}`)).SaveX(ctx)
	ro = r.data.Client.RechargeOrder.UpdateOne(ro).SetPaymentID(p.ID).SetStatus("success").SaveX(ctx)
	r.data.Client.WalletTransaction.Create().SetUserID(u.ID).SetAmount(10500).SetBalanceBefore(100).SetBalanceAfter(10600).SetCurrency("AUD").SetType("recharge").SetDirection("in").SetReference(fmt.Sprintf("recharge:%d", p.ID)).SaveX(ctx)
	payload, _ := json.Marshal(map[string]any{"user_id": u.ID, "recharge_id": ro.ID, "payment_id": p.ID, "subsite_id": 0})
	event := r.data.Client.OutboxEvent.Create().SetModule("payment").SetType(events.RechargeSucceeded).
		SetAggregateID(fmt.Sprintf("recharge:%d", ro.ID)).SetDedupeKey("member-recharge").SetPayload(payload).SaveX(ctx)
	return events.Envelope{EventID: event.ID, Type: event.Type, AggregateID: event.AggregateID, Payload: payload}, ro, p
}

func TestTelegramMemberLifecycle(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	s := memberTelegramSettings()
	channel := NewTelegramChannel(s)
	var sent []map[string]any
	channel.client = &http.Client{Transport: telegramTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, body)
		return telegramResponse(200, `{"ok":true,"result":{"message_id":9}}`), nil
	})}
	notifications := NewDispatcher(r, channel)
	bus := data.NewDispatcher(r.data, nil)
	notifications.RegisterTelegramMembers(bus)
	u, err := identity.NewUserRepo(r.data).Register(ctx, identity.RegisterInput{
		Username: "new<b>", Password: "private-password", Email: "private@example.com", Phone: "13800138000",
	})
	if err != nil {
		t.Fatal(err)
	}
	event := r.data.Client.OutboxEvent.Query().Where(outboxevent.Type(events.UserRegistered)).OnlyX(ctx)
	registration := events.Envelope{EventID: event.ID, Type: event.Type, AggregateID: event.AggregateID, Payload: event.Payload}
	rollback := errors.New("rollback enqueue")
	if err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		if err := notifications.EnqueueTelegramMember(ctx, registration); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if r.data.Client.NotificationLog.Query().CountX(ctx) != 0 {
		t.Fatal("rolled-back delivery job persisted")
	}
	// Global users can register through a subsite; the producer must retain scope.
	if _, err := identity.NewUserRepo(r.data).Register(tenancy.WithContext(ctx, tenancy.Context{SubsiteID: 9}), identity.RegisterInput{Username: "subsite-user", Password: "pass123"}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range r.data.Client.OutboxEvent.Query().Where(outboxevent.Type(events.UserRegistered)).AllX(ctx) {
		if err := bus.Dispatch(ctx, events.Envelope{EventID: ev.ID, Type: ev.Type, Payload: ev.Payload}); err != nil {
			t.Fatal(err)
		}
	}
	recharge, _, _ := memberRechargeFixture(t, r)
	for i := 0; i < 2; i++ {
		for _, env := range []events.Envelope{registration, recharge} {
			if err := bus.Dispatch(ctx, env); err != nil {
				t.Fatal(err)
			}
		}
	}
	logs := r.data.Client.NotificationLog.Query().AllX(ctx)
	if len(logs) != 4 || len(sent) != 0 {
		t.Fatal("events duplicated or sent before durable dispatch", len(logs), len(sent))
	}
	for _, log := range logs {
		if log.BizType == "user" && log.BizID != u.ID {
			t.Fatal("incorrect user association")
		}
		if strings.Contains(log.Body, "private") || strings.Contains(log.Body, "13800138000") || strings.Contains(log.Body, "13900139000") || strings.Contains(log.Body, "@example.com") || strings.Contains(log.Body, "<b>") || !strings.Contains(log.Subject, "Store &lt;test&gt;") {
			t.Fatal("unsafe member notification", log.Subject, log.Body)
		}
		if log.EventType == events.RechargeSucceeded && (!strings.Contains(log.Body, "支付渠道：epay") || !strings.Contains(log.Body, "支付单：#") || !strings.Contains(log.Body, "100.00 AUD") || !strings.Contains(log.Body, "5.00 AUD") || !strings.Contains(log.Body, "105.00 AUD") || log.BizType != "recharge") {
			t.Fatal("incorrect recharge amounts/currency", log.Body)
		}
	}
	for i := 0; i < 2; i++ {
		if err := notifications.deliverTelegramDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 4 {
		t.Fatal("lost or duplicated member notifications", len(sent))
	}
	for _, body := range sent {
		if body["chat_id"] != "-10011" || (body["message_thread_id"] != float64(7) && body["message_thread_id"] != float64(8)) {
			t.Fatal("member notification lost its topic", body)
		}
	}
}

func TestTelegramRechargeControlsAndScope(t *testing.T) {
	for _, name := range []string{"disabled", "envelope subsite", "payload subsite", "stored subsite", "pending recharge", "pending payment", "supply", "wrong user", "wrong payment", "missing event", "legacy currency"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r := newNotifyRepo(t)
			env, ro, p := memberRechargeFixture(t, r)
			s := memberTelegramSettings()
			wantErr := false
			switch name {
			case "disabled":
				s.values["notify.telegram_recharge_enabled"] = "false"
			case "envelope subsite":
				env.SubsiteID = 3
			case "payload subsite", "wrong user", "wrong payment":
				var payload map[string]uint64
				_ = json.Unmarshal(env.Payload, &payload)
				if name == "payload subsite" {
					payload["subsite_id"] = 3
				} else if name == "wrong user" {
					other := r.data.Client.User.Create().SetUsername("other").SaveX(ctx)
					payload["user_id"] = other.ID
					wantErr = true
				} else {
					payload["payment_id"] = p.ID + 1
					wantErr = true
				}
				env.Payload, _ = json.Marshal(payload)
			case "stored subsite":
				r.data.Client.Payment.UpdateOne(p).SetSubsiteID(3).SaveX(ctx)
			case "pending recharge":
				r.data.Client.RechargeOrder.UpdateOne(ro).SetStatus("pending").SaveX(ctx)
			case "pending payment":
				r.data.Client.Payment.UpdateOne(p).SetStatus("pending").SaveX(ctx)
			case "supply":
				r.data.Client.RechargeOrder.UpdateOne(ro).SetTarget("supply").SaveX(ctx)
			case "missing event":
				env.EventID = 0
				wantErr = true
			case "legacy currency":
				r.data.Client.WalletTransaction.Update().SetCurrency("CNY").SaveX(ctx)
				r.data.Client.RechargeOrder.UpdateOne(ro).SetBaseCurrency("CNY").SaveX(ctx)
				r.data.Client.Payment.UpdateOne(p).SetPricingSnapshot(json.RawMessage(`{}`)).SaveX(ctx)
			}
			d := NewDispatcher(r, NewTelegramChannel(s))
			err := d.EnqueueTelegramMember(ctx, env)
			if (err != nil) != wantErr {
				t.Fatal("unexpected result", err)
			}
			logs := r.data.Client.NotificationLog.Query().AllX(ctx)
			if name == "legacy currency" {
				if len(logs) != 2 || !strings.Contains(logs[0].Body, "105.00 CNY") {
					t.Fatal("legacy recharge currency changed")
				}
			} else if len(logs) != 0 {
				t.Fatal("ineligible recharge produced a notification")
			}
		})
	}
}

func TestTelegramMemberIndependentSwitches(t *testing.T) {
	ctx := context.Background()
	s := memberTelegramSettings()
	delete(s.values, "notify.telegram_register_enabled")
	delete(s.values, "notify.telegram_recharge_enabled")
	channel := NewTelegramChannel(s)
	cfg, err := channel.tgConfig(ctx)
	if err != nil || cfg.RegisterEnabled || cfg.RechargeEnabled || cfg.SupplyRechargeEnabled || telegramEnabled(cfg, "telegram.test") {
		t.Fatal("member notifications enabled by default", cfg, err)
	}
	for _, typ := range []string{events.UserRegistered, events.RechargeSucceeded, telegramSupplyRecharge} {
		cfg.SupplyRechargeEnabled = typ == telegramSupplyRecharge
		cfg.RegisterEnabled = typ == events.UserRegistered
		cfg.RechargeEnabled = typ == events.RechargeSucceeded
		if !telegramEnabled(cfg, typ) || !telegramEnabled(cfg, "telegram.test") || telegramEnabled(cfg, events.OrderPaid) {
			t.Fatal("member notification depends on order switch", typ)
		}
	}
	// Turning a switch off also cancels queued jobs, using the existing sender gate.
	r := newNotifyRepo(t)
	env, _, _ := memberRechargeFixture(t, r)
	s.values["notify.telegram_recharge_enabled"] = "true"
	d := NewDispatcher(r, channel)
	if err := d.EnqueueTelegramMember(ctx, env); err != nil {
		t.Fatal(err)
	}
	s.values["notify.telegram_recharge_enabled"] = "false"
	channel.client = &http.Client{Transport: telegramTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("disabled recharge notification reached Telegram")
		return nil, errors.New("unexpected request")
	})}
	if err := d.deliverTelegramDue(ctx); err != nil {
		t.Fatal(err)
	}
	if r.data.Client.NotificationLog.Query().Where(notificationlog.StatusEQ(notificationlog.StatusSent)).CountX(ctx) != 0 {
		t.Fatal("disabled notification marked sent")
	}
}

// Fresh installations have no Telegram token/config, but still dispatch member events.
func TestTelegramMemberWithoutConfiguration(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	channel := NewTelegramChannel(fakeSettings{})
	cfg, err := channel.tgConfig(ctx)
	if err != nil || cfg != nil {
		t.Fatalf("expected unconfigured Telegram, got %v, %v", cfg, err)
	}
	if len(telegramTargets(cfg)) != 0 {
		t.Fatal("unconfigured Telegram has targets")
	}
	d := NewDispatcher(r, channel)
	for _, typ := range []string{events.UserRegistered, events.RechargeSucceeded} {
		if err := d.EnqueueTelegramMember(ctx, events.Envelope{Type: typ}); err != nil {
			t.Fatal(err)
		}
	}
	if r.data.Client.NotificationLog.Query().CountX(ctx) != 0 {
		t.Fatal("unconfigured Telegram created a delivery")
	}
}

func TestTelegramSupplyRechargeChannel(t *testing.T) {
	for _, disableBeforeSend := range []bool{false, true} {
		t.Run(fmt.Sprintf("disableBeforeSend=%t", disableBeforeSend), func(t *testing.T) {
			ctx := context.Background()
			r := newNotifyRepo(t)
			env, ro, p := memberRechargeFixture(t, r)
			s := memberTelegramSettings()
			s.values["notify.telegram_recharge_enabled"] = "false"
			s.values["notify.telegram_supply_recharge_enabled"] = "true"
			s.values["notify.telegram_targets"] = `[{"chat_id":"@finance_channel"}]`
			channel := NewTelegramChannel(s)
			sent := 0
			channel.client = &http.Client{Transport: telegramTransport(func(req *http.Request) (*http.Response, error) {
				var body map[string]any
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["chat_id"] != "@finance_channel" || body["message_thread_id"] != nil {
					t.Fatal("wrong channel", body)
				}
				sent++
				return telegramResponse(200, `{"ok":true,"result":{"message_id":9}}`), nil
			})}
			d := NewDispatcher(r, channel)
			// A supply-only subscription must skip member credits and incomplete supply orders.
			enqueue := func() {
				t.Helper()
				if err := d.EnqueueTelegramMember(ctx, env); err != nil {
					t.Fatal(err)
				}
			}
			enqueue()
			r.data.Client.RechargeOrder.UpdateOne(ro).SetTarget("supply").SetGiftAmount(0).SetStatus("pending").SaveX(ctx)
			enqueue()
			r.data.Client.RechargeOrder.UpdateOne(ro).SetSupplierAccountID(75).SetStatus("success").SaveX(ctx)
			r.data.Client.SupplierAccount.Create().SetID(75).SetOwnerUserID(ro.UserID).SetName("private").SetAPIKey("private-key").SetAPISecret([]byte("private-secret")).SaveX(ctx)
			r.data.Client.SupplierLedgerEntry.Create().SetAccountID(75).SetAmount(10000).SetType("recharge").SetCurrency("AUD").SetReference(fmt.Sprintf("recharge:%d", p.ID)).SaveX(ctx)
			r.data.Client.Payment.UpdateOne(p).SetStatus("pending").SaveX(ctx)
			enqueue()
			if r.data.Client.NotificationLog.Query().CountX(ctx) != 0 {
				t.Fatal("unexpected recharge notification")
			}
			r.data.Client.Payment.UpdateOne(p).SetStatus("success").SetChannel("epay<test>").SaveX(ctx)
			enqueue()
			enqueue()
			log := r.data.Client.NotificationLog.Query().OnlyX(ctx)
			if log.EventType != telegramSupplyRecharge || log.BizID != ro.ID || !strings.Contains(log.Subject, "供货账户充值到账") {
				t.Fatal("wrong supply delivery", log.Subject)
			}
			for _, field := range []string{"供货账户：#75", fmt.Sprintf("支付单：#%d", p.ID), "epay&lt;test&gt;", "余额到账：100.00 AUD"} {
				if !strings.Contains(log.Body, field) {
					t.Fatal("missing", field, log.Body)
				}
			}
			want := 1
			if disableBeforeSend {
				s.values["notify.telegram_supply_recharge_enabled"] = "false"
				s.values["notify.telegram_recharge_enabled"] = "true"
				want = 0
			}
			for i := 0; i < 2; i++ {
				if err := d.deliverTelegramDue(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if sent != want {
				t.Fatalf("sent %d, want %d", sent, want)
			}
		})
	}
}
