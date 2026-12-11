package order

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	entorder "github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
	"github.com/go-kratos/kratos/v3/errors"
)

func TestCheckoutOrderLimits(t *testing.T) {
	d, uc, productID := newGateEnv(t)
	ctx := context.Background()
	repo := settings.NewRepoImpl(d)
	riskSettings(t, repo, map[string]string{
		checkoutguard.PendingUserKey: "1", checkoutguard.OrderUserKey: "2", checkoutguard.OrderIPKey: "1",
	})
	d.Client.Order.Create().SetOrderNo("old-rate-fixture").SetUserID(1).SetRiskIP("192.0.2.8").
		SetTotalAmount(100).SetStatus(entorder.StatusPendingPayment).
		SetCreatedAt(time.Now().UTC().Add(-2 * time.Hour)).SetExpiredAt(time.Now().UTC().Add(-time.Hour)).SaveX(ctx)
	makeInput := func(userID uint64, ip, key string) CreateOrderInput {
		return CreateOrderInput{UserID: userID, ClientIP: ip, IdempotencyKey: key, QueryPassword: "test1234",
			Contact: "fixture@example.test", Items: []OrderItemInput{{ProductID: productID, Quantity: 1}}}
	}
	in := makeInput(1, "192.0.2.8:41401", "original")
	first, err := uc.CreateOrder(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Client.Order.Query().Where(entorder.OrderNo(first.OrderNo)).OnlyX(ctx).RiskIP; got != "192.0.2.8" {
		t.Fatalf("stored peer includes ephemeral port: %q", got)
	}
	in.ClientIP = "192.0.2.9:41502"
	retry, err := uc.CreateOrder(ctx, in)
	if err != nil || retry.OrderNo != first.OrderNo {
		t.Fatalf("idempotent repeat rejected: %v", err)
	}
	mustRejectOrder(t, uc, makeInput(1, "192.0.2.9:41407", ""), "order.RISK_PENDING_USER")
	mustRejectOrder(t, uc, makeInput(0, "192.0.2.8:41409", ""), "order.RISK_ORDER_IP")

	d.Client.Order.Update().Where(entorder.OrderNo(first.OrderNo)).SetStatus(entorder.StatusCanceled).SetClosedAt(time.Now().UTC()).ExecX(ctx)
	second, err := uc.CreateOrder(ctx, makeInput(1, "192.0.2.9:41409", ""))
	if err != nil {
		t.Fatal(err)
	}
	d.Client.Order.Update().Where(entorder.OrderNo(second.OrderNo)).SetStatus(entorder.StatusPaid).ExecX(ctx)
	mustRejectOrder(t, uc, makeInput(1, "192.0.2.10:41409", ""), "order.RISK_ORDER_USER")
	if n := d.Client.Order.Query().CountX(ctx); n != 3 {
		t.Fatalf("rejected calls wrote orders: %d", n)
	}
	riskSettings(t, repo, map[string]string{checkoutguard.OrderUserKey: "0", checkoutguard.UnpaidUserKey: "1"})
	mustRejectOrder(t, uc, makeInput(1, "192.0.2.10:41409", ""), "order.RISK_UNPAID_USER")
	riskSettings(t, repo, map[string]string{checkoutguard.EnabledKey: "false"})
	if _, err := uc.CreateOrder(ctx, makeInput(1, "192.0.2.8:41419", "")); err != nil {
		t.Fatalf("disabled limits should take effect immediately: %v", err)
	}
}

func mustRejectOrder(t *testing.T, uc *OrderUsecase, input CreateOrderInput, reason string) {
	t.Helper()
	_, err := uc.CreateOrder(context.Background(), input)
	if err == nil || errors.Code(mapOrderErr(err)) != 429 || errors.Reason(mapOrderErr(err)) != reason {
		t.Fatalf("wanted HTTP 429 %s, got %v", reason, err)
	}
}

func riskSettings(t *testing.T, repo *settings.RepoImpl, values map[string]string) {
	t.Helper()
	for key, raw := range values {
		if err := repo.Put(context.Background(), checkoutguard.Group, key, json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
	}
}

func checkConcurrentOrderRisk(t *testing.T, d *data.Data) {
	t.Helper()
	ctx := context.Background()
	riskSettings(t, settings.NewRepoImpl(d), map[string]string{checkoutguard.PendingIPKey: "1"})
	gen, err := id.NewGenerator(1)
	if err != nil {
		t.Fatal(err)
	}
	// Use distinct products so a product lock cannot accidentally enforce the IP quota.
	uc := &OrderUsecase{Data: d, Inv: fakeInventory{}, Gen: gen, Outbox: &captureWriter{}}
	inputs := make([]CreateOrderInput, 2)
	for i := range inputs {
		p := d.Client.Product.Create().SetName(fmt.Sprintf("risk product %d", i)).SetSlug(fmt.Sprintf("risk-product-%d", i)).
			SetPrice(1000).SetStockType("card").SetStatus(1).SetUpstreamSourceID(9).SetUpstreamProductCode(fmt.Sprint(i)).SaveX(ctx)
		inputs[i] = CreateOrderInput{UserID: uint64(i + 1), ClientIP: fmt.Sprintf("[2001:db8:aa:bb::%d]:40000", i+1),
			QueryPassword: "test1234", Contact: "fixture@example.test", Items: []OrderItemInput{{ProductID: p.ID, Quantity: 1}}}
	}
	start, results := make(chan struct{}), make(chan error, len(inputs))
	for _, in := range inputs {
		go func() {
			<-start
			_, e := uc.CreateOrder(ctx, in)
			results <- e
		}()
	}
	close(start)
	var allowed, denied int
	for range inputs {
		switch e := <-results; {
		case e == nil:
			allowed++
		case errors.Reason(e) == "order.RISK_PENDING_IP":
			denied++
		default:
			t.Fatal(e)
		}
	}
	if allowed != 1 || denied != 1 || d.Client.Order.Query().CountX(ctx) != 1 {
		t.Fatalf("quota bypass: allowed=%d denied=%d", allowed, denied)
	}
}
