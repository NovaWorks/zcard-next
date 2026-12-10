package wallet

import (
	"context"
	"fmt"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/walletaccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/google/uuid"
)

type USDMigration struct {
	Batch    string `json:"batch"`
	UserID   uint64 `json:"user_id,string"`
	CNYUnits int64  `json:"cny_units,string"`
	Rate     string `json:"usd_per_cny"`
	Source   string `json:"rate_source"`
	Preview  *bool  `json:"preview"`
}

type USDMigrationResult struct {
	CNYUnits       int64  `json:"cny_units,string"`
	USDUnits       int64  `json:"usd_units,string"`
	FrozenCents    int64  `json:"frozen_cents,string"`
	Rounding       string `json:"rounding_units"`
	AlreadyApplied bool   `json:"already_applied"`
}

func (r *WalletRepoImpl) MigrateUSD(ctx context.Context, input USDMigration, actor uint64) (out USDMigrationResult, err error) {
	batch, e := uuid.Parse(input.Batch)
	input.Source = strings.TrimSpace(input.Source)
	if e != nil || input.UserID == 0 || input.Source == "" || len(input.Source) > 120 || actor == 0 {
		return out, kerrors.BadRequest("wallet.USD_MIGRATION_INVALID", "请填写迁移批次、账户与汇率来源")
	}
	ref := fmt.Sprintf("wallet_usd:%s:%d", batch, input.UserID)
	out.USDUnits, out.Rounding, e = money.USDOpeningUnits(input.CNYUnits, input.Rate)
	if e != nil {
		return out, kerrors.BadRequest("wallet.USD_MIGRATION_INVALID", e.Error())
	}
	out.CNYUnits = input.CNYUnits
	remark := "CNY→USD " + input.Rate + " " + input.Source
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		client := data.Client(ctx, r.data)
		base, err := data.BaseCurrency(ctx, r.data)
		if err != nil {
			return err
		}
		if !money.SupplySettlementCurrency(base) {
			return kerrors.Conflict("wallet.USD_MIGRATION_CURRENCY", "此站点币种暂不支持人民币到美元迁移")
		}
		q := client.WalletAccount.Query().Where(walletaccount.UserID(input.UserID), walletaccount.Currency("CNY"))
		if r.data.Dialect != db.SQLite {
			q.ForUpdate()
		}
		row, err := q.Only(ctx)
		if err != nil {
			return err
		}
		out.FrozenCents = row.Locked
		old, err := client.WalletTransaction.Query().Where(wallettransaction.Reference(ref + ":out")).Only(ctx)
		if err == nil {
			moved, creditErr := client.WalletTransaction.Query().Where(wallettransaction.Reference(ref + ":in")).Only(ctx)
			if creditErr != nil {
				return creditErr
			}
			if old.UserID != input.UserID || moved.UserID != input.UserID || old.Currency != "CNY" || moved.Currency != "USD" || old.AmountUnits != input.CNYUnits || moved.AmountUnits != out.USDUnits || old.Remark != remark {
				return kerrors.Conflict("wallet.USD_MIGRATION_CONFLICT", "同一批次的金额或汇率条件不一致")
			}
			out.AlreadyApplied = true
			return nil
		}
		if !ent.IsNotFound(err) {
			return err
		}
		available, err := money.BalanceUnits(row.Available, row.AvailableRemainder)
		if err != nil {
			return err
		}
		if available != input.CNYUnits {
			return kerrors.Conflict("wallet.USD_MIGRATION_BALANCE_CHANGED", fmt.Sprintf("当前可迁金额为 %d 个精确单位，请重新核对", available))
		}
		if input.Preview == nil || *input.Preview {
			return nil
		}
		source := Entry{UserID: input.UserID, Currency: "CNY", Direction: "out", Type: "usd_migration_out", AmountUnits: input.CNYUnits, Reference: ref + ":out", Remark: remark, OperatorID: actor}
		target := Entry{UserID: input.UserID, Currency: "USD", Direction: "in", Type: "usd_migration_in", AmountUnits: out.USDUnits, Reference: ref + ":in", Remark: remark, OperatorID: actor}
		if err = r.DebitInTx(ctx, source); err != nil {
			return err
		}
		if err = r.CreditInTx(ctx, target); err != nil {
			return err
		}
		return client.AuditLog.Create().SetOperatorType("admin").SetOperatorID(actor).
			SetPermissionPoint("settings:currency_write").SetAction("POST").SetRoute("/api/v1/admin/currencies/usd-wallet-migration").
			SetAfter(map[string]any{"batch": batch.String(), "user_id": input.UserID, "cny_units": input.CNYUnits, "usd_units": out.USDUnits, "usd_per_cny": input.Rate, "rate_source": input.Source, "rounding_units": out.Rounding}).Exec(ctx)
	})
	return
}
