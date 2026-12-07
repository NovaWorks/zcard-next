package payment

import (
	"context"
	"fmt"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/paymentchannel"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"google.golang.org/protobuf/proto"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/google/uuid"
)

func seedSocialBatchRefund(t *testing.T, guest bool) (*data.Data, *PaymentRepoImpl, []*ent.SocialTask) {
	t.Helper()
	d, r, _, _, _, _ := newCallbackEnv(t)
	r.outbox = data.NewOutboxWriter(d)
	ctx := context.Background()
	uid := uint64(1)
	if guest {
		uid = 0
	}
	o := d.Client.Order.Create().SetOrderNo("social-batch-refund").SetUserID(uid).SetStatus("paid").SetBaseCurrency("CNY").SetTotalAmount(1500).SaveX(ctx)
	d.Client.Payment.Create().SetOrderID(o.ID).SetChannel("epay").SetAmount(1530).SetFee(30).SetStatus("success").SaveX(ctx)
	rows := []*ent.SocialTask{}
	for i, amount := range []int64{999, 501} {
		item := d.Client.OrderItem.Create().SetOrderID(o.ID).SetProductID(1).SetQuantity(1).SetUnitPrice(amount).SetAmount(amount).SetPaidAmount(amount).SetCost(100).SetDeliveryKind("social_service").SetFulfillmentType("upstream").SetFulfillmentStatus("pending").SaveX(ctx)
		task := d.Client.SocialTask.Create().SetID(uuid.NewString()).SetRole("retail").SetOrderID(o.ID).SetOrderItemID(item.ID).SetUserID(uid).SetProductID(1).SetConnectionID(1).SetQuoteID(uuid.NewString()).SetSchemaRevision("fixture").SetRequestNo(uuid.NewString()).SetRequestHash("fixture").SetUpstreamProductID("1").SetUpstreamOrderID(fmt.Sprint(i)).SetChargedAmount(100).SetRetailPaidAmount(amount).SetState("canceled").SetSettlementState("refunded").SetRefundedAmount(100).SetRefundReference(fmt.Sprint("refund-", i)).SaveX(ctx)
		rows = append(rows, task)
	}
	return d, r, rows
}

func TestSocialBatchRefundIsPerLinkAndNeverCreditsTwice(t *testing.T) {
	d, r, rows := seedSocialBatchRefund(t, false)
	ctx := context.Background()
	d.Client.SocialTask.UpdateOneID(rows[0].ID).SetRefundedAmount(50).SetSettlementState("partially_refunded").ExecX(ctx)
	for i := 0; i < 2; i++ {
		if _, e := r.RefundSocial(ctx, rows[0].ID); e != nil {
			t.Fatal(e)
		}
	}
	if got := d.Client.WalletAccount.Query().OnlyX(ctx).Available; got != 499 {
		t.Fatal("partial per-link amount", got)
	}
	if _, e := r.RefundSocial(ctx, rows[1].ID); e != nil {
		t.Fatal(e)
	}
	if got := d.Client.WalletAccount.Query().OnlyX(ctx).Available; got != 1000 {
		t.Fatal("second link amount", got)
	}
	d.Client.SocialTask.UpdateOneID(rows[0].ID).SetRefundedAmount(100).SetSettlementState("refunded").ExecX(ctx)
	for i := 0; i < 2; i++ {
		if _, e := r.RefundSocial(ctx, rows[0].ID); e != nil {
			t.Fatal(e)
		}
	}
	if got := d.Client.WalletAccount.Query().OnlyX(ctx).Available; got != 1500 {
		t.Fatal("full batch amount", got)
	}
	if d.Client.WalletTransaction.Query().CountX(ctx) != 3 || d.Client.RefundOrder.Query().CountX(ctx) != 3 {
		t.Fatal("duplicate refund receipts")
	}
	if d.Client.Order.Query().OnlyX(ctx).Status != "refunded" {
		t.Fatal("batch not fully refunded")
	}
	for _, row := range rows {
		it := d.Client.OrderItem.GetX(ctx, row.OrderItemID)
		task := d.Client.SocialTask.GetX(ctx, row.ID)
		if it.RefundedAmount != row.RetailPaidAmount || task.RetailRefundedAmount != row.RetailPaidAmount {
			t.Fatal("per-link checkpoints", it, task)
		}
	}
}

func TestSocialGuestRefundQueuesReviewWithoutInventingWalletCredit(t *testing.T) {
	d, r, rows := seedSocialBatchRefund(t, true)
	ctx := context.Background()
	first, e := r.RefundSocial(ctx, rows[0].ID)
	if e != nil || first == 0 {
		t.Fatal(first, e)
	}
	second, e := r.RefundSocial(ctx, rows[0].ID)
	if e != nil || first != second {
		t.Fatal("guest refund replay", second, e)
	}
	if d.Client.RefundOrder.Query().CountX(ctx) != 1 || d.Client.WalletTransaction.Query().CountX(ctx) != 0 {
		t.Fatal("duplicate/premature guest credit")
	}
	receipt := d.Client.RefundOrder.Query().OnlyX(ctx)
	task := d.Client.SocialTask.GetX(ctx, rows[0].ID)
	if receipt.Status != "created" || receipt.Channel != "gateway" || receipt.Amount != 999 || task.RetailRefundedAmount != 0 || task.Phase != "review" || task.RetailRefundState != "pending" {
		t.Fatal("guest refund must await real channel receipt", receipt, task)
	}
}

// Exercise the real storefront quote/create service; the guest must reach an
// online provider rather than merely being able to create a retail order.
func TestSocialGuestOnlinePaymentUsesOrderCredentialAndConfirmedFee(t *testing.T) {
	d, r, _, _, _, _ := newCallbackEnv(t)
	ctx := context.Background()
	no := "social-online-guest"
	token, e := orderaccess.NewToken()
	if e != nil {
		t.Fatal(e)
	}
	o := d.Client.Order.Create().SetOrderNo(no).SetUserID(0).SetStatus("pending_payment").SetBaseCurrency("CNY").SetTotalAmount(1500).SetExpiredAt(time.Now().Add(5 * time.Minute)).SetOrderAccessTokenHash(orderaccess.TokenHash(0, no, token)).SaveX(ctx)
	for _, amount := range []int64{500, 1000} {
		d.Client.OrderItem.Create().SetOrderID(o.ID).SetProductID(1).SetQuantity(1).SetUnitPrice(amount).SetAmount(amount).SetPaidAmount(amount).SetDeliveryKind("social_service").SetFulfillmentType("upstream").SaveX(ctx)
	}
	ch := d.Client.PaymentChannel.Query().Where(paymentchannel.Code("epay")).OnlyX(ctx)
	d.Client.PaymentChannel.UpdateOneID(ch.ID).SetFee(30).SetFeeType(paymentchannel.FeeTypeFixed).SetFeeBearer(paymentchannel.FeeBearerUser).ExecX(ctx)
	svc := NewStorePaymentService(r, d)
	qr := &storefrontv1.PaymentQuoteRequest{OrderNo: no, Channel: "epay", OrderAccessToken: token}
	noProof := proto.Clone(qr).(*storefrontv1.PaymentQuoteRequest)
	noProof.OrderAccessToken = ""
	if _, e = svc.QuotePayment(ctx, noProof); e == nil {
		t.Fatal("guest payment quote missing credential")
	}
	quote, e := svc.QuotePayment(ctx, qr)
	if e != nil || quote.GetBaseCents() != 1500 || quote.GetTotalCents() != 1530 || quote.GetFeeCents() != 30 {
		t.Fatal("online quote", quote, e)
	}
	req := &storefrontv1.CreatePaymentRequest{OrderNo: no, Channel: "epay", QuoteKey: quote.QuoteKey, OrderAccessToken: token}
	wrong := proto.Clone(req).(*storefrontv1.CreatePaymentRequest)
	wrong.OrderAccessToken = "wrong"
	if _, e = svc.CreatePayment(ctx, wrong); e == nil {
		t.Fatal("guest payment accepted a foreign credential")
	}
	created, e := svc.CreatePayment(ctx, req)
	if e != nil || created.GetPaymentId() == 0 || created.GetType() == "success" {
		t.Fatal("online payment initiation", created, e)
	}
	again, e := svc.CreatePayment(ctx, req)
	if e != nil || again.PaymentId != created.PaymentId || d.Client.Payment.Query().CountX(ctx) != 1 {
		t.Fatal("duplicate payment attempt", again, e)
	}
	pay := d.Client.Payment.Query().OnlyX(ctx)
	if pay.Amount != 1530 || pay.Fee != 30 || pay.Status != "pending" || pay.OrderID != o.ID {
		t.Fatal("wrong online payment principal/fee", pay)
	}
	if _, e = svc.QuotePayment(ctx, &storefrontv1.PaymentQuoteRequest{OrderNo: no, Channel: "wallet", OrderAccessToken: token}); e == nil {
		t.Fatal("guest wallet quote accepted")
	}
	if _, e = r.CreatePayment(ctx, o.ID, "wallet", 1500, ""); e == nil {
		t.Fatal("guest wallet payment accepted")
	}
	if d.Client.WalletTransaction.Query().CountX(ctx) != 0 {
		t.Fatal("guest created a wallet debit")
	}
}

func TestFiveDecimalSocialRefundsPreservePerLinkRemainders(t *testing.T) {
	d, r, rows := seedSocialBatchRefund(t, false)
	ctx := context.Background()
	o := d.Client.Order.Query().OnlyX(ctx)
	d.Client.Order.UpdateOneID(o.ID).SetTotalAmount(5).SetTotalUnits(4970).ExecX(ctx)
	p := d.Client.Payment.Query().OnlyX(ctx)
	d.Client.Payment.UpdateOneID(p.ID).SetAmount(5).SetAmountUnits(4970).SetFee(0).ExecX(ctx)
	for i, u := range []int64{3960, 1010} {
		row := rows[i]
		d.Client.OrderItem.UpdateOneID(row.OrderItemID).SetAmount((u + 999) / 1000).SetAmountUnits(u).SetPaidAmount((u + 999) / 1000).SetPaidUnits(u).ExecX(ctx)
		d.Client.SocialTask.UpdateOneID(row.ID).SetRetailPaidAmount((u + 999) / 1000).SetRetailPaidUnits(u).SetChargedAmount(4).SetChargedUnits(3600).SetRefundedAmount(4).SetRefundedUnits(3600).ExecX(ctx)
	}
	d.Client.SocialTask.UpdateOneID(rows[0].ID).SetRefundedAmount(2).SetRefundedUnits(1800).SetSettlementState("partially_refunded").ExecX(ctx)
	for i := 0; i < 2; i++ {
		if _, e := r.RefundSocial(ctx, rows[0].ID); e != nil {
			t.Fatal(e)
		}
	}
	account := d.Client.WalletAccount.Query().OnlyX(ctx)
	if account.Available*1000+account.AvailableRemainder != 1980 {
		t.Fatal("partial refund", account)
	}
	if _, e := r.RefundSocial(ctx, rows[1].ID); e != nil {
		t.Fatal(e)
	}
	d.Client.SocialTask.UpdateOneID(rows[0].ID).SetRefundedAmount(4).SetRefundedUnits(3600).SetSettlementState("refunded").ExecX(ctx)
	for i := 0; i < 2; i++ {
		if _, e := r.RefundSocial(ctx, rows[0].ID); e != nil {
			t.Fatal(e)
		}
	}
	account = d.Client.WalletAccount.Query().OnlyX(ctx)
	if account.Available*1000+account.AvailableRemainder != 4970 || d.Client.RefundOrder.Query().CountX(ctx) != 3 || d.Client.Order.GetX(ctx, o.ID).Status != "refunded" {
		t.Fatal("full precise refund", account)
	}
}
