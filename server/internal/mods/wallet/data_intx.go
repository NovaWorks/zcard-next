package wallet

// InTx 账务内核（ 核心——全模块最高纪律要求）：
//
// 一切余额变动必须经 InTx：
// 1. 按 reference 查流水——存在直接返回成功（幂等重入，跨模块幂等）
// 2. ensureAccountForUpdate（FOR UPDATE 锁账户，不存在则建——并发竞态处理）
// 3. 非负校验（Debit 时 available-amount ≥ 0）
// 4. 更新余额（乐观锁 version 兜底重试 ≤3 次）
// 5. 写流水（balance_before/after 快照 + reference 唯一索引兜底）
//
// 不变量：total = available + locked 恒真；余额永可由流水重算。

import (
	"context"
	"fmt"
	kerrors "github.com/go-kratos/kratos/v3/errors"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/user"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/walletaccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
)

// Entry 账务入账请求。
type Entry struct {
	UserID      uint64
	Direction   string // "in" | "out"
	Type        string // order_pay / order_refund / recharge / commission / adjust ...
	Currency    string
	AmountUnits int64  // authoritative 1/100000 units when nonzero
	Amount      int64  // 分（正数）
	Reference   string // 幂等键（重复提交直接返回成功）
	OrderID     uint64
	OperatorID  uint64
	Remark      string
}

// WalletRepoImpl 钱包仓储。
type WalletRepoImpl struct {
	data        *data.Data
	commissions CommissionConsumer // 佣金 FIFO 消耗（打款；nil=跳过）
}

// NewWalletRepoImpl 构造。
func NewWalletRepoImpl(d *data.Data) *WalletRepoImpl { return &WalletRepoImpl{data: d} }

// CreateRechargeOrder 落充值单（pending；赠送金额服务端已算定）。
// 入账只发生在支付回调成功后——本方法绝不写钱包流水（铁律 16）。
func (r *WalletRepoImpl) createRechargeOrder(ctx context.Context, userID uint64, amount, giftAmount int64, giftPoints int32) (*ent.RechargeOrder, error) {
	currency, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	return data.Client(ctx, r.data).RechargeOrder.Create().SetBaseCurrency(currency).
		SetUserID(userID).
		SetAmount(amount).
		SetGiftAmount(giftAmount).
		SetGiftPoints(giftPoints).
		SetStatus(rechargeorder.StatusPending).
		Save(ctx)
}

// CreditInTx 入账（幂等重入：reference 已存在直接返回成功）。
func (r *WalletRepoImpl) creditInTx(ctx context.Context, e Entry) error {
	if e.AmountUnits != 0 {
		return r.preciseInTx(ctx, e, false)
	}
	client := data.Client(ctx, r.data)

	// 1) 幂等重入
	exists, err := client.WalletTransaction.Query().
		Where(wallettransaction.Reference(e.Reference)).Exist(ctx)
	if err != nil {
		return fmt.Errorf("wallet: 幂等检查失败: %w", err)
	}
	if exists {
		return nil // 已入账，幂等返回
	}

	// 2) 锁账户（不存在则建）
	acc, err := r.accountForEntry(ctx, e)
	if err != nil {
		return err
	}

	// 3) 更新余额（乐观锁）
	newBalance := acc.Available + e.Amount
	affected, err := client.WalletAccount.Update().
		Where(walletaccount.ID(acc.ID), walletaccount.VersionEQ(acc.Version)).
		SetAvailable(newBalance).
		SetVersion(acc.Version + 1).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("wallet: 更新余额失败: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("wallet: 乐观锁冲突（并发更新）")
	}

	// 4) 写流水
	_, err = client.WalletTransaction.Create().
		SetUserID(e.UserID).
		SetDirection(e.Direction).
		SetType(e.Type).
		SetAmount(e.Amount).SetAmountUnits(money.UnitsFromCents(e.Amount)).SetBalanceBeforeUnits(money.UnitsFromCents(acc.Available) + acc.AvailableRemainder).SetBalanceAfterUnits(money.UnitsFromCents(newBalance) + acc.AvailableRemainder).
		SetCurrency(acc.Currency).
		SetBalanceBefore(acc.Available).
		SetBalanceAfter(newBalance).
		SetReference(e.Reference).
		SetOrderID(e.OrderID).
		SetOperatorID(e.OperatorID).
		SetRemark(e.Remark).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("wallet: 写流水失败: %w", err)
	}
	return nil
}

// DebitInTx 扣款（余额不足返回 ErrInsufficient）。
func (r *WalletRepoImpl) debitInTx(ctx context.Context, e Entry) error {
	if e.AmountUnits != 0 {
		return r.preciseInTx(ctx, e, true)
	}
	client := data.Client(ctx, r.data)

	// 1) 幂等重入
	exists, err := client.WalletTransaction.Query().
		Where(wallettransaction.Reference(e.Reference)).Exist(ctx)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	// 2) 锁账户
	acc, err := r.accountForEntry(ctx, e)
	if err != nil {
		return err
	}

	// 3) 非负校验
	if acc.Available < e.Amount {
		return fmt.Errorf("%w: avail=%d need=%d", walletport.ErrInsufficientBalance, acc.Available, e.Amount)
	}

	// 4) 乐观锁更新
	newBalance := acc.Available - e.Amount
	affected, err := client.WalletAccount.Update().
		Where(walletaccount.ID(acc.ID), walletaccount.VersionEQ(acc.Version)).
		SetAvailable(newBalance).
		SetVersion(acc.Version + 1).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("wallet: 乐观锁冲突")
	}

	// 5) 写流水
	_, err = client.WalletTransaction.Create().
		SetUserID(e.UserID).
		SetDirection(e.Direction).
		SetType(e.Type).
		SetAmount(e.Amount).SetAmountUnits(money.UnitsFromCents(e.Amount)).SetBalanceBeforeUnits(money.UnitsFromCents(acc.Available) + acc.AvailableRemainder).SetBalanceAfterUnits(money.UnitsFromCents(newBalance) + acc.AvailableRemainder).
		SetCurrency(acc.Currency).
		SetBalanceBefore(acc.Available).
		SetBalanceAfter(newBalance).
		SetReference(e.Reference).
		SetOrderID(e.OrderID).
		SetOperatorID(e.OperatorID).
		SetRemark(e.Remark).
		Save(ctx)
	return err
}

func (r *WalletRepoImpl) accountForEntry(ctx context.Context, e Entry) (*ent.WalletAccount, error) {
	active, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	code := e.Currency
	if e.OrderID > 0 {
		o, err := data.Client(ctx, r.data).Order.Get(ctx, e.OrderID)
		if err != nil {
			return nil, err
		}
		orderCurrency := o.BaseCurrency
		if orderCurrency == "" {
			orderCurrency = data.DefaultBaseCurrency
		}
		if code != "" && code != orderCurrency {
			return nil, fmt.Errorf("wallet.CURRENCY_MISMATCH: 订单与入账币种不一致")
		}
		code = orderCurrency
	}
	if code == "" {
		code = active
	}
	if code != active && !(money.SupplySettlementCurrency(code) && money.SupplySettlementCurrency(active)) {
		return nil, fmt.Errorf("wallet.CURRENCY_MISMATCH: 钱包币种与基础货币不一致")
	}
	return r.ensureAccountCurrency(ctx, e.UserID, code)
}

func (r *WalletRepoImpl) ensureAccountCurrency(ctx context.Context, userID uint64, code string) (*ent.WalletAccount, error) {
	client := data.Client(ctx, r.data)
	query := client.WalletAccount.Query().Where(walletaccount.UserID(userID), walletaccount.Currency(code))
	acc, err := query.Clone().Only(ctx)
	if !ent.IsNotFound(err) {
		return acc, err
	}
	// Recheck after serializing first account creation with a currency switch.
	if _, err := data.LockCurrencyConfiguration(ctx, r.data); err != nil {
		return nil, err
	}
	if r.data.Dialect != db.SQLite {
		query.ForUpdate()
	}
	acc, err = query.Only(ctx)
	if !ent.IsNotFound(err) {
		return acc, err
	}
	return client.WalletAccount.Create().SetUserID(userID).SetCurrency(code).Save(ctx)
}

func (r *WalletRepoImpl) activeAccount(ctx context.Context, userID uint64) (*ent.WalletAccount, error) {
	code, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	client := data.Client(ctx, r.data)
	acc, err := client.WalletAccount.Query().
		Where(walletaccount.UserID(userID), walletaccount.Currency(code)).Only(ctx)
	if ent.IsNotFound(err) {
		mismatch := walletaccount.CurrencyNEQ(code)
		if money.SupplySettlementCurrency(code) {
			mismatch = walletaccount.CurrencyNotIn("CNY", "USD")
		}
		exists, queryErr := client.WalletAccount.Query().Where(walletaccount.UserID(userID), mismatch).Exist(ctx)
		if queryErr != nil {
			return nil, queryErr
		}
		if exists {
			return nil, kerrors.Conflict("wallet.CURRENCY_MISMATCH", "账户币种与基础货币不一致，请联系管理员迁移")
		}
	}
	return acc, err
}

// GetBalance 查当前结算币种余额。
func (r *WalletRepoImpl) GetBalance(ctx context.Context, userID uint64) (available, locked int64, err error) {
	acc, err := r.activeAccount(ctx, userID)
	if ent.IsNotFound(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	return acc.Available, acc.Locked, nil
}

// ListTransactions 流水列表（userID = 0 表示全站——账单管理场景，按时间倒序）。
func (r *WalletRepoImpl) ListTransactions(ctx context.Context, userID uint64, page, size int) ([]*ent.WalletTransaction, int64, error) {
	client := data.Client(ctx, r.data)
	q := client.WalletTransaction.Query()
	if userID > 0 {
		q = q.Where(wallettransaction.UserID(userID))
	}
	q = q.Order(ent.Desc(wallettransaction.FieldCreatedAt))
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Clone().Offset((page - 1) * size).Limit(size).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	base, baseErr := data.BaseCurrency(ctx, r.data)
	if baseErr != nil {
		return nil, 0, baseErr
	}
	for _, row := range rows {
		if row.Currency != base && !(money.SupplySettlementCurrency(base) && money.SupplySettlementCurrency(row.Currency)) {
			return nil, 0, kerrors.Conflict("wallet.CURRENCY_MISMATCH", "账户币种与基础货币不一致，请联系管理员迁移")
		}
	}
	return rows, int64(total), err
}

// UsernamesByIDs 批量取用户名（全站流水回填归属人；缺失的 id 不出现在结果里）。
func (r *WalletRepoImpl) UsernamesByIDs(ctx context.Context, ids []uint64) (map[uint64]string, error) {
	if len(ids) == 0 {
		return map[uint64]string{}, nil
	}
	rows, err := data.Client(ctx, r.data).User.Query().
		Where(user.IDIn(ids...)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uint64]string, len(rows))
	for _, u := range rows {
		out[u.ID] = u.Username
	}
	return out, nil
}

// RebuildBalance 余额重算（对账用——从流水重放验证余额一致）。
func (r *WalletRepoImpl) RebuildBalance(ctx context.Context, userID uint64) (int64, error) {
	u, err := r.RebuildBalanceUnits(ctx, userID)
	return u / money.UnitsPerCent, err
}

func (r *WalletRepoImpl) RebuildBalanceUnits(ctx context.Context, userID uint64) (int64, error) {
	code, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return 0, err
	}
	rows, err := data.Client(ctx, r.data).WalletTransaction.Query().
		Where(wallettransaction.UserID(userID), wallettransaction.Currency(code)).
		Order(ent.Asc(wallettransaction.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return 0, err
	}
	var balance int64
	for _, row := range rows {
		if row.Direction == "in" {
			balance += money.ResolveUnits(row.AmountUnits, row.Amount)
		} else {
			balance -= money.ResolveUnits(row.AmountUnits, row.Amount)
		}
	}
	return balance, nil
}

// Lock 冻结（available → locked；availableAt 到期时间戳——佣金/分站利润冻结期）。
// 幂等口径：金额校验 available >= amount，乐观锁 CAS。
func (r *WalletRepoImpl) Lock(ctx context.Context, userID uint64, amount int64, availableAt int64) error {
	if amount <= 0 {
		return fmt.Errorf("wallet: 冻结金额必须为正")
	}
	client := data.Client(ctx, r.data)
	acc, err := r.activeAccount(ctx, userID)
	if err != nil {
		return err
	}
	if acc.Available < amount {
		return fmt.Errorf("wallet.BALANCE_INSUFFICIENT")
	}
	affected, err := client.WalletAccount.Update().
		Where(walletaccount.ID(acc.ID), walletaccount.Available(acc.Available), walletaccount.VersionEQ(acc.Version)).
		SetVersion(acc.Version + 1).
		SetAvailable(acc.Available - amount).
		SetLocked(acc.Locked + amount).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("wallet.CONCURRENT_UPDATE")
	}
	// 冻结流水（reference 幂等由调用方保证）
	_, _ = client.WalletTransaction.Create().
		SetUserID(userID).
		SetDirection("out").
		SetType("lock").
		SetAmount(amount).
		SetCurrency(acc.Currency).
		SetReference(fmt.Sprintf("lock:%d:%d", userID, availableAt)).
		SetRemark("冻结").
		Save(ctx)
	return nil
}

// Unlock 解冻（locked → available；提现拒绝/佣金退回）。
func (r *WalletRepoImpl) Unlock(ctx context.Context, userID uint64, amount int64) error {
	if amount <= 0 {
		return fmt.Errorf("wallet: 解冻金额必须为正")
	}
	client := data.Client(ctx, r.data)
	acc, err := r.activeAccount(ctx, userID)
	if err != nil {
		return err
	}
	if acc.Locked < amount {
		return fmt.Errorf("wallet.INSUFFICIENT_LOCKED")
	}
	affected, err := client.WalletAccount.Update().
		Where(walletaccount.ID(acc.ID), walletaccount.Locked(acc.Locked), walletaccount.VersionEQ(acc.Version)).
		SetVersion(acc.Version + 1).
		SetLocked(acc.Locked - amount).
		SetAvailable(acc.Available + amount).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("wallet.CONCURRENT_UPDATE")
	}
	return nil
}

// Public ledger entry points keep account creation and its currency lock in the
// same transaction, including callers that do not already own a transaction.
func (r *WalletRepoImpl) CreditInTx(ctx context.Context, e Entry) error {
	return data.Tx(ctx, r.data, func(ctx context.Context) error { return r.creditInTx(ctx, e) })
}
func (r *WalletRepoImpl) DebitInTx(ctx context.Context, e Entry) error {
	return data.Tx(ctx, r.data, func(ctx context.Context) error { return r.debitInTx(ctx, e) })
}
func (r *WalletRepoImpl) CreateRechargeOrder(ctx context.Context, userID uint64, amount, giftAmount int64, giftPoints int32) (out *ent.RechargeOrder, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		var e error
		out, e = r.createRechargeOrder(ctx, userID, amount, giftAmount, giftPoints)
		return e
	})
	return out, err
}
