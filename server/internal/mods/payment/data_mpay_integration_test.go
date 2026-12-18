//go:build integration

package payment

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	ordermod "github.com/NovaWorks/zcard-next/server/internal/mods/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/testint"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestMPayConcurrentMySQL(t *testing.T)    { testMPayConcurrency(t, testint.MySQL(t)) }
func TestMPayConcurrentPostgres(t *testing.T) { testMPayConcurrency(t, testint.PG(t)) }
func testMPayConcurrency(t *testing.T, h *testint.Harness) {
	box, e := crypto.NewBox(make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	w := wallet.NewWalletRepoImpl(h.Data)
	repo := NewPaymentRepoImpl(h.Data, box, NewRegistry(), nil, wallet.ProvidePortWallet(w), wallet.ProvidePortPoints(w), &captureWriter{}, nil, nil, nil)
	testMPayRecharge(t, repo, w, true)

	// Two different attempts on one order may both have collected money.
	// Acknowledge both receipts but keep the second one for reconciliation.
	ctx := checkoutUser()
	ch, err := resolveChannel(ctx, h.Data, 0, "mpay")
	if err != nil {
		t.Fatal(err)
	}
	writer := &captureWriter{}
	repo.lifecycle = ordermod.ProvideOrderLifecycle(&ordermod.OrderUsecase{Data: h.Data, Outbox: writer})
	srv := khttp.NewServer()
	RegisterPaymentCallback(srv, repo, h.Data)
	o, _ := seedPendingOrder(t, h.Data, ch.Code, 1000)
	snapshot := pricingJSON(paymentPricing{Base: 1000, Fee: 50, Total: 1050, Method: "wxpay", BaseCurrency: "CNY"})
	paths := []string{}
	ids := []uint64{}
	for i := 1; i <= 2; i++ {
		p := h.Data.Client.Payment.Create().SetOrderID(o.ID).SetChannel(ch.Code).SetChannelID(ch.ID).
			SetDriverSnapshot("mpay").SetAmount(1050).SetFee(50).SetPricingSnapshot(snapshot).
			SetGatewayOrderRef(fmt.Sprintf("ZP%030x", i)).SaveX(ctx)
		ids = append(ids, p.ID)
		paths = append(paths, mpayNotice(p, map[string]string{"trade_no": fmt.Sprintf("P202612170000000001%d", i)}))
	}
	replies := make(chan *httptest.ResponseRecorder, len(paths))
	for _, path := range paths {
		go func() { replies <- mpayHTTP(srv, path) }()
	}
	for range paths {
		if rec := <-replies; rec.Code != 200 || rec.Body.String() != "success" {
			t.Errorf("payment notice %d: %s", rec.Code, rec.Body.String())
		}
	}
	held := 0
	for _, id := range ids {
		p := h.Data.Client.Payment.GetX(ctx, id)
		if p.Status != "success" {
			t.Fatalf("lost receipt %d", id)
		}
		if p.ReviewReason != "" {
			held++
		}
	}
	if held != 1 || h.Data.Client.Order.GetX(ctx, o.ID).Status != order.StatusPaid || len(writer.evts) != 1 {
		t.Fatalf("expected one payment and one review, held=%d events=%d", held, len(writer.evts))
	}

	// Independently verify the 8-decimal snapshot survives database serialization.
	fx, _ := seedPendingOrder(t, h.Data, ch.Code, 1000)
	h.Data.Client.Order.UpdateOne(fx).SetBaseCurrency("USD").SetTotalUnits(1000000).ExecX(ctx)
	price := paymentPricing{Base: 1000, BaseUnits: 1000000, Fee: 50, Total: 1050, Method: "wxpay", BaseCurrency: "USD", Charge: ChargeSnapshot{Units: 7047, Rate: 6.71140943, Currency: "CNY", Precision: 2}}
	foreign := h.Data.Client.Payment.Create().SetOrderID(fx.ID).SetChannel(ch.Code).SetChannelID(ch.ID).
		SetDriverSnapshot("mpay").SetAmount(1050).SetFee(50).SetPricingSnapshot(pricingJSON(price)).
		SetChargedUnits(price.Charge.Units).SetExchangeRate(price.Charge.Rate).SetChargedCurrency("CNY").SetChargedPrecision(2).
		SetGatewayOrderRef(fmt.Sprintf("ZP%030x", 3)).SaveX(ctx)
	path := mpayNotice(foreign, map[string]string{"money": "70.47", "trade_no": "P2026121700000000013"})
	for i := 0; i < 2; i++ {
		go func() { replies <- mpayHTTP(srv, path) }()
	}
	for i := 0; i < 2; i++ {
		if rec := <-replies; rec.Body.String() != "success" {
			t.Errorf("foreign notice %d %s", rec.Code, rec.Body.String())
		}
	}
	paid := h.Data.Client.Payment.GetX(ctx, foreign.ID)
	if paid.Status != "success" || paid.ReviewReason != "" || paid.ChargedAmount != 1050 || h.Data.Client.Order.GetX(ctx, fx.ID).Status != order.StatusPaid {
		t.Fatal("foreign settlement", paid.Status, paid.ReviewReason, paid.ChargedAmount)
	}
}
