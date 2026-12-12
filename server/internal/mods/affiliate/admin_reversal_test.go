package affiliate

import (
	"fmt"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/affiliatecommission"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/auditlog"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func TestAdminCommissionReversal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		available bool
		debit     int64
	}{
		{name: "pending"},
		{name: "available", available: true, debit: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			repo, d := newAffiliateData(t)
			w := wallet.ProvidePortWallet(wallet.NewWalletRepoImpl(d))
			svc := NewAffiliateService(repo, w, fakeSettings{}, nil, nil)
			if err := svc.OnOrderPaid(ctx, paidEnv(11, 8, 7, 0, 0, 1000)); err != nil {
				t.Fatal(err)
			}
			row := d.Client.AffiliateCommission.Query().OnlyX(ctx)
			if tc.available {
				if err := svc.confirmOne(ctx, row.ID); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := reverseCommission(ctx, d, w, row.ID, 9, nil)
			if err != nil || plan.Currency != "CNY" || plan.Amount != 50 || plan.Debit != tc.debit {
				t.Fatalf("unexpected preview %+v: %v", plan, err)
			}
			if d.Client.AuditLog.Query().ExistX(ctx) ||
				d.Client.WalletTransaction.Query().Where(wallettransaction.Type("commission_reversal")).ExistX(ctx) {
				t.Fatal("preview made accounting changes")
			}
			input := &reversalRequest{reversalSnapshot: plan.reversalSnapshot, Reason: "测试推荐订单"}
			out, err := reverseCommission(ctx, d, w, row.ID, 9, input)
			if err != nil || out.Status != "reversed" {
				t.Fatalf("unexpected reversal %+v: %v", out, err)
			}
			if _, err = reverseCommission(ctx, d, w, row.ID, 9, input); kerrors.Reason(err) != "affiliate.REVERSAL_STATE" {
				t.Fatalf("duplicate reversal accepted: %v", err)
			}
			if err = svc.confirmOne(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
			if err = svc.OnOrderRefunded(ctx, refundedEnv(11, 10000)); err != nil {
				t.Fatal(err)
			}
			saved := d.Client.AffiliateCommission.GetX(ctx, row.ID)
			if saved.Status != affiliatecommission.StatusReversed || saved.Amount != 50 || saved.Currency != "CNY" {
				t.Fatalf("historical commission changed: %+v", saved)
			}
			log := d.Client.AuditLog.Query().Where(auditlog.OperatorID(9)).OnlyX(ctx)
			if log.After["reason"] != input.Reason {
				t.Fatalf("reversal reason missing: %+v", log.After)
			}
			if tc.available {
				entry := d.Client.WalletTransaction.Query().Where(wallettransaction.Type("commission_reversal")).OnlyX(ctx)
				if entry.Amount != 50 || entry.Currency != "CNY" || entry.OperatorID != 9 || d.Client.WalletAccount.Query().OnlyX(ctx).Available != 0 {
					t.Fatalf("incorrect reversal ledger: %+v", entry)
				}
			} else if d.Client.WalletTransaction.Query().ExistX(ctx) {
				t.Fatal("pending commission produced a wallet entry")
			}
		})
	}
}

func TestCommissionReversalRefusesUnreconciledMoney(t *testing.T) {
	for _, scenario := range []string{"stale", "balance", "missing_credit", "withdrawal", "partial", "audit_failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			repo, d := newAffiliateData(t)
			wr := wallet.NewWalletRepoImpl(d)
			wr.SetCommissionConsumer(repo)
			w := wallet.ProvidePortWallet(wr)
			svc := NewAffiliateService(repo, w, fakeSettings{}, nil, nil)
			if err := svc.OnOrderPaid(ctx, paidEnv(11, 8, 7, 0, 0, 1000)); err != nil {
				t.Fatal(err)
			}
			row := d.Client.AffiliateCommission.Query().OnlyX(ctx)
			if err := svc.confirmOne(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
			input := &reversalRequest{reversalSnapshot: reversalSnapshot{"available", 50, "CNY"}, Reason: "测试账目"}
			want := "affiliate.REVERSAL_"
			switch scenario {
			case "stale":
				input.Amount--
				want += "CHANGED"
			case "balance":
				if err := wr.DebitInTx(ctx, wallet.Entry{UserID: 7, Amount: 1, Direction: "out", Type: "adjust", Reference: "fixture-debit"}); err != nil {
					t.Fatal(err)
				}
				want += "BALANCE"
			case "missing_credit":
				d.Client.WalletTransaction.Delete().Where(wallettransaction.Reference(refKey(row.ID))).ExecX(ctx)
				want += "CREDIT_MISSING"
			case "withdrawal", "partial":
				wrRow, err := wr.CreateWithdrawal(ctx, 7, 25, 0, map[string]any{})
				if err != nil {
					t.Fatal(err)
				}
				want += "WITHDRAWAL_PENDING"
				if scenario == "partial" {
					if _, err = wr.ReviewWithdrawal(ctx, wrRow.ID, true, "", 9); err != nil {
						t.Fatal(err)
					}
					if _, err = wr.PayWithdrawal(ctx, wrRow.ID, "fixture"); err != nil {
						t.Fatal(err)
					}
					input.Amount = 25
					want = "affiliate.REVERSAL_PARTIAL_WITHDRAWAL"
				}
			case "audit_failure":
				_, err := d.DB.ExecContext(ctx, "CREATE TRIGGER fixture_no_audit BEFORE INSERT ON audit_logs BEGIN SELECT RAISE(ABORT, 'fixture audit unavailable'); END")
				if err != nil {
					t.Fatal(err)
				}
				want = ""
			}
			before := d.Client.WalletAccount.Query().OnlyX(ctx).Available
			_, err := reverseCommission(ctx, d, w, row.ID, 9, input)
			if err == nil || (want != "" && kerrors.Reason(err) != want) {
				t.Fatalf("wanted %s, got %v", want, err)
			}
			if d.Client.AffiliateCommission.GetX(ctx, row.ID).Status != affiliatecommission.StatusAvailable ||
				d.Client.WalletAccount.Query().OnlyX(ctx).Available != before ||
				d.Client.WalletTransaction.Query().Where(wallettransaction.Type("commission_reversal")).ExistX(ctx) {
				t.Fatal("failed reversal changed accounting state")
			}
		})
	}
}

func TestPhysicalRefundAfterAdminCommissionReversal(t *testing.T) {
	ctx := t.Context()
	repo, d := newAffiliateData(t)
	w := wallet.ProvidePortWallet(wallet.NewWalletRepoImpl(d))
	svc := NewAffiliateService(repo, w, fakeSettings{}, nil, nil)
	order := d.Client.Order.Create().SetOrderNo("PHYSICAL-MANUAL-REVERSAL").SetStatus("paid").SetCommerceVersion(1).SetTotalAmount(1000).SaveX(ctx)
	item := d.Client.OrderItem.Create().SetOrderID(order.ID).SetProductID(1).SetQuantity(1).SetUnitPrice(1000).SetAmount(1000).SetPaidAmount(1000).SetGoodsType("physical").SetFulfillmentType("shipping").SaveX(ctx)
	if err := svc.OnOrderPaid(ctx, paidEnv(order.ID, 8, 7, 0, 0, 1000)); err != nil {
		t.Fatal(err)
	}
	row := d.Client.AffiliateCommission.Query().OnlyX(ctx)
	if err := svc.confirmOne(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	input := &reversalRequest{reversalSnapshot: reversalSnapshot{"available", 50, "CNY"}, Reason: "独立冲正"}
	if _, err := reverseCommission(ctx, d, w, row.ID, 9, input); err != nil {
		t.Fatal(err)
	}
	d.Client.OrderItem.UpdateOneID(item.ID).SetRefundedAmount(1000).ExecX(ctx)
	d.Client.RefundOrder.Create().SetOrderID(order.ID).SetAmount(1000).SetChannel("wallet").SetStatus("succeeded").SaveX(ctx)
	event := events.Envelope{Payload: []byte(fmt.Sprintf(`{"order_id":%d,"commerce_version":1}`, order.ID))}
	if err := svc.OnOrderRefunded(ctx, event); err != nil {
		t.Fatal(err)
	}
	if d.Client.AffiliateCommission.Query().CountX(ctx) != 1 ||
		d.Client.WalletTransaction.Query().Where(wallettransaction.Type("commission_reversal")).CountX(ctx) != 1 {
		t.Fatal("later refund reversed the same commission twice")
	}
}
