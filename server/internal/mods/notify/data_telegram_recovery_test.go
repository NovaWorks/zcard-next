package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/outboxevent"
	ordermod "github.com/NovaWorks/zcard-next/server/internal/mods/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
)

func TestTelegramOrderCallbackWithoutQueueDelivery(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	d := r.data
	box, err := crypto.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := settings.ProvideRepo(d, box)
	admin := settings.NewAdminSettingsService(settings.NewSettingsUsecase(repo))
	_, err = admin.UpdateSettings(ctx, &adminv1.UpdateSettingsRequest{Items: []*adminv1.SettingUpdate{
		{Group: "notify", Key: "telegram_enabled", ValueJson: "true"},
		{Group: "notify", Key: "telegram_order_enabled", ValueJson: "true"},
		{Group: "notify", Key: "telegram_bot_token", ValueJson: `"123:abcdefghijklmnopqrst"`},
		{Group: "notify", Key: "telegram_events", ValueJson: `["order.created","order.paid","order.delivered","order.refunded"]`},
		{Group: "notify", Key: "telegram_targets", ValueJson: `[{"chat_id":"@shop_test","topic_id":0}]`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	disp := ProvideDispatcher(r, ProvideChannels(r, repo), nil, admin)
	var sent []string
	disp.telegram().client = &http.Client{Transport: telegramTransport(func(req *http.Request) (*http.Response, error) {
		var msg map[string]any
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil || msg["chat_id"] != "@shop_test" || msg["message_thread_id"] != nil {
			t.Fatalf("wrong destination: %v %v", msg, err)
		}
		sent = append(sent, msg["text"].(string))
		return telegramResponse(200, `{"ok":true,"result":{"message_id":74}}`), nil
	})}
	if _, err := NewAdminNotifyService(r, disp, nil).TestTelegram(ctx, &adminv1.TestTelegramRequest{ChatId: "@shop_test"}); err != nil {
		t.Fatal(err)
	}
	disp.ScanTelegram(ctx)
	if len(sent) != 1 || !strings.Contains(sent[0], "通知测试") {
		t.Fatal(sent)
	}

	if err := repo.Put(ctx, "i18n", "base_currency", []byte(`"USD"`)); err != nil {
		t.Fatal(err)
	}
	gen, err := id.NewGenerator(1)
	if err != nil {
		t.Fatal(err)
	}
	uc := &ordermod.OrderUsecase{Data: d, Gen: gen, Outbox: data.NewOutboxWriter(d)}
	product := d.Client.Product.Create().SetName("人工商品").SetSlug("callback-tg").SetPrice(20).SetStatus(1).SetFulfillmentMode("manual").SetManualStock(1).SaveX(ctx)
	result, err := uc.CreateOrder(ctx, ordermod.CreateOrderInput{UserID: 3, QueryPassword: "test-password", IdempotencyKey: "callback-tg", Items: []ordermod.OrderItemInput{{ProductID: product.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	o := d.Client.Order.Query().OnlyX(ctx)
	ch := d.Client.PaymentChannel.Create().SetName("易支付").SetCode("epay").SetDriver("epay").SetConfig([]byte("{}")).SetEnabled(true).SaveX(ctx)
	p := d.Client.Payment.Create().SetChannelID(ch.ID).SetOrderID(o.ID).SetChannel(ch.Code).SetAmount(result.TotalCents).SetPricingSnapshot([]byte(`{"base_currency":"USD"}`)).SetStatus("pending").SaveX(ctx)
	pay := payment.NewPaymentRepoImpl(d, box, payment.NewRegistry(), ordermod.ProvideOrderLifecycle(uc), nil, nil, uc.Outbox, repo, repo, nil)
	for i := 0; i < 2; i++ {
		if err := pay.HandleCallback(ctx, p.ID, payment.CallbackFact{Channel: ch.Code, ChannelOrderNo: "T123", OrderNo: o.OrderNo, Amount: 20, Currency: "USD", Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an accepted queue message with no worker and a failed enqueue.
	d.Client.OutboxEvent.Update().Where(outboxevent.Type(events.OrderCreated)).SetStatus("published").ExecX(ctx)
	d.Client.OutboxEvent.Update().Where(outboxevent.Type(events.OrderPaid)).SetStatus("failed").ExecX(ctx)
	disp.ScanTelegramOrders(ctx)
	disp.ScanTelegram(ctx)
	if len(sent) != 3 || !strings.Contains(sent[1], "新订单") || !strings.Contains(sent[2], "付款成功") || !strings.Contains(sent[2], "支付金额：USD 0.20") || !strings.Contains(sent[2], result.OrderNo) {
		t.Fatalf("expected test, created and paid, got %v", sent)
	}
	bus := data.NewDispatcher(d, nil)
	disp.RegisterTelegramOrders(bus)
	for _, ev := range d.Client.OutboxEvent.Query().AllX(ctx) {
		if err := bus.Dispatch(ctx, events.Envelope{EventID: ev.ID, Type: ev.Type, AggregateID: ev.AggregateID, Payload: ev.Payload}); err != nil {
			t.Fatal(err)
		}
	}
	disp.ScanTelegramOrders(ctx)
	disp.ScanTelegram(ctx)
	if len(sent) != 3 || d.Client.NotificationLog.Query().CountX(ctx) != 3 {
		t.Fatal("late queue delivery duplicated order alerts")
	}
}

func TestTelegramOrderRecoveryScope(t *testing.T) {
	ctx := context.Background()
	r := newNotifyRepo(t)
	c := r.data.Client
	cfg := telegramSettings()
	cfg.values["notify.telegram_events"] = `["order.delivered","order.refunded"]`
	cfg.values["notify.telegram_targets"] = `[{"chat_id":"-100123","topic_id":11}]`
	cfg.values["site.name"] = `{}`
	cfg.values["site.url"] = `"https://shop.example"`
	disp := NewDispatcher(r, NewTelegramChannel(cfg))
	disp.adminPath = func(context.Context) (string, error) { return "", errors.New("no admin path") }
	main := c.Order.Create().SetOrderNo("MAIN").SetTotalUnits(12345).SetBaseCurrency("USD").SaveX(ctx)
	other := c.Order.Create().SetOrderNo("SUB").SetSubsiteID(12).SaveX(ctx)
	now := time.Now().UTC()
	add := func(key, typ string, orderID uint64, at time.Time) {
		payload, _ := json.Marshal(map[string]any{"order_id": orderID})
		c.OutboxEvent.Create().SetModule("order").SetType(typ).SetAggregateID(key).SetDedupeKey(key).SetPayload(payload).SetCreatedAt(at).ExecX(ctx)
	}
	add("historical", events.OrderRefunded, main.ID, now.Add(-time.Hour))
	add("subsite", events.OrderRefunded, other.ID, now)
	add("unselected", events.OrderPaid, main.ID, now)
	add("delivery", events.OrderDelivered, main.ID, now)
	add("refund", events.OrderRefunded, main.ID, now)
	disp.ScanTelegramOrders(ctx)
	cfg.values["notify.telegram_targets"] = `[{"chat_id":"-100123","topic_id":22}]`
	cfg.values["notify.telegram_events"] = `["order.paid","order.delivered","order.refunded"]`
	disp.ScanTelegramOrders(ctx)
	rows := c.NotificationLog.Query().AllX(ctx)
	if len(rows) != 2 || c.ProcessedEvent.Query().CountX(ctx) != 4 {
		t.Fatalf("unexpected recovery: %d jobs, %d receipts", len(rows), c.ProcessedEvent.Query().CountX(ctx))
	}
	for _, row := range rows {
		if row.BizID != main.ID || row.Variables["telegram_topic_id"] != "11" || !strings.Contains(row.Body, "USD 0.12345") || strings.Contains(row.Body, "href") {
			t.Fatalf("unexpected recovery target or body: %v", row)
		}
	}
}
