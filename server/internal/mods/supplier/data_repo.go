package supplier

// 供货仓储（）：下游账户（secret AES-GCM）、供货账本（幂等键 append-only）、
// 供货订单、nonce 防重放、差异化定价、回调记录。

import (
	"context"
	"entgo.io/ent/dialect/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/downstreamcallback"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplieraccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplierledgerentry"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplierproductprice"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplynonce"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyorder"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
)

// 哨兵错误。
var (
	ErrNotFound            = errors.New("supplier: 记录不存在")
	ErrInsufficientBalance = errors.New("supplier: 供货余额不足")
	ErrDuplicateLedger     = errors.New("supplier: 账本幂等键已存在")
)

// secretAAD api_secret 加密 AAD（按账户 api_key 绑定）。
func secretAAD(apiKey string) []byte { return []byte("supplier_account:" + apiKey) }

// SupplierRepoImpl 供货仓储。
type SupplierRepoImpl struct {
	data *data.Data
	box  *crypto.Box // ZCARD_DATA_KEY
}

// NewSupplierRepoImpl 构造。
func NewSupplierRepoImpl(d *data.Data, box *crypto.Box) *SupplierRepoImpl {
	return &SupplierRepoImpl{data: d, box: box}
}

// ── 账户 ──────────────────────────────────────────────────

// CreateAccount 下游申请（secret 加密入库；只显示一次的语义由 service 层处理）。
func (r *SupplierRepoImpl) createAccount(ctx context.Context, name, apiKey, apiSecret, contact, protocol, displayName string) (*ent.SupplierAccount, error) {
	enc, err := r.box.Seal([]byte(apiSecret), secretAAD(apiKey))
	if err != nil {
		return nil, fmt.Errorf("supplier: secret 加密失败: %w", err)
	}
	create := data.Client(ctx, r.data).SupplierAccount.Create().
		SetName(name).
		SetAPIKey(apiKey).
		SetAPISecret(enc).
		SetContact(contact).
		SetStatus(supplieraccount.StatusApplying).
		SetProtocol(supplieraccount.Protocol(protocol)).
		SetOwnerUserID(0)
	if displayName != "" {
		create.SetDisplayName(displayName)
	}
	return create.Save(ctx)
}

// CreateApplication 前台对接申请（owner=用户 id；凭据由 service 生成后传入）。
func (r *SupplierRepoImpl) createApplication(ctx context.Context, ownerUserID uint64, protocol, displayName, contact, applyReason, notifyURL, apiKey, apiSecret string) (*ent.SupplierAccount, error) {
	enc, err := r.box.Seal([]byte(apiSecret), secretAAD(apiKey))
	if err != nil {
		return nil, fmt.Errorf("supplier: secret 加密失败: %w", err)
	}
	create := data.Client(ctx, r.data).SupplierAccount.Create().
		SetName(displayName).
		SetAPIKey(apiKey).
		SetAPISecret(enc).
		SetContact(contact).
		SetStatus(supplieraccount.StatusApplying).
		SetProtocol(supplieraccount.Protocol(protocol)).
		SetOwnerUserID(ownerUserID).
		SetDisplayName(displayName)
	if applyReason != "" {
		create.SetApplyReason(applyReason)
	}
	if notifyURL != "" {
		create.SetNotifyURL(notifyURL)
	}
	return create.Save(ctx)
}

// ListMyAccounts 前台用户的账户列表（按创建倒序）。
func (r *SupplierRepoImpl) ListMyAccounts(ctx context.Context, ownerUserID uint64) ([]*ent.SupplierAccount, error) {
	return data.Client(ctx, r.data).SupplierAccount.Query().
		Where(supplieraccount.OwnerUserID(ownerUserID)).
		Order(ent.Desc(supplieraccount.FieldID)).
		All(ctx)
}

// CountMyApplying 用户申请中数量（防刷护栏）。
func (r *SupplierRepoImpl) CountMyApplying(ctx context.Context, ownerUserID uint64) (int, error) {
	return data.Client(ctx, r.data).SupplierAccount.Query().
		Where(
			supplieraccount.OwnerUserID(ownerUserID),
			supplieraccount.StatusEQ(supplieraccount.StatusApplying),
		).
		Count(ctx)
}

// CountMyAccounts 用户账户总数（防刷护栏）。
func (r *SupplierRepoImpl) CountMyAccounts(ctx context.Context, ownerUserID uint64) (int, error) {
	return data.Client(ctx, r.data).SupplierAccount.Query().
		Where(supplieraccount.OwnerUserID(ownerUserID)).
		Count(ctx)
}

// CancelApplication 撤销申请（仅 applying；已审核的不可撤销）。
func (r *SupplierRepoImpl) CancelApplication(ctx context.Context, id uint64) error {
	n, err := data.Client(ctx, r.data).SupplierAccount.Delete().
		Where(
			supplieraccount.ID(id),
			supplieraccount.StatusEQ(supplieraccount.StatusApplying),
		).
		Exec(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("supplier: 仅申请中的账户可撤销")
	}
	return nil
}

// SetIPWhitelist 设置 IP 白名单（空 = 所有 IP 放行；条目合法性由 service 校验）。
func (r *SupplierRepoImpl) SetIPWhitelist(ctx context.Context, id uint64, ips []string) error {
	if ips == nil {
		ips = []string{}
	}
	_, err := data.Client(ctx, r.data).SupplierAccount.UpdateOneID(id).
		SetIPWhitelist(ips).
		Save(ctx)
	return err
}

// CreateSupplyRechargeOrder 落供货充值单（pending；target=supply）。
// 入账只发生在支付回调成功后（铁律 16）；供货预存无赠送。
func (r *SupplierRepoImpl) createSupplyRechargeOrder(ctx context.Context, userID, accountID uint64, amount, giftAmount int64) (*ent.RechargeOrder, error) {
	currency, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	return data.Client(ctx, r.data).RechargeOrder.Create().
		SetUserID(userID).
		SetAmount(amount).
		SetGiftAmount(giftAmount).
		SetGiftPoints(0).
		SetTarget(rechargeorder.TargetSupply).
		SetBaseCurrency(currency).
		SetSupplierAccountID(accountID).
		SetStatus(rechargeorder.StatusPending).
		Save(ctx)
}

// AccountByKey 按 key 查账户（AuthStore 实现；返回解密 secret）。
func (r *SupplierRepoImpl) AccountByKey(ctx context.Context, key string) (*ent.SupplierAccount, string, error) {
	acc, err := data.Client(ctx, r.data).SupplierAccount.Query().
		Where(supplieraccount.APIKey(key)).
		Only(ctx)
	if err != nil {
		return nil, "", err
	}
	plain, err := r.box.Open(acc.APISecret, secretAAD(acc.APIKey))
	if err != nil {
		return nil, "", fmt.Errorf("supplier: secret 解密失败（需重置密钥）: %w", err)
	}
	return acc, string(plain), nil
}

// GetAccount 账户详情（不含 secret）。
func (r *SupplierRepoImpl) GetAccount(ctx context.Context, id uint64) (*ent.SupplierAccount, error) {
	acc, err := data.Client(ctx, r.data).SupplierAccount.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return acc, nil
}

// ListAccounts 账户列表。
func (r *SupplierRepoImpl) ListAccounts(ctx context.Context, page, pageSize int) ([]*ent.SupplierAccount, int, error) {
	q := data.Client(ctx, r.data).SupplierAccount.Query().Order(ent.Desc(supplieraccount.FieldID))
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return rows, total, err
}

// ReviewAccount 审核（applying → approved/rejected；驳回可带意见）。
func (r *SupplierRepoImpl) ReviewAccount(ctx context.Context, id uint64, approve bool, reviewNote string) (*ent.SupplierAccount, error) {
	status := supplieraccount.StatusRejected
	if approve {
		status = supplieraccount.StatusApproved
	}
	upd := data.Client(ctx, r.data).SupplierAccount.UpdateOneID(id).
		SetStatus(status).
		SetReviewedAt(time.Now().UTC())
	if reviewNote != "" {
		upd.SetReviewNote(reviewNote)
	}
	acc, err := upd.Save(ctx)
	if err != nil {
		return nil, err
	}
	return acc, nil
}

// ToggleAccount 启停（approved ↔ disabled）。
func (r *SupplierRepoImpl) ToggleAccount(ctx context.Context, id uint64, enabled bool) (*ent.SupplierAccount, error) {
	status := supplieraccount.StatusDisabled
	if enabled {
		status = supplieraccount.StatusApproved
	}
	return data.Client(ctx, r.data).SupplierAccount.UpdateOneID(id).SetStatus(status).Save(ctx)
}

// ResetSecret 重置密钥（返回明文一次）。
func (r *SupplierRepoImpl) ResetSecret(ctx context.Context, id uint64, newSecret string) error {
	acc, err := r.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	enc, err := r.box.Seal([]byte(newSecret), secretAAD(acc.APIKey))
	if err != nil {
		return err
	}
	_, err = data.Client(ctx, r.data).SupplierAccount.UpdateOneID(id).SetAPISecret(enc).Save(ctx)
	return err
}

// SetNotifyURL 配置回调地址（HTTPS 校验在 service 层）。
func (r *SupplierRepoImpl) SetNotifyURL(ctx context.Context, id uint64, notifyURL string) error {
	_, err := data.Client(ctx, r.data).SupplierAccount.UpdateOneID(id).SetNotifyURL(notifyURL).Save(ctx)
	return err
}

// ── 账本（：append-only + 幂等键 + balance_cache）───────

// LedgerEntry 账本流水。
func (r *SupplierRepoImpl) LedgerEntry(ctx context.Context, accountID, supplyOrderID uint64, typ string, amount int64, reference, remark string) error {
	if amount == 0 {
		return fmt.Errorf("supplier: 流水金额不能为 0")
	}
	return data.Tx(ctx, r.data, func(ctx context.Context) error {
		acc, err := r.lockAccount(ctx, accountID)
		if err != nil {
			return err
		}
		client := data.Client(ctx, r.data)
		exists, err := client.SupplierLedgerEntry.Query().Where(supplierledgerentry.Reference(reference)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			return ErrDuplicateLedger
		}
		currency, err := data.BaseCurrency(ctx, r.data)
		if err != nil {
			return err
		}
		if supplyOrderID != 0 {
			o, err := client.SupplyOrder.Get(ctx, supplyOrderID)
			if err == nil {
				if o.AccountID != accountID {
					return ErrNotFound
				}
				currency = nativeSupplyOrderCurrency(o)
			} else if !ent.IsNotFound(err) || currency == "USD" {
				return err
			}
		}
		balance, err := r.balanceForCurrency(ctx, acc, currency)
		if err != nil {
			return err
		}
		if amount < 0 && (amount == math.MinInt64 || balance < -amount) {
			return ErrInsufficientBalance
		}
		if amount > 0 && balance > math.MaxInt64-amount {
			return errors.New("supplier.BALANCE_OVERFLOW")
		}
		_, err = client.SupplierLedgerEntry.Create().
			SetAccountID(accountID).SetSupplyOrderID(supplyOrderID).SetType(typ).
			SetAmount(amount).SetCurrency(currency).SetReference(reference).SetRemark(remark).Save(ctx)
		if err != nil {
			return err
		}
		if currency == "USD" {
			return nil
		}
		return client.SupplierAccount.UpdateOneID(accountID).SetBalanceCache(balance + amount).Exec(ctx)
	})
}

// lockAccount 必须在 data.Tx 内调用；所有余额及供货订单写入按账户串行。
func (r *SupplierRepoImpl) lockAccount(ctx context.Context, accountID uint64) (*ent.SupplierAccount, error) {
	if accountID == 0 {
		return nil, ErrNotFound
	}
	client := data.Client(ctx, r.data)
	q := client.SupplierAccount.Query().Where(supplieraccount.ID(accountID))
	if r.data.Dialect == db.SQLite {
		// SQLite 没有 FOR UPDATE，先取得写锁，避免读后升级事务的竞争。
		if _, err := client.SupplierAccount.Update().Where(supplieraccount.ID(accountID)).AddBalanceCache(0).Save(ctx); err != nil {
			return nil, err
		}
	} else {
		q = q.ForUpdate()
	}
	return q.Only(ctx)
}

// BalanceOf 账户余额（balance_cache 快照；对账由流水重算）。
func (r *SupplierRepoImpl) BalanceOf(ctx context.Context, accountID uint64) (int64, error) {
	acc, err := r.GetAccount(ctx, accountID)
	if err != nil {
		return 0, err
	}
	return r.currentBalance(ctx, acc)
}

func (r *SupplierRepoImpl) currentBalance(ctx context.Context, acc *ent.SupplierAccount) (int64, error) {
	code, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return 0, err
	}
	return r.balanceForCurrency(ctx, acc, code)
}

func (r *SupplierRepoImpl) balanceForCurrency(ctx context.Context, acc *ent.SupplierAccount, code string) (int64, error) {
	if code != "USD" {
		return acc.BalanceCache, nil
	}
	var result []struct {
		Balance int64 `json:"balance"`
	}
	err := data.Client(ctx, r.data).SupplierLedgerEntry.Query().Where(supplierledgerentry.AccountID(acc.ID), supplierledgerentry.Currency(code)).
		Aggregate(func(s *sql.Selector) string {
			return sql.As("COALESCE("+sql.Sum(s.C(supplierledgerentry.FieldAmount))+", 0)", "balance")
		}).Scan(ctx, &result)
	if err != nil || len(result) == 0 {
		return 0, err
	}
	return result[0].Balance, nil
}

func nativeSupplyOrderCurrency(o *ent.SupplyOrder) string {
	if len(o.Items) > 0 {
		if currency, ok := o.Items[0]["settlement_currency"].(string); ok && currency != "" {
			return currency
		}
	}
	return data.DefaultBaseCurrency
}

// ListLedger 账本流水（分页）。
func (r *SupplierRepoImpl) ListLedger(ctx context.Context, accountID uint64, page, pageSize int) ([]*ent.SupplierLedgerEntry, int, error) {
	q := data.Client(ctx, r.data).SupplierLedgerEntry.Query().
		Order(ent.Desc(supplierledgerentry.FieldCreatedAt))
	if accountID > 0 {
		q = q.Where(supplierledgerentry.AccountID(accountID))
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return rows, total, err
}

// Recharge 充值（走 payment 管线的落点；本方法为账本原子入账）。
func (r *SupplierRepoImpl) Recharge(ctx context.Context, accountID uint64, amount int64, reference, remark string) error {
	return data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		return r.LedgerEntry(ctx, accountID, 0, "recharge", amount, reference, remark)
	})
}

// ── nonce（AuthStore 实现）────────────────────────────────

// ConsumeNonce 消费 nonce（UNIQUE(key,nonce) 冲突 = 重放）。
func (r *SupplierRepoImpl) ConsumeNonce(ctx context.Context, key, nonce string, expiresAt time.Time) error {
	_, err := data.Client(ctx, r.data).SupplyNonce.Create().
		SetKey(key).
		SetNonce(nonce).
		SetExpiresAt(expiresAt).
		Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) {
			return fmt.Errorf("supplier: nonce 重放")
		}
		return err
	}
	return nil
}

// CleanupExpiredNonces 过期 nonce 清理（cron）。
func (r *SupplierRepoImpl) CleanupExpiredNonces(ctx context.Context) error {
	_, err := data.Client(ctx, r.data).SupplyNonce.Delete().
		Where(supplynonce.ExpiresAtLT(time.Now().UTC())).
		Exec(ctx)
	return err
}

// ── 供货订单 ──────────────────────────────────────────────

// CreateSupplyOrder 创建供货订单（downstream_order_no 幂等）。
func (r *SupplierRepoImpl) CreateSupplyOrder(ctx context.Context, accountID uint64, downstreamOrderNo string, items []map[string]any, amount int64) (*ent.SupplyOrder, error) {
	currency, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 && items[0] != nil {
		items[0]["settlement_currency"] = currency
	}
	o, err := data.Client(ctx, r.data).SupplyOrder.Create().
		SetAccountID(accountID).
		SetDownstreamOrderNo(downstreamOrderNo).
		SetItems(items).
		SetAmount(amount).
		SetStatus(supplyorder.StatusPending).
		Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) {
			return nil, fmt.Errorf("supplier: 重复 downstream_order_no")
		}
		return nil, err
	}
	return o, nil
}

// ListSupplyOrders 时间窗内供货单（对账数据源；按创建时间）。
func (r *SupplierRepoImpl) ListSupplyOrders(ctx context.Context, start, end time.Time) ([]*ent.SupplyOrder, error) {
	return data.Client(ctx, r.data).SupplyOrder.Query().
		Where(
			supplyorder.CreatedAtGTE(start),
			supplyorder.CreatedAtLT(end),
		).
		Order(ent.Asc(supplyorder.FieldID)).
		All(ctx)
}

// GetSupplyOrderByNo 按下游单号查（幂等返回首单）。
func (r *SupplierRepoImpl) GetSupplyOrderByNo(ctx context.Context, accountID uint64, downstreamOrderNo string) (*ent.SupplyOrder, error) {
	if accountID == 0 {
		return nil, ErrNotFound
	}
	o, err := data.Client(ctx, r.data).SupplyOrder.Query().
		Where(supplyorder.AccountID(accountID), supplyorder.DownstreamOrderNo(downstreamOrderNo)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return o, nil
}

// ListAccountSupplyOrders 对外查询必须显式限制账户；内部全量查询另用 ListSupplyOrders。
func (r *SupplierRepoImpl) ListAccountSupplyOrders(ctx context.Context, accountID uint64, start, end time.Time) ([]*ent.SupplyOrder, error) {
	if accountID == 0 {
		return nil, ErrNotFound
	}
	return data.Client(ctx, r.data).SupplyOrder.Query().Where(
		supplyorder.AccountID(accountID), supplyorder.CreatedAtGTE(start), supplyorder.CreatedAtLT(end),
	).Order(ent.Asc(supplyorder.FieldID)).All(ctx)
}

func (r *SupplierRepoImpl) GetAccountSupplyOrder(ctx context.Context, accountID, orderID uint64) (*ent.SupplyOrder, error) {
	if accountID == 0 {
		return nil, ErrNotFound
	}
	o, err := data.Client(ctx, r.data).SupplyOrder.Query().Where(supplyorder.AccountID(accountID), supplyorder.ID(orderID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotFound
	}
	return o, err
}

// RefundUndelivered 原子取消/退款；只退本账户、本订单实际扣款的未退余额。
// 历史 cancel/refund 两种流水均计入，不能靠换接口或换幂等键重复入账。
func (r *SupplierRepoImpl) RefundUndelivered(ctx context.Context, accountID, orderID uint64) (bool, error) {
	ok := false
	err := data.Tx(ctx, r.data, func(ctx context.Context) error {
		if _, err := r.lockAccount(ctx, accountID); err != nil {
			return err
		}
		o, err := r.GetAccountSupplyOrder(ctx, accountID, orderID)
		if err != nil {
			return err
		}
		switch o.Status {
		case supplyorder.StatusPending, supplyorder.StatusPaid, supplyorder.StatusRejected, supplyorder.StatusRefunded:
		default:
			return nil // 已交付或交付中须人工处理，卡密不能撤回。
		}
		// 旧版曾忽略交付状态写入失败；已有卡密快照的订单即使仍是 paid，
		// 也不能自动退款，否则会让已拿到卡密的客户再次取回货款。
		for _, item := range o.Items {
			if _, delivered := item["card_ids"]; delivered {
				return nil
			}
		}
		paid, refunded, err := r.orderPayments(ctx, accountID, orderID)
		if err != nil {
			return err
		}

		if refunded > paid || paid > o.Amount {
			return errors.New("supplier.INVALID_ORDER_LEDGER")
		}
		if remaining := paid - refunded; remaining > 0 {
			if err := r.LedgerEntry(ctx, accountID, orderID, "supply_refund", remaining,
				fmt.Sprintf("supply_order_id:%d:refund", orderID), "未交付订单退回"); err != nil {
				return err
			}
		}
		status := supplyorder.StatusRejected
		if paid > 0 {
			status = supplyorder.StatusRefunded
		}
		if err := data.Client(ctx, r.data).SupplyOrder.UpdateOneID(orderID).SetStatus(status).Exec(ctx); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok && err == nil, err
}

// orderPayments 只汇总指定账户与订单的实付/实退流水（包括旧版幂等键）。
func (r *SupplierRepoImpl) orderPayments(ctx context.Context, accountID, orderID uint64) (int64, int64, error) {
	o, err := r.GetAccountSupplyOrder(ctx, accountID, orderID)
	if err != nil {
		return 0, 0, err
	}
	rows, err := data.Client(ctx, r.data).SupplierLedgerEntry.Query().Where(
		supplierledgerentry.AccountID(accountID), supplierledgerentry.SupplyOrderID(orderID),
		supplierledgerentry.TypeIn("supply_pay", "supply_refund"),
	).All(ctx)
	if err != nil {
		return 0, 0, err
	}
	var paid, refunded int64
	currency := nativeSupplyOrderCurrency(o)
	for _, row := range rows {
		if row.Currency != currency {
			return 0, 0, errors.New("supplier.INVALID_ORDER_LEDGER")
		}
		if row.Type == "supply_pay" {
			if row.Amount >= 0 || row.Amount == math.MinInt64 || paid > math.MaxInt64+row.Amount {
				return 0, 0, errors.New("supplier.INVALID_ORDER_LEDGER")
			}
			paid -= row.Amount
		} else {
			if row.Amount <= 0 || refunded > math.MaxInt64-row.Amount {
				return 0, 0, errors.New("supplier.INVALID_ORDER_LEDGER")
			}
			refunded += row.Amount
		}
	}
	return paid, refunded, nil
}

// GetSupplyOrder 内部任务/管理用途；对外接口必须用 GetAccountSupplyOrder。
func (r *SupplierRepoImpl) GetSupplyOrder(ctx context.Context, id uint64) (*ent.SupplyOrder, error) {
	o, err := data.Client(ctx, r.data).SupplyOrder.Get(ctx, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return o, nil
}

// UpdateSupplyOrderItems 更新 items 快照（交付后补记 card_ids；兼容层查单重建 payload 用）。
func (r *SupplierRepoImpl) UpdateSupplyOrderItems(ctx context.Context, id uint64, items []map[string]any) error {
	_, err := data.Client(ctx, r.data).SupplyOrder.UpdateOneID(id).SetItems(items).Save(ctx)
	return err
}

// MarkSupplyOrderFulfilled 交付完成（fulfilling → fulfilled + fulfilled_at）。
func (r *SupplierRepoImpl) MarkSupplyOrderFulfilled(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).SupplyOrder.UpdateOneID(id).
		SetStatus(supplyorder.StatusFulfilled).
		SetFulfilledAt(time.Now().UTC()).
		Save(ctx)
	return err
}

// MarkSupplyOrderPaid 扣款成功（pending → paid + paid_at）。
func (r *SupplierRepoImpl) MarkSupplyOrderPaid(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).SupplyOrder.UpdateOneID(id).
		SetStatus(supplyorder.StatusPaid).
		SetPaidAt(time.Now().UTC()).
		Save(ctx)
	return err
}

// MarkSupplyOrderRejected 下单拒绝（库存不足等）。
func (r *SupplierRepoImpl) MarkSupplyOrderRejected(ctx context.Context, id uint64) error {
	_, err := data.Client(ctx, r.data).SupplyOrder.UpdateOneID(id).
		SetStatus(supplyorder.StatusRejected).
		Save(ctx)
	return err
}

// ── 差异化定价 ────────────────────────────────────────────

// UpsertPrice 设置/更新供货价（UNIQUE(account, product, sku)）。
func (r *SupplierRepoImpl) UpsertPrice(ctx context.Context, accountID, productID, skuID uint64, price int64) (*ent.SupplierProductPrice, error) {
	client := data.Client(ctx, r.data)
	existing, err := client.SupplierProductPrice.Query().
		Where(
			supplierproductprice.SupplierAccountID(accountID),
			supplierproductprice.ProductID(productID),
			supplierproductprice.SkuID(skuID),
		).
		Only(ctx)
	if ent.IsNotFound(err) {
		return client.SupplierProductPrice.Create().
			SetSupplierAccountID(accountID).
			SetProductID(productID).
			SetSkuID(skuID).
			SetPrice(price).
			Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	return client.SupplierProductPrice.UpdateOneID(existing.ID).SetPrice(price).Save(ctx)
}

// PriceOf 取供货价（覆盖价；无覆盖返回 0）。
func (r *SupplierRepoImpl) PriceOf(ctx context.Context, accountID, productID, skuID uint64) (int64, error) {
	row, err := data.Client(ctx, r.data).SupplierProductPrice.Query().
		Where(
			supplierproductprice.SupplierAccountID(accountID),
			supplierproductprice.ProductID(productID),
			supplierproductprice.SkuID(skuID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return 0, nil
		}
		return 0, err
	}
	return row.Price, nil
}

// ── 回调记录（）─────────────────────────────────────────

// CreateCallback 创建回调任务（supply_order_id UNIQUE）。
func (r *SupplierRepoImpl) CreateCallback(ctx context.Context, supplyOrderID, accountID uint64, downstreamOrderNo, callbackURL, traceID string) (*ent.DownstreamCallback, error) {
	cb, err := data.Client(ctx, r.data).DownstreamCallback.Create().
		SetSupplyOrderID(supplyOrderID).
		SetAccountID(accountID).
		SetDownstreamOrderNo(downstreamOrderNo).
		SetCallbackURL(callbackURL).
		SetTraceID(traceID).
		SetCallbackStatus(downstreamcallback.CallbackStatusPending).
		Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) {
			// 已存在（重复交付）→ 幂等返回
			return r.GetCallbackByOrder(ctx, supplyOrderID)
		}
		return nil, err
	}
	return cb, nil
}

// GetCallbackByOrder 按订单查回调。
func (r *SupplierRepoImpl) GetCallbackByOrder(ctx context.Context, supplyOrderID uint64) (*ent.DownstreamCallback, error) {
	cb, err := data.Client(ctx, r.data).DownstreamCallback.Query().
		Where(downstreamcallback.SupplyOrderID(supplyOrderID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return cb, nil
}

// ListCallbacks 回调记录列表。
func (r *SupplierRepoImpl) ListCallbacks(ctx context.Context, status string, page, pageSize int) ([]*ent.DownstreamCallback, int, error) {
	q := data.Client(ctx, r.data).DownstreamCallback.Query().Order(ent.Desc(downstreamcallback.FieldID))
	if status != "" {
		q = q.Where(downstreamcallback.CallbackStatusEQ(downstreamcallback.CallbackStatus(status)))
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Offset((page - 1) * pageSize).Limit(pageSize).All(ctx)
	return rows, total, err
}

// ListPendingCallbacks 待发回调（重试轮询）。
func (r *SupplierRepoImpl) ListPendingCallbacks(ctx context.Context, limit int) ([]*ent.DownstreamCallback, error) {
	return data.Client(ctx, r.data).DownstreamCallback.Query().
		Where(
			downstreamcallback.CallbackStatusIn(
				downstreamcallback.CallbackStatusPending,
				downstreamcallback.CallbackStatusFailed,
			),
		).
		Order(ent.Asc(downstreamcallback.FieldID)).
		Limit(limit).
		All(ctx)
}

// MarkCallbackResult 回调结果（success/failed + 退避计数）。
func (r *SupplierRepoImpl) MarkCallbackResult(ctx context.Context, id uint64, success bool, errMsg string) error {
	cb, err := data.Client(ctx, r.data).DownstreamCallback.Get(ctx, id)
	if err != nil {
		return err
	}
	upd := data.Client(ctx, r.data).DownstreamCallback.UpdateOneID(id).
		SetLastCallbackAt(time.Now().UTC()).
		SetRetryCount(cb.RetryCount + 1)
	if success {
		upd.SetCallbackStatus(downstreamcallback.CallbackStatusSuccess)
	} else {
		upd.SetCallbackStatus(downstreamcallback.CallbackStatusFailed).SetLastError(errMsg)
	}
	_, err = upd.Save(ctx)
	return err
}

// ResetCallback 手动重发（failed → pending + 清计数）。
func (r *SupplierRepoImpl) ResetCallback(ctx context.Context, id uint64) (*ent.DownstreamCallback, error) {
	return data.Client(ctx, r.data).DownstreamCallback.UpdateOneID(id).
		SetCallbackStatus(downstreamcallback.CallbackStatusPending).
		SetRetryCount(0).
		ClearLastError().
		Save(ctx)
}

// CredentialsOf 按账户取凭据（api_key 明文 + 解密 secret；回调转发签名用）。
func (r *SupplierRepoImpl) CredentialsOf(ctx context.Context, accountID uint64) (apiKey, apiSecret string, err error) {
	key, secret, _, err := r.CredentialsWithProtocolOf(ctx, accountID)
	return key, secret, err
}

// CredentialsWithProtocolOf 凭据 + 账号协议（兼容层回调签名器分支用； B）。
func (r *SupplierRepoImpl) CredentialsWithProtocolOf(ctx context.Context, accountID uint64) (apiKey, apiSecret, protocol string, err error) {
	acc, err := r.GetAccount(ctx, accountID)
	if err != nil {
		return "", "", "", err
	}
	plain, err := r.box.Open(acc.APISecret, secretAAD(acc.APIKey))
	if err != nil {
		return "", "", "", fmt.Errorf("supplier: secret 解密失败（需重置密钥）: %w", err)
	}
	return acc.APIKey, string(plain), string(acc.Protocol), nil
}

// ListPrices 账号的专属价列表（：浏览/管理覆盖价）。
func (r *SupplierRepoImpl) ListPrices(ctx context.Context, accountID uint64) ([]*ent.SupplierProductPrice, error) {
	return data.Client(ctx, r.data).SupplierProductPrice.Query().
		Where(supplierproductprice.SupplierAccountID(accountID)).
		Order(ent.Desc(supplierproductprice.FieldUpdatedAt)).
		All(ctx)
}

// DeletePrice 删除专属价（恢复基础供货价）。
func (r *SupplierRepoImpl) DeletePrice(ctx context.Context, id uint64) error {
	n, err := data.Client(ctx, r.data).SupplierProductPrice.Delete().Where(supplierproductprice.ID(id)).Exec(ctx)
	if err == nil && n == 0 {
		return fmt.Errorf("supplier: 专属价不存在")
	}
	return err
}

func (r *SupplierRepoImpl) CreateAccount(ctx context.Context, name, apiKey, apiSecret, contact, protocol, displayName string) (out *ent.SupplierAccount, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		currency, e := data.BaseCurrency(ctx, r.data)
		if e != nil {
			return e
		}
		if currency != "CNY" && protocol != "zcard" {
			return fmt.Errorf("supplier.CURRENCY_UNSUPPORTED: 此对接协议仅支持人民币计价，请使用 ZCard 原生协议")
		}
		var err error
		out, err = r.createAccount(ctx, name, apiKey, apiSecret, contact, protocol, displayName)
		return err
	})
	return out, err
}

func (r *SupplierRepoImpl) CreateApplication(ctx context.Context, ownerUserID uint64, protocol, displayName, contact, applyReason, notifyURL, apiKey, apiSecret string) (out *ent.SupplierAccount, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		currency, e := data.BaseCurrency(ctx, r.data)
		if e != nil {
			return e
		}
		if currency != "CNY" && protocol != "zcard" {
			return fmt.Errorf("supplier.CURRENCY_UNSUPPORTED: 此对接协议仅支持人民币计价，请使用 ZCard 原生协议")
		}
		var err error
		out, err = r.createApplication(ctx, ownerUserID, protocol, displayName, contact, applyReason, notifyURL, apiKey, apiSecret)
		return err
	})
	return out, err
}

func (r *SupplierRepoImpl) CreateSupplyRechargeOrder(ctx context.Context, userID, accountID uint64, amount, giftAmount int64) (out *ent.RechargeOrder, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		var e error
		out, e = r.createSupplyRechargeOrder(ctx, userID, accountID, amount, giftAmount)
		return e
	})
	return out, err
}
