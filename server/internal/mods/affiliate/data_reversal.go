package affiliate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/affiliatecommission"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/walletaccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/withdrawal"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func reverseCommission(ctx context.Context, d *data.Data, wallet walletport.Wallet, id, actor uint64, input *reversalRequest) (out reversalPlan, err error) {
	if input != nil {
		input.Reason = strings.TrimSpace(input.Reason)
		if input.Reason == "" || utf8.RuneCountInString(input.Reason) > 160 {
			return out, kerrors.BadRequest("affiliate.REVERSAL_REASON", "请填写冲正原因，最多 160 字")
		}
	}
	// Serializes with commission confirmation, refunds, payouts and currency cutover.
	transaction := data.Tx
	if input != nil {
		transaction = data.CurrencyTx
	}
	err = transaction(ctx, d, func(ctx context.Context) error {
		client := data.Client(ctx, d)
		row, err := client.AffiliateCommission.Get(ctx, id)
		if ent.IsNotFound(err) {
			return kerrors.NotFound("affiliate.COMMISSION_NOT_FOUND", "佣金记录不存在")
		}
		if err != nil {
			return err
		}
		if row.Tier < 1 || row.Tier > 3 || row.Amount <= 0 || !money.ValidCents(row.Amount) ||
			(row.Status != affiliatecommission.StatusPendingConfirm && row.Status != affiliatecommission.StatusAvailable) {
			return kerrors.Conflict("affiliate.REVERSAL_STATE", "仅待确认或可提现的正数佣金可冲正，请刷新核对状态")
		}
		currency := row.Currency
		if currency == "" {
			currency, err = data.BaseCurrency(ctx, d)
			if err != nil {
				return err
			}
		}
		out = reversalPlan{
			reversalSnapshot: reversalSnapshot{Status: string(row.Status), Amount: row.Amount, Currency: currency},
			OrderID:          row.OrderID, ReferrerID: row.ReferrerID,
		}
		if input != nil && input.reversalSnapshot != out.reversalSnapshot {
			return kerrors.Conflict("affiliate.REVERSAL_CHANGED", "佣金状态、金额或币种已变化，请重新预览")
		}
		payout, err := client.Withdrawal.Query().Where(withdrawal.UserID(row.ReferrerID),
			withdrawal.CurrencyIn("", currency), withdrawal.StatusIn(withdrawal.StatusPending, withdrawal.StatusApproved)).Exist(ctx)
		if err != nil {
			return err
		}
		if payout {
			return kerrors.Conflict("affiliate.REVERSAL_WITHDRAWAL_PENDING", "该会员有待处理的原币提现单，请先核对提现审核")
		}
		partial, err := client.AffiliateCommission.Query().Where(
			affiliatecommission.OrderID(row.OrderID+commissionWithdrawalOffset), affiliatecommission.Tier(row.Tier)).Exist(ctx)
		if err != nil {
			return err
		}
		if partial {
			return kerrors.Conflict("affiliate.REVERSAL_PARTIAL_WITHDRAWAL", "该佣金已有部分提现，请按原币人工核对")
		}
		if row.Status == affiliatecommission.StatusAvailable {
			out.Debit = row.Amount
			if err = checkCommissionDebit(ctx, client, row, currency); err != nil {
				return err
			}
		}
		if input == nil {
			return nil
		}

		order, err := client.Order.Get(ctx, row.OrderID)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if order != nil && order.CommerceVersion == 1 {
			order, err = data.LockFinancialOrder(ctx, d, order.ID)
			if err != nil {
				return err
			}
			// A later physical refund may still proceed, but this tier has
			// already been fully reversed independently of the customer refund.
			key := physicalCommissionKey(row.Tier)
			initial := data.Prorate(row.BaseAmount, int64(row.Rate), 10000)
			order.Extra[key] = max(initial, data.SnapshotInt(order.Extra[key]))
			if err = client.Order.UpdateOneID(order.ID).SetExtra(order.Extra).Exec(ctx); err != nil {
				return err
			}
		}
		if out.Debit > 0 {
			err = wallet.DebitInTx(ctx, walletport.Entry{
				UserID: row.ReferrerID, Currency: currency, Amount: centsOf(out.Debit), Direction: "out",
				Type: "commission_reversal", Reference: refKey(id) + ":admin-reversal", Remark: "佣金冲正 " + input.Reason, Operator: actor,
			})
			if errors.Is(err, walletport.ErrInsufficientBalance) {
				return commissionBalanceError()
			}
			if err != nil {
				return err
			}
		}
		n, err := client.AffiliateCommission.Update().Where(affiliatecommission.ID(id),
			affiliatecommission.StatusEQ(row.Status), affiliatecommission.Amount(row.Amount)).
			SetStatus(affiliatecommission.StatusReversed).SetCurrency(currency).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return kerrors.Conflict("affiliate.REVERSAL_CHANGED", "佣金记录已变化，请重新预览")
		}
		out.Status = string(affiliatecommission.StatusReversed)
		return client.AuditLog.Create().SetOperatorType("admin").SetOperatorID(actor).SetPermissionPoint("wallet:adjust").
			SetAction("POST").SetRoute(fmt.Sprintf("/api/v1/admin/affiliate/commissions/%d/reversal", id)).
			SetBefore(map[string]any{"status": string(row.Status), "amount_cents": row.Amount, "currency": currency}).
			SetAfter(map[string]any{"operation": "commission_reversal", "status": out.Status, "commission_id": id, "order_id": row.OrderID, "referrer_id": row.ReferrerID,
				"amount_cents": row.Amount, "currency": currency, "debit_cents": out.Debit, "reason": input.Reason}).Exec(ctx)
	})
	return
}

func checkCommissionDebit(ctx context.Context, client *ent.Client, row *ent.AffiliateCommission, currency string) error {
	credited, err := client.WalletTransaction.Query().Where(wallettransaction.Reference(refKey(row.ID)),
		wallettransaction.UserID(row.ReferrerID), wallettransaction.Currency(currency),
		wallettransaction.Type("commission"), wallettransaction.Direction("in"), wallettransaction.AmountGTE(row.Amount)).Exist(ctx)
	if err != nil {
		return err
	}
	if !credited {
		return kerrors.Conflict("affiliate.REVERSAL_CREDIT_MISSING", "找不到匹配的原币佣金入账流水，请先核对历史账目")
	}
	account, err := client.WalletAccount.Query().Where(walletaccount.UserID(row.ReferrerID), walletaccount.Currency(currency)).Only(ctx)
	if ent.IsNotFound(err) {
		return commissionBalanceError()
	}
	if err != nil {
		return err
	}
	if account.Available < row.Amount {
		return commissionBalanceError()
	}
	return nil
}

func commissionBalanceError() error {
	return kerrors.Conflict("affiliate.REVERSAL_BALANCE", "会员原币钱包可用余额不足，请先核对资金去向")
}
