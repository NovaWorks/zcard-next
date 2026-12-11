package payment

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/go-kratos/kratos/v3/errors"
	"google.golang.org/grpc/peer"
)

func TestCheckoutPaymentLimits(t *testing.T) {
	d, repo, _, _, _, _ := newCallbackEnv(t)
	settingsRepo := settings.NewRepoImpl(d)
	ctx := context.Background()
	setLimit := func(key, value string) {
		t.Helper()
		if err := settingsRepo.Put(ctx, checkoutguard.Group, key, json.RawMessage(value)); err != nil {
			t.Fatal(err)
		}
	}
	setLimit(checkoutguard.PaymentUserKey, "1")
	setLimit(checkoutguard.PaymentOrderKey, "1")
	setLimit(checkoutguard.PaymentIPKey, "1")
	userCtx := func(userID uint64, ip string) context.Context {
		withClaims := identity.WithClaims(ctx, &authn.Claims{Subject: userID, Realm: authn.RealmUser})
		return peer.NewContext(withClaims, &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}})
	}
	createOrder := func(no string, userID uint64) *ent.Order {
		return d.Client.Order.Create().SetOrderNo(no).SetUserID(userID).
			SetStatus(order.StatusPendingPayment).SetTotalAmount(1000).SetBaseCurrency("CNY").
			SetExpiredAt(time.Now().UTC().Add(time.Hour)).SaveX(ctx)
	}
	svc := NewStorePaymentService(repo, d)
	buy := func(ctx context.Context, o *ent.Order, quoted bool) (*storefrontv1.CreatePaymentReply, error) {
		t.Helper()
		req := &storefrontv1.CreatePaymentRequest{OrderNo: o.OrderNo, Channel: "epay"}
		if quoted {
			q, err := svc.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{OrderNo: o.OrderNo, Channel: "epay"})
			if err != nil {
				t.Fatal(err)
			}
			req.QuoteKey = q.QuoteKey
		}
		return svc.CreatePayment(ctx, req)
	}
	old := createOrder("risk-pay-old", 1)
	d.Client.Payment.Create().SetOrderID(old.ID).SetChannel("epay").SetDriverSnapshot("epay").
		SetAmount(1000).SetCreatedAt(time.Now().UTC().Add(-2 * time.Hour)).SaveX(ctx)
	firstOrder := createOrder("risk-pay-one", 1)
	first, err := buy(userCtx(1, "2001:db8:abcd:10::1"), firstOrder, true)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := buy(userCtx(1, "2001:db8:abcd:10::2"), firstOrder, true)
	if err != nil || retry.GetPaymentId() != first.GetPaymentId() {
		t.Fatalf("payment reuse should not consume quota: %v", err)
	}
	for _, tc := range []struct {
		ctx    context.Context
		order  *ent.Order
		reason string
	}{
		{userCtx(1, "192.0.2.1"), firstOrder, "payment.RISK_ORDER_LIMIT"},
		{userCtx(1, "192.0.2.1"), createOrder("risk-pay-two", 1), "payment.RISK_ACCOUNT_LIMIT"},
		{userCtx(2, "2001:db8:abcd:10::3"), createOrder("risk-pay-three", 2), "payment.RISK_IP_LIMIT"},
	} {
		_, err := buy(tc.ctx, tc.order, false)
		if errors.Code(err) != 429 || errors.Reason(err) != tc.reason {
			t.Fatalf("wanted %s, got %v", tc.reason, err)
		}
	}
	if count := d.Client.Payment.Query().CountX(ctx); count != 2 {
		t.Fatalf("over-limit calls wrote payments: %d", count)
	}
	if _, err := repo.CreatePayment(ctx, firstOrder.ID, "balance", 1000, ""); err != nil {
		t.Fatalf("balance payment was counted as another online checkout: %v", err)
	}
	setLimit(checkoutguard.EnabledKey, "false")
	if _, err := buy(userCtx(1, "2001:db8:abcd:10::2"), firstOrder, false); err != nil {
		t.Fatalf("turning off limits did not take effect: %v", err)
	}
}

func TestNativeCheckoutUsesPaymentQuota(t *testing.T) {
	d, repo, _, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	if err := settings.NewRepoImpl(d).Put(ctx, checkoutguard.Group, checkoutguard.PaymentUserKey, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		beTestResponse(w, request)
	}))
	defer gateway.Close()
	ch := beTestChannel(t, repo, gateway.URL, "fixed")
	newOrder := func(no string) uint64 {
		return d.Client.Order.Create().SetOrderNo(no).SetUserID(1).SetStatus(order.StatusPendingPayment).
			SetTotalAmount(1000).SetBaseCurrency("CNY").SetExpiredAt(time.Now().Add(15 * time.Minute)).SaveX(ctx).ID
	}
	first := newOrder("native-limit-first")
	p, err := repo.createBepusdtPayment(ctx, ch.ID, first, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if retry, err := repo.createBepusdtPayment(ctx, ch.ID, first, 0, ""); err != nil || retry.PaymentID != p.PaymentID {
		t.Fatalf("existing link stopped being available: %v", err)
	}
	if _, err := repo.createBepusdtPayment(ctx, ch.ID, newOrder("native-limit-second"), 0, ""); errors.Reason(err) != "payment.RISK_ACCOUNT_LIMIT" {
		t.Fatalf("native gateway bypassed the configured account rule: %v", err)
	}
	if calls.Load() != 1 || d.Client.Payment.Query().CountX(ctx) != 1 {
		t.Fatalf("quota caused unexpected provider calls: %d", calls.Load())
	}
}
