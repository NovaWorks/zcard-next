package payment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/go-kratos/kratos/v3/errors"
)

func TestBepusdtPurchasePreview(t *testing.T) {
	ctx := checkoutUser()
	d, r, _, _, _, _ := newCallbackEnv(t)
	s := NewStorePaymentService(r, d)
	admin := NewAdminPaymentService(r, d)
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var m map[string]any
		if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
			t.Error(err)
			return
		}
		if m["trade_type"] != "usdc.solana" || m["swap_help_url"] != nil {
			t.Error("wrong payment parameters")
		}
		beTestResponse(w, m)
	}))
	defer gateway.Close()
	ch := beTestChannel(t, r, gateway.URL)
	o, p := seedPendingOrder(t, d, ch.Code, 1000)
	d.Client.Payment.DeleteOne(p).ExecX(ctx)
	update := func(config string) {
		t.Helper()
		reply, err := admin.UpdateChannel(ctx, &adminv1.UpdateChannelRequest{Id: ch.ID, ConfigJson: config})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(reply.ConfigJson, "contract-test-token") {
			t.Fatal("unmasked token")
		}
	}
	request := &storefrontv1.PaymentQuoteRequest{OrderNo: o.OrderNo, Channel: ch.Code}
	quote := func() *storefrontv1.PaymentQuote {
		t.Helper()
		q, err := s.QuotePayment(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		if q.BepusdtCheckout == nil || q.QuoteKey == "" {
			t.Fatal("missing checkout details")
		}
		return q
	}
	create := func(key string) (*storefrontv1.CreatePaymentReply, error) {
		return s.CreatePayment(ctx, &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: ch.Code, QuoteKey: key})
	}
	initial := quote()
	if b := initial.BepusdtCheckout; b.Asset != "USDT" || b.Network != "TRC20" || b.HelpUrl != "" || b.HelpText != "" {
		t.Fatal(b)
	}
	const help = `{"trade_type":"usdc.solana","swap_help_enabled":true,"swap_help_url":"https://help.example/guide","swap_help_text":"network fees"}`
	update(help)
	sol := quote()
	if b := sol.BepusdtCheckout; b.Mode != "fixed" || b.Asset != "USDC" || b.Network != "Solana" || b.HelpUrl != "https://help.example/guide" || b.HelpText != "network fees" {
		t.Fatal(b)
	}
	update(`{"trade_type":"usdt.trc20"}`)
	changed := quote()
	if changed.QuoteKey == sol.QuoteKey || changed.BepusdtCheckout.HelpUrl != "" {
		t.Fatal("network change kept old terms or help")
	}
	for _, key := range []string{"", sol.QuoteKey} {
		if _, err := create(key); errors.Reason(err) != "payment.QUOTE_CHANGED" {
			t.Fatalf("old/missing key: %v", err)
		}
	}
	update(`{"checkout_mode":"cashier","trade_type":"usdc.solana","currencies":["USDC"]}`)
	cashier := quote()
	if b := cashier.BepusdtCheckout; b.Mode != "cashier" || b.Asset != "" || b.Network != "" || b.HelpUrl != "" || cashier.QuoteKey == sol.QuoteKey {
		t.Fatal(b)
	}
	update(`{"currencies":["USDT","USDC"]}`)
	if quote().QuoteKey == cashier.QuoteKey {
		t.Fatal("cashier restrictions ignored")
	}
	normalized := quote()
	update(`{"currencies":["usdc","USDT","USDT"]}`)
	if quote().QuoteKey != normalized.QuoteKey {
		t.Fatal("reordering currencies invalidated unchanged terms")
	}
	update(`{"timeout":480}`)
	if quote().QuoteKey == normalized.QuoteKey {
		t.Fatal("timeout change was not included in the quote")
	}
	update(`{"checkout_mode":"fixed"}`)
	update(help)
	d.Client.Order.UpdateOne(o).SetExpiredAt(time.Now().Add(110 * time.Second)).SaveX(ctx)
	if _, err := s.QuotePayment(ctx, request); errors.Reason(err) != "payment.ORDER_EXPIRED" {
		t.Fatalf("short order: %v", err)
	}
	if calls.Load() != 0 || d.Client.Payment.Query().CountX(ctx) != 0 {
		t.Fatal("preview or stale confirmation created payment")
	}
	d.Client.Order.UpdateOne(o).SetExpiredAt(time.Now().Add(15 * time.Minute)).SaveX(ctx)
	fresh := quote()
	first, err := create(fresh.QuoteKey)
	if err != nil {
		t.Fatal(err)
	}
	stored := d.Client.Payment.GetX(ctx, first.PaymentId)
	if first.Quote.GetBepusdtCheckout().GetExpiresAt() != stored.ExpiresAt.Unix() || strings.Contains(string(stored.PricingSnapshot), "help.example") {
		t.Fatal("incorrect expiry or snapshot")
	}
	d.Client.Payment.UpdateOne(stored).SetExpiresAt(time.Now().Add(time.Minute)).SaveX(ctx)
	pending := quote()
	if pending.PaymentId != first.PaymentId || pending.BepusdtCheckout.HelpUrl != "" || pending.BepusdtCheckout.HelpText != "" {
		t.Fatal("help available after creation")
	}
	again, err := create(pending.QuoteKey)
	if err != nil || again.PaymentId != first.PaymentId || calls.Load() != 1 {
		t.Fatalf("cached payment: %v", err)
	}
	update(`{"swap_help_enabled":false,"swap_help_text":"","swap_help_url":""}`)
	d.Client.Payment.UpdateOne(stored).SetExpiresAt(time.Now().Add(-time.Second)).SaveX(ctx)
	if _, err := s.QuotePayment(ctx, request); errors.Reason(err) != "payment.ORDER_EXPIRED" {
		t.Fatalf("expired payment: %v", err)
	}
}

func TestBepusdtHelpConfiguration(t *testing.T) {
	cfg := adapter.BepusdtConfig{APIURL: "https://pay.example", APIToken: "fixture", SwapHelpEnabled: true}
	for _, link := range []string{"", "http://help.example", "javascript:void(0)", "https://user@help.example", "https://", "https://help.example/\\example"} {
		cfg.SwapHelpURL = link
		raw, _ := json.Marshal(cfg)
		if _, err := adapter.ParseBepusdtConfig(raw); err == nil {
			t.Errorf("accepted %q", link)
		}
	}
	cfg.SwapHelpURL = "https://help.example"
	cfg.SwapHelpText = strings.Repeat("说", 301)
	raw, _ := json.Marshal(cfg)
	if _, err := adapter.ParseBepusdtConfig(raw); err == nil {
		t.Error("accepted excessive text")
	}
}
