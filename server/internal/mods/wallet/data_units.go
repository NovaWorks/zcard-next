package wallet

import (
	"context"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/walletaccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"math"
)

// preciseInTx preserves the legacy whole-cent balance and stores its 0..999 remainder.
// The exact ledger is append-only and uses the same order/refund idempotency key.
func (r *WalletRepoImpl) preciseInTx(ctx context.Context, e Entry, debit bool) error {
	if (debit && e.Direction != "out") || (!debit && e.Direction != "in") || e.UserID == 0 || e.Reference == "" || e.AmountUnits <= 0 {
		return fmt.Errorf("wallet.INVALID_AMOUNT")
	}
	c := data.Client(ctx, r.data)
	old, err := c.WalletTransaction.Query().Where(wallettransaction.Reference(e.Reference)).Only(ctx)
	if err == nil {
		if old.UserID != e.UserID || old.Direction != e.Direction || money.ResolveUnits(old.AmountUnits, old.Amount) != e.AmountUnits {
			return fmt.Errorf("wallet.IDEMPOTENCY_CONFLICT")
		}
		return nil
	}
	if !ent.IsNotFound(err) {
		return err
	}
	acc, err := r.ensureAccount(ctx, e.UserID)
	if err != nil {
		return err
	}
	if e.OrderID > 0 {
		o, err := c.Order.Get(ctx, e.OrderID)
		if err != nil {
			return err
		}
		if o.BaseCurrency != "" && o.BaseCurrency != acc.Currency {
			return fmt.Errorf("wallet.CURRENCY_MISMATCH")
		}
	}
	before, err := money.BalanceUnits(acc.Available, acc.AvailableRemainder)
	if err != nil {
		return fmt.Errorf("wallet.INVALID_BALANCE: %w", err)
	}
	if !debit && e.AmountUnits > math.MaxInt64-before {
		return fmt.Errorf("wallet.BALANCE_OVERFLOW")
	}
	after := before + e.AmountUnits
	if debit {
		if before < e.AmountUnits {
			return walletport.ErrInsufficientBalance
		}
		after = before - e.AmountUnits
	}
	if after < 0 {
		return fmt.Errorf("wallet.BALANCE_OVERFLOW")
	}
	whole := after / money.UnitsPerCent
	n, err := c.WalletAccount.Update().Where(walletaccount.ID(acc.ID), walletaccount.VersionEQ(acc.Version)).SetAvailable(whole).SetAvailableRemainder(after % money.UnitsPerCent).SetVersion(acc.Version + 1).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("wallet.CONCURRENT_UPDATE")
	}
	delta := whole - acc.Available
	if debit {
		delta = -delta
	}
	_, err = c.WalletTransaction.Create().SetUserID(e.UserID).SetDirection(e.Direction).SetType(e.Type).SetAmount(delta).SetAmountUnits(e.AmountUnits).SetBalanceBefore(acc.Available).SetBalanceAfter(whole).SetBalanceBeforeUnits(before).SetBalanceAfterUnits(after).SetCurrency(acc.Currency).SetReference(e.Reference).SetOrderID(e.OrderID).SetOperatorID(e.OperatorID).SetRemark(e.Remark).Save(ctx)
	return err
}

func (r *WalletRepoImpl) GetBalanceUnits(ctx context.Context, userID uint64) (available, locked int64, err error) {
	_, _, err = r.GetBalance(ctx, userID)
	if err != nil {
		return 0, 0, err
	}
	acc, err := data.Client(ctx, r.data).WalletAccount.Query().Where(walletaccount.UserID(userID)).Only(ctx)
	if ent.IsNotFound(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	available, err = money.BalanceUnits(acc.Available, acc.AvailableRemainder)
	if err != nil {
		return 0, 0, err
	}
	locked, err = money.BalanceUnits(acc.Locked, 0)
	if err != nil || available > math.MaxInt64-locked {
		return 0, 0, fmt.Errorf("wallet.INVALID_BALANCE")
	}
	return available, locked, nil
}
