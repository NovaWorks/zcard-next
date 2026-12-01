package supply

import (
	"context"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/mods/order"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

// The full positive order journey uses two real sites over ZCard in
// scripts/test_social_page_integration.py. Old native-provider rows must fail closed.
func TestOpenSourceSocialRequiresZCardSupply(t *testing.T) {
	n, d, provider, ctx, p := nativeSocialEnv(t)
	if supplyport.SupportsSocialRetail("csn19", 7.2) || !supplyport.SupportsSocialRetail("zcard", 1) || supplyport.SupportsSocialRetail("zcard", 7.2) {
		t.Fatal("invalid open-source retail driver boundary")
	}
	if _, err := n.g.repo.OpenCredentials(n.conn); kerrors.Reason(err) != "supply.DRIVER_UNAVAILABLE" {
		t.Fatalf("legacy provider credentials available: %v", err)
	}
	if _, err := n.g.OpenSocial(ctx, n.conn.ID); err == nil {
		t.Fatal("legacy provider opened for retail")
	}
	if _, err := n.g.OpenSocialProvider(ctx, n.conn.ID); err == nil {
		t.Fatal("legacy provider opened for wholesale")
	}
	svc := NewAdminSupplyService(n.g.repo, nil)
	if _, err := svc.CreateConnection(context.Background(), &adminv1.CreateConnectionRequest{Driver: "csn19", Name: "direct", BaseUrl: "https://8.8.8.8", Credentials: "{}", ExchangeRate: 7.2}); kerrors.Reason(err) != "supply.DRIVER_UNAVAILABLE" {
		t.Fatalf("direct connection created: %v", err)
	}
	if _, err := svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: n.conn.ID, Settings: pageSettings("legacy-page")}); kerrors.Reason(err) != "supply.INVALID_SOCIAL_PAGE" {
		t.Fatalf("legacy provider page enabled: %v", err)
	}
	store := order.NewStoreSocialProductService(&order.OrderUsecase{Data: d, StockGate: n.g}, nil)
	if _, err := store.Schema(ctx, &storefrontv1.SocialProductRequest{ProductId: p.ID}); kerrors.Reason(err) != "social.CONNECTION_UNAVAILABLE" {
		t.Fatalf("legacy product schema accepted: %v", err)
	}
	if _, err := store.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: p.ID, Parameters: map[string]string{"link": "https://example.com", "quantity": "1000"}}); kerrors.Reason(err) != "social.CONNECTION_UNAVAILABLE" {
		t.Fatalf("legacy product quote accepted: %v", err)
	}
	if provider.purchases != 0 || d.Client.SocialQuote.Query().CountX(ctx) != 0 || d.Client.Order.Query().CountX(ctx) != 0 {
		t.Fatal("denied legacy path created purchase state")
	}
}
