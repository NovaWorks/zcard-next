// Package checkoutguard defines the private checkout limits shared by settings,
// order creation and payment attempts.
package checkoutguard

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"github.com/go-kratos/kratos/v3/errors"
)

const (
	Group                = "security"
	EnabledKey           = "risk_enabled"
	ProxiesKey           = "checkout_trusted_proxies"
	OrderWindowKey       = "order_risk_window_minutes"
	PaymentWindowKey     = "payment_risk_window_minutes"
	PendingIPKey         = "max_pending_per_ip"
	PendingUserKey       = "max_pending_per_user"
	OrderIPKey           = "max_orders_per_ip"
	OrderUserKey         = "max_orders_per_user"
	UnpaidUserKey        = "max_unpaid_orders_per_user"
	PaymentIPKey         = "max_payments_per_ip"
	PaymentUserKey       = "max_payments_per_user"
	PaymentOrderKey      = "max_payments_per_order"
	DefaultWindowMinutes = 60
	MaxWindowMinutes     = 1440
	MaxLimit             = 10000
)

type Config struct {
	Enabled                        bool
	Proxies                        []netip.Prefix
	OrderMinutes, PaymentMinutes   int
	PendingIP, PendingUser         int
	OrderIP, OrderUser, UnpaidUser int
	PaymentIP, PaymentUser         int
	PaymentOrder                   int
}

func Keys() []string {
	return []string{EnabledKey, ProxiesKey, OrderWindowKey, PaymentWindowKey,
		PendingIPKey, PendingUserKey, OrderIPKey, OrderUserKey, UnpaidUserKey,
		PaymentIPKey, PaymentUserKey, PaymentOrderKey}
}

func Decode(values map[string]json.RawMessage) (Config, error) {
	cfg := Config{Enabled: true, OrderMinutes: DefaultWindowMinutes, PaymentMinutes: DefaultWindowMinutes}
	for key, value := range values {
		if err := cfg.set(key, value); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

func Validate(key string, value json.RawMessage) error {
	var cfg Config
	return cfg.set(key, value)
}

func (c *Config) set(key string, raw json.RawMessage) error {
	switch key {
	case EnabledKey:
		var enabled *bool
		if json.Unmarshal(raw, &enabled) != nil || enabled == nil {
			return fmt.Errorf("下单风控总开关须为布尔值")
		}
		c.Enabled = *enabled
		return nil
	case ProxiesKey:
		var list *string
		if json.Unmarshal(raw, &list) != nil || list == nil {
			return fmt.Errorf("可信代理须为 IP 或 CIDR 文本")
		}
		proxies, err := parseProxies(*list)
		if err == nil {
			c.Proxies = proxies
		}
		return err
	}

	fields := map[string]*int{
		OrderWindowKey: &c.OrderMinutes, PaymentWindowKey: &c.PaymentMinutes,
		PendingIPKey: &c.PendingIP, PendingUserKey: &c.PendingUser,
		OrderIPKey: &c.OrderIP, OrderUserKey: &c.OrderUser, UnpaidUserKey: &c.UnpaidUser,
		PaymentIPKey: &c.PaymentIP, PaymentUserKey: &c.PaymentUser, PaymentOrderKey: &c.PaymentOrder,
	}
	dest := fields[key]
	if dest == nil {
		return nil
	}
	min, max := 0, MaxLimit
	if key == OrderWindowKey || key == PaymentWindowKey {
		min, max = 1, MaxWindowMinutes
	}
	var n *int
	if json.Unmarshal(raw, &n) != nil || n == nil || *n < min || *n > max {
		return fmt.Errorf("风控数值须为 %d–%d 的整数", min, max)
	}
	*dest = *n
	return nil
}

func parseProxies(raw string) ([]netip.Prefix, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
	})
	if len(fields) > 32 {
		return nil, fmt.Errorf("可信代理最多配置 32 个 IP 或网段")
	}
	out := make([]netip.Prefix, 0, len(fields))
	for _, value := range fields {
		if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, fmt.Errorf("可信代理包含无效的 IP 或网段")
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

func Unavailable() error {
	return errors.ServiceUnavailable("checkout.RISK_UNAVAILABLE", "交易风控暂不可用，请稍后重试")
}

func IsError(err error) bool {
	reason := errors.Reason(err)
	return strings.HasPrefix(reason, "order.RISK_") ||
		strings.HasPrefix(reason, "payment.RISK_") ||
		reason == "checkout.RISK_UNAVAILABLE"
}
