package supply

import (
	"context"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"strconv"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	"github.com/NovaWorks/zcard-next/server/internal/mods/order"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func pageSettings(slug string) string {
	return `{"social_page":{"enabled":true,"slug":"` + slug + `","title":"在线服务"}}`
}

func TestSocialPageRouteOwnership(t *testing.T) {
	repo, d := newTestRepo(t)
	svc := NewAdminSupplyService(repo, nil)
	ctx := context.Background()
	create := func(name, slug string) (*adminv1.SupplyConnection, error) {
		return svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: name, Driver: "zcard", BaseUrl: "https://8.8.8.8", Credentials: "{}", ExchangeRate: 1, Settings: pageSettings(slug)})
	}
	a, err := create("first", "custom-one")
	if err != nil {
		t.Fatal(err)
	}
	b, err := create("second", "custom-two")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = create("duplicate", "custom-one"); kerrors.Reason(err) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatalf("duplicate create: %v", err)
	}
	if d.Client.SupplyConnection.Query().CountX(ctx) != 2 {
		t.Fatal("failed route claim left an orphan connection")
	}
	if _, err = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: b.Id, Settings: pageSettings("custom-one")}); kerrors.Reason(err) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatalf("duplicate rename: %v", err)
	}
	conn, cfg, err := data.FindSocialPage(ctx, d.Client, "custom-two")
	if err != nil || conn == nil || conn.ID != b.Id || cfg.Slug != "custom-two" {
		t.Fatal("failed rename did not preserve original route", conn, cfg, err)
	}
	if _, err = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: a.Id, Settings: pageSettings("renamed")}); err != nil {
		t.Fatal(err)
	}
	if conn, _, err = data.FindSocialPage(ctx, d.Client, "custom-one"); err != nil || conn != nil {
		t.Fatal("old route not released", conn, err)
	}
	if _, err = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: b.Id, Settings: pageSettings("custom-one")}); err != nil {
		t.Fatal("released route could not be claimed", err)
	}
	if _, err = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: b.Id, Status: "disabled"}); err != nil {
		t.Fatal(err)
	}
	if conn, _, err = data.FindSocialPage(ctx, d.Client, "custom-one"); err != nil || conn != nil {
		t.Fatal("disabled connection page remained active", conn, err)
	}
	if _, err = create("reserved-while-disabled", "custom-one"); kerrors.Reason(err) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatal("disabled channel lost its route reservation", err)
	}
	if _, err = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: b.Id, Settings: "{}"}); err != nil {
		t.Fatal(err)
	}
	if _, err = create("released", "custom-one"); err != nil {
		t.Fatal("disabling page did not release route", err)
	}
	if _, err = svc.DeleteConnection(ctx, &adminv1.DeleteConnectionRequest{Id: a.Id}); err != nil {
		t.Fatal(err)
	}
	if _, err = create("after-delete", "renamed"); err != nil {
		t.Fatal("delete did not release route", err)
	}
	// The database constraint, not an in-memory map, prevents competing instances
	// from claiming the same alias.
	_, err = d.Client.Setting.Create().SetGroup(data.SocialPageRouteGroup).SetKey("renamed").SetValue([]byte(`999`)).Save(ctx)
	if !ent.IsConstraintError(err) {
		t.Fatalf("route ownership lacks a database unique constraint: %v", err)
	}
	if got := d.Client.Setting.Query().Where(setting.Group(data.SocialPageRouteGroup), setting.Key("renamed")).CountX(ctx); got != 1 {
		t.Fatal("multiple route owners", got)
	}
	for _, slug := range []string{"api", "member", "service-page", "Haoma", "a/b", "/haoma", "haoma?x", "a" + strings.Repeat("b", 48)} {
		if _, err = create("invalid", slug); err == nil {
			t.Fatalf("invalid/reserved route accepted: %q", slug)
		}
	}
	svc.SetSocialPageAdminPath(func(context.Context) (string, error) { return "/startup-private/sub", nil })
	if _, e := create("startup-root-conflict", "startup-private"); kerrors.Reason(e) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatal("startup private entry conflict not rejected", e)
	}
	d.Client.Setting.Create().SetGroup("site").SetKey("admin_path").SetValue([]byte(`"/private-control/sub"`)).ExecX(ctx)
	if _, err = create("admin-conflict", "private-control"); kerrors.Reason(err) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatal("private admin root conflict not rejected", err)
	}
}

func TestSocialPageCatalogIsolationAndGuestValidation(t *testing.T) {
	repo, d := newTestRepo(t)
	svc := NewAdminSupplyService(repo, nil)
	ctx := context.Background()
	a, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: "page", Driver: "zcard", BaseUrl: "https://8.8.8.8", Credentials: "{}", ExchangeRate: 1, Settings: pageSettings("catalog-test")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: "other", Driver: "zcard", BaseUrl: "https://8.8.4.4", Credentials: "{}", ExchangeRate: 1})
	if err != nil {
		t.Fatal(err)
	}
	hidden := d.Client.Category.Create().SetName("hidden parent").SetHide(true).SaveX(ctx)
	child := d.Client.Category.Create().SetName("Telegram hidden").SetParentID(hidden.ID).SaveX(ctx)
	visible := d.Client.Category.Create().SetName("TikTok 浏览量").SaveX(ctx)
	schema := map[string]any{"version": 1, "revision": "fixture", "profile": "Default", "purchasable": true, "billing": map[string]any{"rate": "9.99", "currency": "USD", "verified": true}, "quantity": map[string]any{"mode": "explicit", "field": "quantity", "min": 100, "max": 10000}, "fields": []any{map[string]any{"key": "link", "type": "url", "required": true}}, "display_price": map[string]any{"amount_cents": 1}}
	makeProduct := func(name string, source, category uint64, status int8) *ent.Product {
		return d.Client.Product.Create().SetName(name).SetSlug(name).SetStatus(status).SetProductKind("social_service").SetDeliveryKind("social_service").SetUpstreamSourceID(source).SetUpstreamProductCode(name).SetCategoryID(category).SetSocialSchema(schema).SaveX(ctx)
	}
	wanted := makeProduct("TikTok-visible", a.Id, visible.ID, 1)
	uncategorized := makeProduct("Telegram-visible", a.Id, 0, 1)
	other := makeProduct("other-connection", b.Id, visible.ID, 1)
	makeProduct("hidden-child", a.Id, child.ID, 1)
	makeProduct("disabled", a.Id, visible.ID, 0)
	store := order.NewStoreSocialProductService(&order.OrderUsecase{Data: d}, nil)
	result, err := store.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "catalog-test"})
	if err != nil || len(result.Items) != 2 || result.Total != 2 {
		t.Fatal("catalog scope", result, err)
	}
	if len(result.Categories) != 1 || result.Categories[0].Id != visible.ID {
		t.Fatal("categories leaked another connection or a hidden branch", result.Categories)
	}
	for _, item := range result.Items {
		public := item.SocialSchema.AsMap()
		if _, ok := public["billing"].(map[string]any)["rate"]; ok {
			t.Fatal("private provider rate leaked")
		}
		if _, ok := public["display_price"]; ok {
			t.Fatal("unrepriced display metadata leaked")
		}
	}
	filtered, err := store.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "catalog-test", Platform: "tiktok"})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].Id != wanted.ID {
		t.Fatal("platform filter", filtered, err)
	}
	filtered, err = store.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "catalog-test", Keyword: "S" + strconv.FormatUint(uncategorized.ID, 10)})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].Id != uncategorized.ID {
		t.Fatal("local service ID lookup", filtered, err)
	}
	if _, err = store.Schema(ctx, &storefrontv1.SocialProductRequest{ProductId: wanted.ID}); kerrors.Reason(err) != "social.UNAVAILABLE" {
		t.Fatal("guest schema must still require a usable service gateway", err)
	}
	if _, err = store.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: wanted.ID}); kerrors.Reason(err) != "social.UNAVAILABLE" {
		t.Fatal("guest quote must still require a usable service gateway", err)
	}
	if _, err = store.Buy(ctx, &storefrontv1.SocialRetailBuyRequest{ProductId: wanted.ID, RequestId: "fixture"}); kerrors.Reason(err) != "social.REQUEST_ID" {
		t.Fatal("guest order accepted an invalid request ID", err)
	}

	member := identity.WithClaims(ctx, &authn.Claims{Subject: 7, Realm: authn.RealmUser})
	if _, e := store.Schema(member, &storefrontv1.SocialProductRequest{ProductId: other.ID, PageSlug: "catalog-test"}); kerrors.Reason(e) != "social.PRODUCT_UNAVAILABLE" {
		t.Fatal("page-scoped schema accepted another connection", e)
	}
	if _, e := store.Quote(member, &storefrontv1.SocialRetailQuoteRequest{ProductId: other.ID, PageSlug: "catalog-test"}); kerrors.Reason(e) != "social.PRODUCT_UNAVAILABLE" {
		t.Fatal("page-scoped quote accepted another connection", e)
	}
	if len(result.PageKey) != 64 || filtered.PageKey != result.PageKey {
		t.Fatal("missing or unstable opaque page identity")
	}
	if d.Client.Order.Query().CountX(ctx) != 0 || d.Client.SocialQuote.Query().CountX(ctx) != 0 {
		t.Fatal("public browsing created purchase state")
	}
}
