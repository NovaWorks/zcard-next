package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplierledgerentry"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
)

type rechargeNotice struct {
	typ, label, body string
}

// Verify committed records even when the Telegram switch is off. A receipt,
// an outbox payload and a cached account balance cannot prove a credit.
func (r *NotifyRepo) rechargeCredit(ctx context.Context, id, userID, paymentID uint64) (*rechargeNotice, error) {
	c := data.Client(ctx, r.data)
	ro, err := c.RechargeOrder.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ro.Status != rechargeorder.StatusSuccess {
		return nil, nil
	}
	if ro.PaymentID == 0 || (userID != 0 && ro.UserID != userID) || (paymentID != 0 && ro.PaymentID != paymentID) {
		return nil, fmt.Errorf("充值通知事件与充值单不一致")
	}
	p, err := c.Payment.Get(ctx, ro.PaymentID)
	if err != nil {
		return nil, err
	}
	if p.SubsiteID != 0 || p.Status != payment.StatusSuccess || p.ReviewReason != "" {
		return nil, nil
	}
	if p.RechargeOrderID != ro.ID || p.OrderID != 0 {
		return nil, fmt.Errorf("充值通知事件与支付单不一致")
	}
	review := func(reason string) (*rechargeNotice, error) {
		return nil, data.FlagRechargeReview(ctx, r.data, p, data.ReviewLedger, reason)
	}
	var snapshot struct {
		BaseCurrency string `json:"base_currency"`
		Base         int64  `json:"base"`
		Total        int64  `json:"total"`
	}
	if len(p.PricingSnapshot) > 0 && json.Unmarshal(p.PricingSnapshot, &snapshot) != nil {
		return review("充值支付快照无法解析，请复核")
	}
	if snapshot.BaseCurrency == "" {
		snapshot.BaseCurrency = data.DefaultBaseCurrency
	}
	currency := snapshot.BaseCurrency
	if len(currency) != 3 || ro.BaseCurrency != currency {
		return review("充值单与支付快照币种不一致，请复核")
	}
	for _, ch := range currency {
		if ch < 'A' || ch > 'Z' {
			return review("充值币种异常，请复核")
		}
	}
	if ro.UserID == 0 || ro.Amount <= 0 || !money.ValidCents(ro.Amount) || !money.ValidCents(ro.GiftAmount) ||
		!money.ValidCents(p.Fee) || p.Amount != ro.Amount+p.Fee ||
		(snapshot.Base != 0 && snapshot.Base != ro.Amount) || (snapshot.Total != 0 && snapshot.Total != p.Amount) {
		return review("充值本金、手续费或支付快照不一致，请复核")
	}
	if !rechargeReceiptMatches(p) {
		return review("支付实收与渠道金额、汇率或精度快照不一致，请复核")
	}
	ref := fmt.Sprintf("recharge:%d", p.ID)
	total := ro.Amount + ro.GiftAmount
	var ok bool
	n := &rechargeNotice{typ: events.RechargeSucceeded, label: "会员充值到账"}
	lines := []string{fmt.Sprintf("充值单：#%d", ro.ID), fmt.Sprintf("支付单：#%d", p.ID)}
	switch ro.Target {
	case rechargeorder.TargetBalance:
		ok, err = walletCreditMatches(ctx, c, ro.UserID, ref, currency, total)
	case rechargeorder.TargetSupply:
		n.typ, n.label = telegramSupplyRecharge, "供货账户充值到账"
		lines = append(lines, fmt.Sprintf("供货账户：#%d", ro.SupplierAccountID))
		ok, err = supplyCreditMatches(ctx, c, ro, ref, currency, total)
	default:
		return review("充值入账目标异常，请复核")
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return review("充值流水缺失或账户、币种、入账金额不一致，请复核")
	}
	lines = append(lines, "支付渠道："+html.EscapeString(p.Channel),
		"充值本金："+money.Cents(ro.Amount).Format(2)+" "+currency,
		"赠送金额："+money.Cents(ro.GiftAmount).Format(2)+" "+currency,
		"余额到账："+money.Cents(total).Format(2)+" "+currency)
	if !ro.PaidAt.IsZero() {
		lines = append(lines, "到账时间："+ro.PaidAt.Format(time.RFC3339))
	}
	n.body = strings.Join(lines, "\n")
	return n, nil
}

// Cross-currency rounding is fixed by the payment snapshot. The current
// exchange rate and wallet gift must never enter this comparison.
func rechargeReceiptMatches(p *ent.Payment) bool {
	if p.ChargedUnits == 0 {
		return p.ChargedAmount == p.Amount
	}
	if p.ChargedUnits < 0 || p.ChargedCurrency == "" || p.ChargedPrecision < 0 || p.ChargedPrecision > 3 ||
		p.ExchangeRate <= 0 || math.IsInf(p.ExchangeRate, 0) || math.IsNaN(p.ExchangeRate) {
		return false
	}
	base, _ := money.FromDisplay(p.ChargedUnits, decimal.NewFromFloat(p.ExchangeRate), p.ChargedPrecision)
	return int64(base) == p.ChargedAmount && p.ChargedAmount > 0
}

func walletCreditMatches(ctx context.Context, c *ent.Client, user uint64, ref, currency string, total int64) (bool, error) {
	w, err := c.WalletTransaction.Query().Where(wallettransaction.Reference(ref)).Only(ctx)
	if ent.IsNotFound(err) || ent.IsNotSingular(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if w.UserID != user || w.Direction != "in" || w.Type != "recharge" || w.OrderID != 0 || w.Currency != currency || w.Amount != total ||
		w.BalanceBefore < 0 || w.BalanceAfter < w.BalanceBefore || w.BalanceAfter-w.BalanceBefore != total {
		return false, nil
	}
	// Legacy rows have only cent fields. A partially populated precise entry
	// cannot fall back to the rounded values.
	if w.AmountUnits == 0 && w.BalanceBeforeUnits == 0 && w.BalanceAfterUnits == 0 {
		return true, nil
	}
	return w.AmountUnits == money.UnitsFromCents(total) && w.BalanceBeforeUnits >= 0 && w.BalanceAfterUnits >= w.BalanceBeforeUnits &&
		w.BalanceAfterUnits-w.BalanceBeforeUnits == w.AmountUnits &&
		w.BalanceBeforeUnits/money.UnitsPerCent == w.BalanceBefore && w.BalanceAfterUnits/money.UnitsPerCent == w.BalanceAfter, nil
}

func supplyCreditMatches(ctx context.Context, c *ent.Client, ro *ent.RechargeOrder, ref, currency string, total int64) (bool, error) {
	if ro.SupplierAccountID == 0 {
		return false, nil
	}
	a, err := c.SupplierAccount.Get(ctx, ro.SupplierAccountID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if a.OwnerUserID != ro.UserID {
		return false, nil
	}
	e, err := c.SupplierLedgerEntry.Query().Where(supplierledgerentry.AccountID(a.ID), supplierledgerentry.Reference(ref)).Only(ctx)
	if ent.IsNotFound(err) || ent.IsNotSingular(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if e.Type != "recharge" || e.SupplyOrderID != 0 || e.Currency != currency || e.Amount != total || (e.AmountUnits != 0 && e.AmountUnits != money.UnitsFromCents(total)) {
		return false, nil
	}
	return true, nil
}
