package inventory

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/card"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware/validate"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"go.einride.tech/aip/fieldbehavior"
	"google.golang.org/protobuf/proto"
)

func TestCardToggleHTTP(t *testing.T) {
	svc, d, p, a, _ := inventorySKUFixture(t)
	ctx := context.Background()
	x := putInventoryCard(t, svc, p, nil, "default", card.StatusAvailable, 0)
	y := putInventoryCard(t, svc, p, &a.ID, "sku", card.StatusAvailable, 0)
	srv := khttp.NewServer(khttp.Middleware(validate.Validator(func(req any) error {
		return fieldbehavior.ValidateRequiredFields(req.(proto.Message))
	})))
	adminv1.RegisterAdminInventoryServiceHTTPServer(srv, svc)
	put := func(path, body string, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/api/v1/admin/inventory/cards/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		srv.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s %s -> %d %s", path, body, w.Code, w.Body.String())
		}
	}
	one := fmt.Sprintf("%d/toggle", y.ID)
	put(one, `{}`, 400)
	put(one, `{"enable":false}`, 200)
	put(one, `{"enable":false}`, 200)
	if d.Client.Card.GetX(ctx, y.ID).Status != card.StatusDisabled {
		t.Fatal("false ignored")
	}
	put(one, `{"enable":true}`, 200)
	base := fmt.Sprintf(`{"product_id":%d,"card_ids":[%d,%d]`, p.ID, x.ID, y.ID)
	put("batch-toggle", base+"}", 400)
	for _, enable := range []bool{false, true} {
		put("batch-toggle", base+fmt.Sprintf(`,"enable":%t}`, enable), 200)
		want := card.StatusDisabled
		if enable {
			want = card.StatusAvailable
		}
		if d.Client.Card.Query().Where(card.StatusEQ(want)).CountX(ctx) != 2 {
			t.Fatal("status mismatch", want)
		}
	}
}

func TestBatchToggleAtomicAndScoped(t *testing.T) {
	svc, d, p, a, _ := inventorySKUFixture(t)
	ctx := context.Background()
	x := putInventoryCard(t, svc, p, nil, "default", card.StatusAvailable, 0)
	y := putInventoryCard(t, svc, p, &a.ID, "sku", card.StatusAvailable, 0)
	other := d.Client.Product.Create().SetName("other").SetSlug("other").SetPrice(100).SaveX(ctx)
	foreign := putInventoryCard(t, svc, other, nil, "other", card.StatusAvailable, 0)
	reject := func(ctx context.Context, ids ...uint64) {
		t.Helper()
		_, err := svc.BatchToggleCards(ctx, &adminv1.BatchToggleCardsRequest{ProductId: p.ID, CardIds: ids, Enable: proto.Bool(false)})
		if err == nil || d.Client.Card.GetX(ctx, x.ID).Status != card.StatusAvailable {
			t.Fatalf("unsafe or partial change %v: %v", ids, err)
		}
	}
	reject(ctx, x.ID, x.ID)
	reject(ctx, x.ID, foreign.ID)
	reject(tenancy.WithContext(ctx, tenancy.Context{SubsiteID: 9}), x.ID)
	d.Client.Product.UpdateOneID(p.ID).SetIsLocked(true).ExecX(ctx)
	reject(ctx, x.ID)
	d.Client.Product.UpdateOneID(p.ID).SetIsLocked(false).ExecX(ctx)
	for _, st := range []card.Status{card.StatusUsed, card.StatusReserved, card.StatusDisabled} {
		d.Client.Card.UpdateOneID(y.ID).SetStatus(st).ExecX(ctx)
		reject(ctx, x.ID, y.ID)
	}
	d.Client.Card.UpdateOneID(y.ID).SetStatus(card.StatusAvailable).ExecX(ctx)
	d.Client.LotteryDraw.Create().SetActivityID(1).SetUserID(1).SetDrawNo("toggle-award").SetRequestKey("toggle-award").SetActivityName("award").SetStatus("delivered").SetRevision(1).SetCardID(y.ID).SetProductID(p.ID).SaveX(ctx)
	reject(ctx, x.ID, y.ID)
}
