package supply

import (
	"context"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory"
	ordermod "github.com/NovaWorks/zcard-next/server/internal/mods/order"
	paymentmod "github.com/NovaWorks/zcard-next/server/internal/mods/payment"
	"github.com/NovaWorks/zcard-next/server/internal/mods/procurement"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestFiveDecimalQuoteActualWalletPaymentAndPurchase(t *testing.T) {
	n, d, provider, ctx, p := nativeSocialEnv(t)
	d.Client.User.Create().SetID(7).SetUsername("precision-buyer").SaveX(ctx)
	n.conn = d.Client.SupplyConnection.UpdateOneID(n.conn.ID).SetDriver("zcard").SetExchangeRate(1).SetPriceMarkupPercent(10).SetPriceMarkupAmount(0).SaveX(ctx)
	provider.schema.Billing.Rate = "0.36"
	gateway := &precisionJourneyGateway{Gateway: n.g, native: n}
	cipher, e := inventory.NewCardCipher(make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	gen, e := id.NewGenerator(1)
	if e != nil {
		t.Fatal(e)
	}
	uc := &ordermod.OrderUsecase{Data: d, Gen: gen, AccessCipher: cipher, StockGate: gateway}
	store := ordermod.NewStoreSocialProductService(uc, nil)
	schema, e := n.SocialSchema(ctx, "1")
	if e != nil {
		t.Fatal(e)
	}
	var q *storefrontv1.SocialRetailQuoteReply
	for quantity, want := range map[string]string{"100": "0.03960", "101": "0.04000"} {
		q, e = store.Quote(ctx, &storefrontv1.SocialRetailQuoteRequest{ProductId: p.ID, SchemaRevision: schema.Revision, SettlementPrecision: 5, Parameters: map[string]string{"link": "https://example.test/post", "quantity": quantity}})
		if e != nil || q.GetPayableAmount() != want || q.GetAmountCents() != 4 {
			t.Fatal("precise quote", quantity, q, e)
		}
		if quantity == "101" {
			continue
		}
		req := &storefrontv1.SocialRetailBuyRequest{ProductId: p.ID, QuoteId: q.QuoteId, RequestId: uuid.NewString()}
		bought, e := store.Buy(ctx, req)
		if e != nil || bought.GetTotalAmount() != "0.03960" {
			t.Fatal("precise order", bought, e)
		}
		again, e := store.Buy(ctx, req)
		if e != nil || again.OrderNo != bought.OrderNo || again.TotalAmount != bought.TotalAmount {
			t.Fatal("order replay", again, e)
		}
		o := d.Client.Order.Query().Where(order.OrderNo(bought.OrderNo)).OnlyX(ctx)
		if o.TotalUnits != 3960 || o.TotalAmount != 4 {
			t.Fatal("order snapshot", o)
		}
		wr := wallet.NewWalletRepoImpl(d)
		if e = wr.CreditInTx(ctx, wallet.Entry{UserID: 7, Direction: "in", Type: "adjust", AmountUnits: 3960, Reference: "seed-exact"}); e != nil {
			t.Fatal(e)
		}
		d.Client.PaymentChannel.Create().SetCode("precise-wallet").SetName("余额").SetDriver("wallet").SetConfig([]byte("{}")).SetEnabled(true).SaveX(ctx)
		d.Client.PaymentChannel.Create().SetCode("precise-external").SetName("在线").SetDriver("epay").SetConfig([]byte("{}")).SetEnabled(true).SaveX(ctx)
		box, _ := crypto.NewBox(make([]byte, 32))
		pr := paymentmod.NewPaymentRepoImpl(d, box, paymentmod.NewRegistry(), ordermod.ProvideOrderLifecycle(uc), wallet.ProvidePortWallet(wr), wallet.ProvidePortPoints(wr), nil, nil, nil, nil)
		if _, e = pr.CreatePayment(ctx, o.ID, "precise-external", 4, "external"); e == nil {
			t.Fatal("fractional online charge accepted")
		}
		pay, e := pr.CreatePayment(ctx, o.ID, "precise-wallet", 4, "wallet")
		if e != nil || pay.AmountUnits != 3960 {
			t.Fatal(pay, e)
		}
		for i := 0; i < 2; i++ {
			if e = pr.HandleCallback(ctx, pay.ID, paymentmod.CallbackFact{Channel: "precise-wallet", ChannelOrderNo: "precise-wallet-receipt", OrderNo: o.OrderNo, Amount: 4, Currency: "CNY", Success: true}); e != nil {
				t.Fatal(e)
			}
		}
		balance, _, e := wr.GetBalanceUnits(ctx, 7)
		if e != nil || balance != 0 {
			t.Fatal("actual wallet charge/replay", balance, e)
		}
		if replay, err := wr.RebuildBalanceUnits(ctx, 7); err != nil || replay != balance {
			t.Fatal("ledger reconciliation", replay, err)
		}
		if d.Client.SocialTask.Query().CountX(ctx) != 1 {
			t.Fatal("missing paid task")
		}
		worker := procurement.NewProcureService(procurement.NewProcureRepo(d), gateway, nil, cipher, nil, nil, nil, nil, nil)
		worker.RunSocial(ctx)
		task := d.Client.SocialTask.Query().OnlyX(ctx)
		if task.ChargedUnits != 3600 || task.RetailPaidUnits != 3960 || provider.purchases != 1 {
			t.Fatal("purchase precision", task, provider.purchases)
		}
		// A provider rejection must restore exactly the original retail payment.
		d.Client.SocialTask.UpdateOneID(task.ID).SetState("rejected").SetChargedUnits(0).SetChargedAmount(0).SetSettlementState("refunded").SetRefundReference("rejected:" + task.UpstreamOrderID).SetPhase("refund").SetLeaseUntil(0).SetNextRunAt(time.Now().Unix()).ExecX(context.Background())
		for i := 0; i < 2; i++ {
			if _, e = pr.RefundSocial(ctx, task.ID); e != nil {
				t.Fatal("exact refund", e)
			}
		}
		balance, _, e = wr.GetBalanceUnits(ctx, 7)
		if e != nil || balance != 3960 {
			t.Fatal("exact refund balance", balance, e)
		}
	}
}

type precisionJourneyGateway struct {
	*Gateway
	native *nativeSocialClient
}

func (g *precisionJourneyGateway) OpenSocial(context.Context, uint64) (supplyport.SocialClient, error) {
	return g.native, nil
}
