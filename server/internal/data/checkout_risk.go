package data

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/risklockkey"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/go-kratos/kratos/v3/errors"
)

const checkoutRiskRetention = 24 * time.Hour

func loadCheckoutRisk(ctx context.Context, d *Data) (checkoutguard.Config, error) {
	rows, err := Client(ctx, d).Setting.Query().Where(
		setting.GroupEQ(checkoutguard.Group), setting.KeyIn(checkoutguard.Keys()...),
	).All(ctx)
	if err != nil {
		return checkoutguard.Config{}, checkoutguard.Unavailable()
	}
	values := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	cfg, err := checkoutguard.Decode(values)
	if err != nil {
		return checkoutguard.Config{}, checkoutguard.Unavailable()
	}
	return cfg, nil
}

type OrderRisk struct {
	ClientIP string
	config   checkoutguard.Config
	subsite  uint64
	user     uint64
	ip       string
}

func ResolveOrderRisk(ctx context.Context, d *Data, subsite, user uint64, peer string) (OrderRisk, error) {
	cfg, err := loadCheckoutRisk(ctx, d)
	if err != nil {
		return OrderRisk{}, err
	}
	ip := checkoutguard.ClientIP(ctx, cfg.Proxies, peer)
	return OrderRisk{ClientIP: ip, config: cfg, subsite: subsite, user: user, ip: checkoutguard.RiskIP(ip)}, nil
}

func (r OrderRisk) useUser() bool {
	return r.config.Enabled && r.user != 0 && (r.config.PendingUser > 0 || r.config.OrderUser > 0 || r.config.UnpaidUser > 0)
}

func (r OrderRisk) useIP() bool {
	return r.config.Enabled && r.ip != "" && (r.config.PendingIP > 0 || r.config.OrderIP > 0)
}

// Lock acquires the checkout subject locks before the first consistent read
// in the order transaction. The locks live until the order commits or rolls back.
func (r OrderRisk) Lock(ctx context.Context, d *Data) error {
	if r.useUser() {
		if err := lockCheckoutSubject(ctx, d, fmt.Sprintf("%d:user:%d", r.subsite, r.user)); err != nil {
			return err
		}
	}
	if r.useIP() {
		if err := lockCheckoutSubject(ctx, d, fmt.Sprintf("%d:ip:%s", r.subsite, r.ip)); err != nil {
			return err
		}
	}
	return nil
}

func lockCheckoutSubject(ctx context.Context, d *Data, subject string) error {
	key := fmt.Sprintf("checkout-order-lock:%x", sha256.Sum256([]byte(subject)))
	return Client(ctx, d).RiskLockKey.Create().SetKeyHash(key).SetFailureCount(0).
		SetExpiresAt(time.Now().UTC().Add(checkoutRiskRetention)).
		OnConflictColumns(risklockkey.FieldKeyHash).UpdateExpiresAt().Exec(ctx)
}

// Check counts committed payable orders after the subject locks have been taken.
// Cancellation frees a pending slot, but still counts toward the rolling rate.
func (r OrderRisk) Check(ctx context.Context, d *Data) error {
	if !r.useUser() && !r.useIP() {
		return nil
	}
	now := time.Now().UTC()
	base := Client(ctx, d).Order.Query().Where(order.SubsiteIDEQ(r.subsite),
		order.Or(order.TotalAmountGT(0), order.TotalUnitsGT(0)))
	pending := []predicate.Order{order.StatusEQ(order.StatusPendingPayment), order.ExpiredAtGT(now)}
	window := order.CreatedAtGT(now.Add(-time.Duration(r.config.OrderMinutes) * time.Minute))
	for _, rule := range []struct {
		active bool
		limit  int
		reason string
		text   string
		filter []predicate.Order
	}{
		{r.useUser(), r.config.PendingUser, "order.RISK_PENDING_USER", "此账号的待付款订单已达上限，请先支付或取消已有订单", append([]predicate.Order{order.UserIDEQ(r.user)}, pending...)},
		{r.useIP(), r.config.PendingIP, "order.RISK_PENDING_IP", "此网络的待付款订单已达上限，请先处理已有订单", append([]predicate.Order{order.RiskIPEQ(r.ip)}, pending...)},
		{r.useUser(), r.config.OrderUser, "order.RISK_ORDER_USER", "此账号下单过于频繁，请稍后重试", []predicate.Order{order.UserIDEQ(r.user), window}},
		{r.useIP(), r.config.OrderIP, "order.RISK_ORDER_IP", "此网络下单过于频繁，请稍后重试", []predicate.Order{order.RiskIPEQ(r.ip), window}},
		{r.useUser(), r.config.UnpaidUser, "order.RISK_UNPAID_USER", "此账号近期未付款关闭的订单过多，请稍后重试", []predicate.Order{order.UserIDEQ(r.user), order.StatusIn(order.StatusCanceled, order.StatusExpired), order.ClosedAtGT(now.Add(-time.Duration(r.config.OrderMinutes) * time.Minute)), order.PaidAtIsNil()}},
	} {
		if rule.active && rule.limit > 0 {
			n, err := base.Clone().Where(rule.filter...).Count(ctx)
			if err != nil {
				return checkoutguard.Unavailable()
			}
			if n >= rule.limit {
				return errors.New(429, rule.reason, rule.text)
			}
		}
	}
	return nil
}

// AdmitOrderPayment must run inside the payment creation transaction, after
// checking for a reusable payment. Both online payment paths already acquire
// the currency configuration lock before reading, serializing these counts.
func AdmitOrderPayment(ctx context.Context, d *Data, o *ent.Order, reference string) error {
	if o.TotalAmount <= 0 && o.TotalUnits <= 0 {
		return nil
	}
	cfg, err := loadCheckoutRisk(ctx, d)
	if err != nil || !cfg.Enabled {
		return err
	}
	client := Client(ctx, d)
	now := time.Now().UTC()
	since := now.Add(-time.Duration(cfg.PaymentMinutes) * time.Minute)
	attempts := client.Payment.Query().Where(payment.SubsiteIDEQ(o.SubsiteID),
		payment.DriverSnapshotNEQ("wallet"),
		payment.Or(payment.DriverSnapshotNEQ(""), payment.ChannelNotIn("wallet", "balance")))
	if cfg.PaymentOrder > 0 {
		n, err := attempts.Clone().Where(payment.OrderIDEQ(o.ID)).Count(ctx)
		if err != nil {
			return checkoutguard.Unavailable()
		}
		if n >= cfg.PaymentOrder {
			return errors.New(429, "payment.RISK_ORDER_LIMIT", "此订单发起在线支付的次数已达上限，请继续使用已有支付单或联系店家")
		}
	}
	if cfg.PaymentUser > 0 && o.UserID != 0 {
		n, err := attempts.Clone().Where(payment.CreatedAtGT(since), payment.HasOrderWith(order.UserIDEQ(o.UserID))).Count(ctx)
		if err != nil {
			return checkoutguard.Unavailable()
		}
		if n >= cfg.PaymentUser {
			return errors.New(429, "payment.RISK_ACCOUNT_LIMIT", "此账号发起在线支付过于频繁，请稍后重试")
		}
	}
	ip := checkoutguard.RiskIP(checkoutguard.ClientIP(ctx, cfg.Proxies, ""))
	if cfg.PaymentIP == 0 || ip == "" {
		return nil
	}
	subject := fmt.Sprintf("%d:%s", o.SubsiteID, ip)
	prefix := fmt.Sprintf("checkout-pay:%x:", sha256.Sum256([]byte(subject)))
	n, err := client.RiskLockKey.Query().Where(risklockkey.KeyHashHasPrefix(prefix), risklockkey.CreatedAtGT(since)).Count(ctx)
	if err != nil {
		return checkoutguard.Unavailable()
	}
	if n >= cfg.PaymentIP {
		return errors.New(429, "payment.RISK_IP_LIMIT", "此网络发起在线支付过于频繁，请稍后重试")
	}
	// The payment and this IP event commit together. The existing risk-key sweep
	// purges expired rows without retaining raw addresses.
	if err := client.RiskLockKey.Create().SetKeyHash(prefix + reference).
		SetFailureCount(0).SetExpiresAt(now.Add(checkoutRiskRetention)).Exec(ctx); err != nil {
		return checkoutguard.Unavailable()
	}
	return nil
}
