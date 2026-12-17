package payment

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/paymentchannel"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/errors"
)

var mpayChannelCode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,30}$`)

func validateMPayChannel(ch *ent.PaymentChannel, cfg json.RawMessage) error {
	if !mpayChannelCode.MatchString(ch.Code) {
		return errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", "MPAY 渠道编码仅支持字母、数字、下划线和短横线")
	}
	if ch.Enabled || len(cfg) > 0 && string(cfg) != "{}" {
		if _, err := adapter.ParseMPayConfig(cfg); err != nil {
			return errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
		}
	}
	methods := parseMethods(ch)
	active := false
	seen := map[string]bool{}
	for _, m := range methods {
		if seen[m.Code] || !adapter.MPayMethod(m.Code) || m.Params["type"] != m.Code || len(m.Params) != 1 || strings.TrimSpace(m.Name) == "" {
			return errors.BadRequest("payment.METHODS_INVALID", "MPAY 支付方式须唯一，标识须与网关类型一致")
		}
		seen[m.Code] = true
		active = active || m.Enabled
	}
	if ch.Enabled && !active {
		return errors.BadRequest("payment.METHODS_INVALID", "请至少启用一种 MPAY 支付方式")
	}
	return nil
}

// Serialize credential changes with creation of the first payment. History
// keeps the original channel, including after retirement.
func (r *PaymentRepoImpl) checkMPayChange(ctx context.Context, ch *ent.PaymentChannel, raw string, enabled, setMethods bool, methods []map[string]any) error {
	next := *ch
	next.Enabled = enabled
	if setMethods {
		next.Methods = methods
	}
	cfg := r.DecryptConfig(ch)
	if raw != "" && raw != `"****"` {
		old, oldErr := adapter.ParseMPayConfig(cfg)
		cfg = json.RawMessage(raw)
		updated, err := adapter.ParseMPayConfig(cfg)
		if err != nil {
			return errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
		}
		if oldErr != nil || old != updated {
			q := data.Client(ctx, r.data).Payment.Query().Where(payment.ChannelID(ch.ID))
			if r.data.Dialect != db.SQLite {
				q.ForUpdate()
			}
			if _, err := q.First(ctx); err == nil {
				return errors.BadRequest("payment.CHANNEL_BUSY", "MPAY 已有支付记录，更换凭据请新建渠道")
			} else if !ent.IsNotFound(err) {
				return err
			}
			if oldErr == nil && old.Origin != updated.Origin && old.Key == updated.Key {
				return errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", "更换 MPAY 网关请使用新应用密钥")
			}
		}
	}
	return validateMPayChannel(&next, cfg)
}

func (r *PaymentRepoImpl) lockMPayChannel(ctx context.Context, ch *ent.PaymentChannel, method, scene string) (*ent.PaymentChannel, error) {
	c := data.Client(ctx, r.data)
	var current *ent.PaymentChannel
	var err error
	if r.data.Dialect == db.SQLite {
		current, err = c.PaymentChannel.UpdateOneID(ch.ID).AddSort(0).Save(ctx)
	} else {
		current, err = c.PaymentChannel.Query().Where(paymentchannel.ID(ch.ID)).ForUpdate().Only(ctx)
	}
	if err != nil {
		return nil, err
	}
	if current.Driver != "mpay" || current.Code != ch.Code || !current.DeletedAt.IsZero() {
		return nil, errors.BadRequest("payment.CHANNEL_CHANGED", "支付渠道已变化，请重新选择")
	}
	if err = validateMPayChannel(current, r.DecryptConfig(current)); err != nil {
		return nil, err
	}
	if err = checkPaymentUsage(current, method, scene); err != nil {
		return nil, errors.BadRequest("payment.SCENE_DISABLED", err.Error())
	}
	return current, nil
}

// Never derive the main site from the anonymous request Host. Only the tenant
// middleware's verified subsite domain may override the return origin.
func (r *PaymentRepoImpl) prepareMPay(ctx context.Context, p *ent.Payment, req *port.CreatePaymentRequest) error {
	ch, err := r.channelForPayment(ctx, p)
	if err != nil {
		return err
	}
	req.Config = r.DecryptConfig(ch)
	req.NotifyBaseURL = r.callbackURLFor(ctx, ch)
	base, _, _ := strings.Cut(req.NotifyBaseURL, "/payments/callback/")
	tenant := tenancy.FromContext(ctx)
	if tenant.SubsiteID != 0 {
		base = "https://" + strings.Split(tenant.Host, ":")[0]
	}
	path := port.RechargeReturnPath(ctx)
	if p.OrderID != 0 {
		o, err := data.Client(ctx, r.data).Order.Get(ctx, p.OrderID)
		if err != nil {
			return err
		}
		path = "/payment/" + url.PathEscape(o.OrderNo)
	}
	req.ReturnURL = base + path
	return nil
}

// Parse exactly once from the original query, before the generic epay path
// removes channel_id or merges duplicate keys.
func mpayCallbackForm(r *http.Request, body []byte, id uint64) (map[string]string, error) {
	invalid := fmt.Errorf("payment.INVALID_MPAY_CALLBACK")
	if r.Method != http.MethodGet || len(body) > 0 || len(r.URL.RawQuery) > 16384 {
		return nil, invalid
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || values.Get("channel_id") != strconv.FormatUint(id, 10) {
		return nil, invalid
	}
	form := make(map[string]string, len(values))
	for k, v := range values {
		if k == "" || len(v) != 1 || strings.ContainsAny(k, "[]&=") || !utf8.ValidString(k) || !utf8.ValidString(v[0]) {
			return nil, invalid
		}
		form[k] = v[0]
	}
	return form, nil
}

func mpayOrderMatches(p *ent.Payment, o *ent.Order) bool {
	price := pricingOf(p)
	return o.SubsiteID == p.SubsiteID && o.TotalAmount == price.Base && o.TotalUnits == price.BaseUnits
}

func matchMPayReceipt(p *ent.Payment, f CallbackFact) error {
	price := pricingOf(p)
	if p.ChannelID == 0 || p.ChannelID != f.ChannelID || p.Channel != f.Channel || p.GatewayOrderRef == "" || p.GatewayOrderRef != f.GatewayOrderRef || p.GatewayOrderRef != f.OrderNo ||
		f.ChannelOrderNo == "" || p.ChannelOrderNo != "" && p.ChannelOrderNo != f.ChannelOrderNo || !adapter.MPayMethod(f.Method) || price.Method != f.Method || (p.OrderID == 0) == (p.RechargeOrderID == 0) {
		return errors.BadRequest("payment.GATEWAY_ORDER_MISMATCH", "MPAY 支付单或支付方式不匹配")
	}
	if f.Amount <= 0 || p.Amount != f.Amount || price.Total != f.Amount || price.Base <= 0 || price.Fee != p.Fee || p.Fee < 0 ||
		price.Base != f.Amount-p.Fee || p.ChargedUnits != 0 || price.BaseCurrency != "CNY" || f.Currency != "CNY" {
		return errors.BadRequest("payment.AMOUNT_MISMATCH", "MPAY 金额或币种不匹配")
	}
	return nil
}
