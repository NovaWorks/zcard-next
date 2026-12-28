package supplier

import (
	"errors"
	"testing"
)

// The account cards and the admin view must follow the same funds as a debit.
func TestSupplierWalletDisplayMatchesDebit(t *testing.T) {
	ctx := t.Context()
	r, d := newSupplierTestData(t)
	owner := d.Client.User.Create().SetUsername("supplier-display").SaveX(ctx)
	create := func(name string) uint64 {
		a, err := r.CreateApplication(ctx, owner.ID, "zcard", name, "", "", "", name, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.ReviewAccount(ctx, a.ID, true, ""); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	first, other := create("first"), create("other")
	store := NewStoreSupplierService(r, nil, nil)
	admin := NewAdminSupplierService(r, nil)
	check := func(id uint64, want int64) {
		t.Helper()
		a := d.Client.SupplierAccount.GetX(ctx, id)
		card, err := store.accountPB(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		row, err := admin.accountPB(ctx, a, "")
		if err != nil {
			t.Fatal(err)
		}
		if card.BalanceCache != want || row.BalanceCache != want {
			t.Fatalf("account %d: store=%d admin=%d want=%d", id, card.BalanceCache, row.BalanceCache, want)
		}
	}
	if err := r.Recharge(ctx, first, 10000, "credit:first", ""); err != nil {
		t.Fatal(err)
	}
	check(first, 10000)
	check(other, 0)
	if err := r.LedgerEntry(ctx, other, 1, "supply_pay", -100, "debit:other", ""); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("independent account used another balance: %v", err)
	}
	check(first, 10000)
	if err := r.LedgerEntry(ctx, first, 2, "supply_pay", -2500, "debit:first", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.LedgerEntry(ctx, first, 2, "supply_pay", -2500, "debit:first", ""); !errors.Is(err, ErrDuplicateLedger) {
		t.Fatalf("replayed debit: %v", err)
	}
	check(first, 7500)
	check(other, 0)
}
