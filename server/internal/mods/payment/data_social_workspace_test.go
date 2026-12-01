package payment

import (
	"context"
	"fmt"
	"testing"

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
