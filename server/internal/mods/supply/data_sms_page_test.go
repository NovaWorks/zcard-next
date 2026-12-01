package supply

import (
	"context"
	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/order"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"testing"
)

func TestSMSPageSharesRouteRegistryAndScopesProducts(t *testing.T) {
	repo, d := newTestRepo(t)
	svc := NewAdminSupplyService(repo, nil)
	ctx := context.Background()
	create := func(kind, slug string) (*adminv1.SupplyConnection, error) {
		return svc.CreateConnection(ctx, &adminv1.CreateConnectionRequest{Name: kind, Driver: "zcard", BaseUrl: "https://8.8.8.8", Credentials: "{}", ExchangeRate: 1, Settings: `{"social_page":{"enabled":true,"kind":"` + kind + `","slug":"` + slug + `","title":"独立接码"}}`})
	}
	conn, e := create("sms", "custom-sms-page")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = create("social", "custom-sms-page"); kerrors.Reason(e) != "supply.SOCIAL_PAGE_ROUTE_OCCUPIED" {
		t.Fatal("cross-kind route conflict accepted", e)
	}
	p := d.Client.Product.Create().SetName("SMS channel").SetSlug("sms-page-product").SetProductKind("sms_channel").SetDeliveryKind("sms_activation").SetUpstreamSourceID(conn.Id).SetUpstreamProductCode("17").SetStatus(1).SaveX(ctx)
	d.Client.Product.Create().SetName("Other channel").SetSlug("sms-other").SetProductKind("sms_channel").SetDeliveryKind("sms_activation").SetUpstreamSourceID(999).SetStatus(1).SaveX(ctx)
	pageSvc := order.NewStoreSocialProductService(&order.OrderUsecase{Data: d}, nil)
	page, e := pageSvc.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "custom-sms-page"})
	if e != nil || page.Kind != "sms" || len(page.Items) != 1 || page.Items[0].Id != p.ID {
		t.Fatal(page, e)
	}
	before := data.SMSConnectionIdentity(d.Client.SupplyConnection.GetX(ctx, conn.Id))
	if _, e = svc.UpdateConnection(ctx, &adminv1.UpdateConnectionRequest{Id: conn.Id, Settings: `{"social_page":{"enabled":true,"kind":"sms","slug":"renamed-sms"}}`}); e != nil {
		t.Fatal(e)
	}
	if data.SMSConnectionIdentity(d.Client.SupplyConnection.GetX(ctx, conn.Id)) != before {
		t.Fatal("page rename changed purchase identity")
	}
	if _, e = pageSvc.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "custom-sms-page"}); kerrors.Code(e) != 404 {
		t.Fatal("old route stayed active", e)
	}
}

func TestSMSPageRejectsDirectProviderInOpenSource(t *testing.T) {
	repo, _ := newTestRepo(t)
	svc := NewAdminSupplyService(repo, nil)
	_, e := svc.CreateConnection(context.Background(), &adminv1.CreateConnectionRequest{Name: "direct", Driver: "grizzly", BaseUrl: "https://8.8.8.8/stubs/handler_api.php", Credentials: `{"api_key":"fixture"}`, ExchangeRate: 7, Settings: `{"social_page":{"enabled":true,"kind":"sms","slug":"direct"}}`})
	if e == nil {
		t.Fatal("open-source accepted direct Grizzly channel")
	}
}
