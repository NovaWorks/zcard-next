package wallet

import (
	"context"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"sync"
	"testing"
	"time"
)

func TestFiveDecimalWalletDebitRefundAndLegacyBalance(t *testing.T) {
	exerciseFiveDecimalWallet(t, newTestData(t))
}

func exerciseFiveDecimalWallet(t *testing.T, d *data.Data) {
	t.Helper()
	r := NewWalletRepoImpl(d)
	ctx := context.Background()
	if e := r.CreditInTx(ctx, Entry{UserID: 1, Direction: "in", Type: "recharge", Amount: 100, Reference: "old-cent-seed"}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e := r.DebitInTx(ctx, Entry{UserID: 1, Direction: "out", Type: "order_pay", AmountUnits: 3960, Reference: "precise-order-1"}); e != nil {
			t.Fatal(e)
		}
	}
	a, _, e := r.GetBalanceUnits(ctx, 1)
	if e != nil || a != 96040 {
		t.Fatal(a, e)
	}
	row := d.Client.WalletTransaction.Query().Where(wallettransaction.Reference("precise-order-1")).OnlyX(ctx)
	if row.AmountUnits != 3960 || row.BalanceBeforeUnits != 100000 || row.BalanceAfterUnits != 96040 {
		t.Fatal("exact ledger", row)
	}
	if e = r.DebitInTx(ctx, Entry{UserID: 1, Direction: "out", Type: "order_pay", Amount: 1, Reference: "old-cent-order"}); e != nil {
		t.Fatal(e)
	}
	a, _, _ = r.GetBalanceUnits(ctx, 1)
	if a != 95040 {
		t.Fatal("legacy debit lost remainder", a)
	}
	for i := 0; i < 2; i++ {
		if e = r.CreditInTx(ctx, Entry{UserID: 1, Direction: "in", Type: "refund", AmountUnits: 3960, Reference: "precise-refund-1"}); e != nil {
			t.Fatal(e)
		}
	}
	a, _, _ = r.GetBalanceUnits(ctx, 1)
	if a != 99000 {
		t.Fatal("refund/idempotency", a)
	}
	if e = r.DebitInTx(ctx, Entry{UserID: 1, Direction: "out", Type: "order_pay", AmountUnits: 99001, Reference: "insufficient"}); e == nil {
		t.Fatal("overspent fractional balance")
	}
	if e = r.DebitInTx(ctx, Entry{UserID: 1, Direction: "out", Type: "order_pay", AmountUnits: 3959, Reference: "precise-order-1"}); e == nil {
		t.Fatal("changed idempotent debit")
	}
}

func TestFiveDecimalConcurrentWalletReplay(t *testing.T) {
	exerciseConcurrentPreciseWallet(t, newTestData(t))
}
func exerciseConcurrentPreciseWallet(t *testing.T, d *data.Data) {
	r := NewWalletRepoImpl(d)
	ctx := context.Background()
	if err := r.CreditInTx(ctx, Entry{UserID: 1, Direction: "in", Type: "recharge", Amount: 100, Reference: "concurrent-seed"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			entry := Entry{UserID: 1, Direction: "out", Type: "order_pay", AmountUnits: 3960, Reference: fmt.Sprint("concurrent-", i)}
			for replay := 0; replay < 2; replay++ {
				var err error
				for attempt := 0; attempt < 100; attempt++ {
					err = r.DebitInTx(ctx, entry)
					if err == nil {
						break
					}
					time.Sleep(3 * time.Millisecond)
				}
				if err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	wg.Wait()
	available, _, err := r.GetBalanceUnits(ctx, 1)
	if err != nil || available != 52480 {
		t.Fatal(available, err)
	}
	if replay, err := r.RebuildBalanceUnits(ctx, 1); err != nil || replay != available {
		t.Fatal("concurrent ledger replay", replay, err)
	}
}

func TestFiveDecimalBalanceIsNotLimitedBySinglePaymentCap(t *testing.T) {
	r := NewWalletRepoImpl(newTestData(t))
	ctx := context.Background()
	if err := r.CreditInTx(ctx, Entry{UserID: 1, Direction: "in", Type: "recharge", Amount: money.MaxCents + 1, Reference: "large-legacy"}); err != nil {
		t.Fatal(err)
	}
	if err := r.DebitInTx(ctx, Entry{UserID: 1, Direction: "out", Type: "order_pay", AmountUnits: 1, Reference: "small-precise"}); err != nil {
		t.Fatal(err)
	}
	a, _, err := r.GetBalanceUnits(ctx, 1)
	if err != nil || a != (money.MaxCents+1)*1000-1 {
		t.Fatal(a, err)
	}
}
