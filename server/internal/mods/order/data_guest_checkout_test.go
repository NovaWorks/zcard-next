package order

import (
	"context"
	"encoding/json"
	"testing"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/mods/notify"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/go-kratos/kratos/v3/errors"
)

func TestGuestCheckoutSetting(t *testing.T) {
	d, uc, productID := newGateEnv(t)
	ctx := context.Background()
	repo := settings.NewRepoImpl(d)
	uc.Settings = notify.ProvideSettingsReader(repo)
	orders := NewStoreOrderService(uc, nil)
	social := NewStoreSocialProductService(uc, nil)
	req := &storefrontv1.CreateOrderRequest{
		Items:         []*storefrontv1.OrderItemInput{{ProductId: productID, Quantity: 1}},
		Contact:       "guest@example.test",
		QueryPassword: "test1234",
	}

	if reply, err := orders.CreateOrder(ctx, req); err != nil || reply.GetOrderNo() == "" {
		t.Fatalf("missing setting must allow guest checkout: %v", err)
	}
	if err := repo.Put(ctx, "trade", "guest_checkout", json.RawMessage("false")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"create", func() error { _, err := orders.CreateOrder(ctx, req); return err }},
		{"quote", func() error { _, err := orders.QuoteOrder(ctx, req); return err }},
		{"social quote", func() error {
			_, err := social.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: productID})
			return err
		}},
		{"social buy", func() error {
			_, err := social.Buy(ctx, &storefrontv1.SocialRetailBuyRequest{
				ProductId: productID, QuoteId: "old-quote", GuestContact: req.Contact,
				RequestId: "0c91c532-532a-4a99-9d5c-418dd7cbe21c",
			})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); errors.Code(err) != 401 || errors.Reason(err) != "order.GUEST_CHECKOUT_DISABLED" {
				t.Fatalf("guest should be asked to sign in: %v", err)
			}
		})
	}
	if count := d.Client.Order.Query().CountX(ctx); count != 1 {
		t.Fatalf("disabled checkout created extra orders: %d", count)
	}
	if reply, err := orders.CreateOrder(userCtx(42), req); err != nil || reply.GetOrderNo() == "" {
		t.Fatalf("member checkout should work: %v", err)
	}
	if err := repo.Put(ctx, "trade", "guest_checkout", json.RawMessage("true")); err != nil {
		t.Fatal(err)
	}
	if reply, err := orders.CreateOrder(ctx, req); err != nil || reply.GetOrderNo() == "" {
		t.Fatalf("re-enabled guest checkout should work: %v", err)
	}
}
