package supply

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory"
	"github.com/NovaWorks/zcard-next/server/internal/mods/notify"
	"github.com/NovaWorks/zcard-next/server/internal/mods/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/procurement"
	settingsmod "github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

type workspaceGateway struct {
	*Gateway
	client supplyport.SocialClient
}

func (g *workspaceGateway) OpenSocial(context.Context, uint64) (supplyport.SocialClient, error) {
	return g.client, nil
}

func TestSocialWorkspaceGuestAndMemberBatchJourney(t *testing.T) {
	for _, guest := range []bool{false, true} {
		t.Run(fmt.Sprintf("guest=%v", guest), func(t *testing.T) {
			n, d, provider, member, p := nativeSocialEnv(t)
			ctx := member
			if guest {
				ctx = context.Background()
			}
			// The injected client is a local fixture. The production factory remains
			// ZCard-only, as TestOpenSourceSocialRequiresZCardSupply verifies.
			n.conn = d.Client.SupplyConnection.UpdateOneID(n.conn.ID).SetDriver("zcard").SetExchangeRate(1).SaveX(ctx)
			gateway := &workspaceGateway{Gateway: n.g, client: n}
			cipher, e := inventory.NewCardCipher(make([]byte, 32))
			if e != nil {
				t.Fatal(e)
			}
			gen, e := id.NewGenerator(1)
			if e != nil {
				t.Fatal(e)
			}
			uc := &order.OrderUsecase{Data: d, Gen: gen, AccessCipher: cipher, StockGate: gateway}
			tradeSettings := settingsmod.NewRepoImpl(d)
			uc.Settings = notify.ProvideSettingsReader(tradeSettings)
			store := order.NewStoreSocialProductService(uc, nil)
			root := d.Client.Category.Create().SetName("自定义业务").SetIcon("✨").SaveX(ctx)
			child := d.Client.Category.Create().SetName("稳定服务").SetIcon("✅").SetParentID(root.ID).SaveX(ctx)
			excluded := d.Client.Category.Create().SetName("不展示").SaveX(ctx)
			schema, e := n.SocialSchema(ctx, "1")
			if e != nil {
				t.Fatal(e)
			}
			raw, _ := json.Marshal(schema)
			var schemaJSON map[string]any
			_ = json.Unmarshal(raw, &schemaJSON)
			p = d.Client.Product.UpdateOneID(p.ID).SetCategoryID(child.ID).SetSocialSchema(schemaJSON).SaveX(ctx)
			other := d.Client.Product.Create().SetName("不稳定业务").SetSlug("excluded-service").SetStatus(1).SetProductKind("social_service").SetDeliveryKind("social_service").SetUpstreamSourceID(n.conn.ID).SetUpstreamProductCode("excluded").SetCategoryID(excluded.ID).SetSocialSchema(schemaJSON).SaveX(ctx)
			settings := map[string]any{"social_page": map[string]any{"enabled": true, "slug": "workspace", "title": "自定义服务", "category_ids": []uint64{root.ID}}}
			conn := d.Client.SupplyConnection.UpdateOneID(n.conn.ID).SetSettings(settings).SaveX(ctx)
			if e = data.BindSocialPageRoute(ctx, d.Client, nil, conn); e != nil {
				t.Fatal(e)
			}
			n.conn = conn
			schema, e = n.SocialSchema(ctx, "1")
			if e != nil {
				t.Fatal(e)
			}
			page, e := store.Page(context.Background(), &storefrontv1.SocialPageRequest{Slug: "workspace"})
			if e != nil || len(page.GetItems()) != 1 || page.Items[0].Id != p.ID || len(page.Categories) != 1 || page.Categories[0].Icon != "✅" {
				t.Fatal("custom category scope/icon", page, e)
			}
			if _, e = store.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: other.ID, PageSlug: "workspace"}); kerrors.Reason(e) != "social.PRODUCT_UNAVAILABLE" {
				t.Fatal("excluded service quote", e)
			}
			if _, e = store.Schema(ctx, &storefrontv1.SocialProductRequest{ProductId: other.ID, PageSlug: "workspace"}); kerrors.Reason(e) != "social.PRODUCT_UNAVAILABLE" {
				t.Fatal("excluded service schema", e)
			}
			ids := []string{}
			for i := 0; i < 2; i++ {
				quote, e := store.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: p.ID, PageSlug: "workspace", SchemaRevision: schema.Revision, Parameters: map[string]string{"link": fmt.Sprintf("https://example.test/target-%d", i), "quantity": "1000"}})
				if e != nil || quote.GetAmountCents() != 4 {
					t.Fatal("quote", quote, e)
				}
				ids = append(ids, quote.QuoteId)
			}
			req := &storefrontv1.SocialRetailBuyRequest{ProductId: p.ID, QuoteIds: ids, PageSlug: "workspace", RequestId: uuid.NewString(), GuestContact: "guest@example.test"}
			bad := proto.Clone(req).(*storefrontv1.SocialRetailBuyRequest)
			bad.QuoteIds = []string{ids[0], ids[0]}
			bad.RequestId = uuid.NewString()
			if _, e = store.Buy(ctx, bad); e == nil || d.Client.Order.Query().CountX(ctx) != 0 {
				t.Fatal("duplicate quote accepted", e)
			}
			if guest {
				bad = proto.Clone(req).(*storefrontv1.SocialRetailBuyRequest)
				bad.GuestContact = ""
				if _, e = store.Buy(ctx, bad); e == nil {
					t.Fatal("guest recovery email missing")
				}
			}
			expires := d.Client.SocialQuote.GetX(ctx, ids[1]).ExpiresAt
			d.Client.SocialQuote.UpdateOneID(ids[1]).SetExpiresAt(0).ExecX(ctx)
			expired := proto.Clone(req).(*storefrontv1.SocialRetailBuyRequest)
			expired.RequestId = uuid.NewString()
			if _, e = store.Buy(ctx, expired); e == nil || d.Client.Order.Query().CountX(ctx) != 0 || d.Client.SocialQuote.GetX(ctx, ids[0]).ConsumedBy != "" {
				t.Fatal("batch was not atomic on expired quote", e)
			}
			d.Client.SocialQuote.UpdateOneID(ids[1]).SetExpiresAt(expires).ExecX(ctx)
			result, e := store.Buy(ctx, req)
			if e != nil || result.GetTotalCents() != 8 || (guest && len(result.OrderAccessToken) != 43) {
				t.Fatal("combined order", result, e)
			}
			if guest {
				// Closing guest checkout must still permit replay of a committed order.
				if e := tradeSettings.Put(ctx, "trade", "guest_checkout", json.RawMessage("false")); e != nil {
					t.Fatal(e)
				}
			}
			again, e := store.Buy(ctx, req)
			if e != nil || again.OrderNo != result.OrderNo || again.OrderAccessToken != result.OrderAccessToken || d.Client.Order.Query().CountX(ctx) != 1 {
				t.Fatal("response loss replay", again, e)
			}
			bad = proto.Clone(req).(*storefrontv1.SocialRetailBuyRequest)
			bad.QuoteIds = []string{ids[1], ids[0]}
			if _, e = store.Buy(ctx, bad); e == nil {
				t.Fatal("changed batch reused purchase ID")
			}
			detailSvc := order.NewStoreOrderService(uc, nil)
			detail, e := detailSvc.GetOrder(ctx, &storefrontv1.GetOrderRequest{OrderNo: result.OrderNo, OrderAccessToken: result.OrderAccessToken})
			if e != nil || len(detail.GetItems()) != 2 {
				t.Fatal("batch detail", detail, e)
			}
			for _, item := range detail.Items {
				if item.FormAnswersJson == "" || item.AmountCents != 4 {
					t.Fatal("original per-link details missing", item)
				}
			}
			if guest {
				if _, e = detailSvc.GetOrder(ctx, &storefrontv1.GetOrderRequest{OrderNo: result.OrderNo}); e == nil {
					t.Fatal("guest order public without token")
				}
				if _, e = detailSvc.GetOrder(tenancy.WithContext(ctx, tenancy.Context{SubsiteID: 99}), &storefrontv1.GetOrderRequest{OrderNo: result.OrderNo, OrderAccessToken: result.OrderAccessToken}); e == nil {
					t.Fatal("cross-site guest access")
				}
			}
			if provider.purchases != 0 || d.Client.SocialTask.Query().CountX(ctx) != 0 {
				t.Fatal("submitted before payment")
			}
			for i := 0; i < 2; i++ {
				if e = uc.MarkPaid(ctx, result.OrderNo); e != nil {
					t.Fatal("pay", e)
				}
			}
			tasks := d.Client.SocialTask.Query().AllX(ctx)
			if len(tasks) != 2 {
				t.Fatal("missing/duplicate link tasks", len(tasks))
			}
			for _, task := range tasks {
				if task.RetailPaidAmount != 4 {
					t.Fatal("charged whole batch to individual task", task)
				}
			}
			worker := procurement.NewProcureService(procurement.NewProcureRepo(d), gateway, nil, cipher, nil, nil, nil, nil, nil)
			worker.RunSocial(ctx)
			for _, task := range tasks {
				d.Client.SocialTask.UpdateOneID(task.ID).SetNextRunAt(0).ExecX(ctx)
			}
			worker.RunSocial(ctx)
			if provider.purchases != 2 || d.Client.Order.Query().OnlyX(ctx).Status != "delivered" {
				t.Fatal("batch fulfillment", provider.purchases, d.Client.Order.Query().OnlyX(ctx).Status)
			}
			for _, item := range d.Client.OrderItem.Query().AllX(ctx) {
				if item.FulfillmentStatus != "delivered" {
					t.Fatal("link not completed", item)
				}
			}
			progress := procurement.NewStoreSocialOrderService(worker)
			if guest {
				server := khttp.NewServer()
				storefrontv1.RegisterStoreSocialOrderServiceHTTPServer(server, progress)
				host := httptest.NewServer(server)
				defer host.Close()
				check := func(item uint64, token string, want int) {
					t.Helper()
					req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/storefront/orders/%s/social?item_id=%d", host.URL, result.OrderNo, item), nil)
					req.Header.Set("X-Order-Access-Token", token)
					response, e := http.DefaultClient.Do(req)
					if e != nil {
						t.Fatal(e)
					}
					defer response.Body.Close()
					if response.StatusCode != want {
						t.Fatal("progress credential/item scope", response.StatusCode, want)
					}
				}
				check(detail.Items[0].Id, result.OrderAccessToken, 200)
				check(detail.Items[1].Id, result.OrderAccessToken, 200)
				check(detail.Items[0].Id, "", 404)
				check(999999, result.OrderAccessToken, 404)
				actionID := uuid.NewString()
				for _, token := range []string{"", result.OrderAccessToken, result.OrderAccessToken} {
					body := fmt.Sprintf(`{"request_id":%q,"item_id":%d}`, actionID, detail.Items[0].Id)
					req, _ := http.NewRequest(http.MethodPost, host.URL+"/api/v1/storefront/orders/"+result.OrderNo+"/social/refill", strings.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("X-Order-Access-Token", token)
					response, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					response.Body.Close()
					want := 200
					if token == "" {
						want = 404
					}
					if response.StatusCode != want {
						t.Fatal("per-link action authorization", response.StatusCode, want)
					}
				}
				operation := d.Client.SocialOperation.Query().OnlyX(ctx)
				task := d.Client.SocialTask.GetX(ctx, operation.TaskID)
				if task.OrderItemID != detail.Items[0].Id {
					t.Fatal("action targeted a different link")
				}

			} else {
				for _, item := range detail.Items {
					if _, e = progress.Get(ctx, &storefrontv1.SocialRetailOrderRequest{OrderNo: result.OrderNo, ItemId: item.Id}); e != nil {
						t.Fatal(e)
					}
				}
			}
			// Explicit empty category selection must stay empty, including direct page URLs.
			settings["social_page"].(map[string]any)["category_ids"] = []uint64{}
			d.Client.SupplyConnection.UpdateOneID(conn.ID).SetSettings(settings).ExecX(ctx)
			empty, e := store.Page(ctx, &storefrontv1.SocialPageRequest{Slug: "workspace"})
			if e != nil || len(empty.Items) != 0 || empty.PageKey == page.PageKey {
				t.Fatal("empty selection broadened/identity unchanged", empty, e)
			}
			if _, e = store.Schema(ctx, &storefrontv1.SocialProductRequest{ProductId: p.ID, PageSlug: "workspace"}); kerrors.Reason(e) != "social.PRODUCT_UNAVAILABLE" {
				t.Fatal("empty-scope direct access", e)
			}
		})
	}
}
