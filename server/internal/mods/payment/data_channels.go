package payment

// 渠道管理 + 回调管线 + 退款 v1（ 核心交易支付）。
//
// 渠道凭据 AES-256-GCM 加密存储（ZCARD_DATA_KEY），解密失败降级为空——列表绝不 500。
// 回调管线：四重校验（渠道/单号/金额/币种）→ 幂等三层 → markPaid → 事务后事件。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/paymentchannel"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/rechargeorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	orderport "github.com/NovaWorks/zcard-next/server/internal/mods/order/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/currencyunit"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	settingsport "github.com/NovaWorks/zcard-next/server/internal/mods/settings/port"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/shopspring/decimal"
)

// PaymentRepoImpl 支付仓储。
type PaymentRepoImpl struct {
	data               *data.Data
	Cipher             *crypto.Box // ZCARD_DATA_KEY
	cardPurchaseCipher cardPurchaseCipher
	upstreamStockGate  orderport.UpstreamStockGate
	reg                *Registry // 渠道 adapter 注册表
	// 回调管线依赖（wire 注入， 破环点）：
	lifecycle orderport.OrderLifecycle    // 订单型回调 → 状态机推进 + order.paid 事件（同事务）
	wallet    walletport.Wallet           // 余额支付扣款 / 充值到账入账（通道 B 同事务）
	points    walletport.Points           // 充值赠送积分（积分账本；nil = 未装配跳过）
	outbox    events.Writer               // recharge.succeeded 等事件
	currency  settingsport.CurrencyReader // 币种快照换算（；nil = 同币直收）
	settings  settingsport.Provider       // site/url 等（ 回调地址拼接；nil = 相对路径）
	supplier  port.SupplierRecharger      // target=supply 充值入账（供货账户余额；nil = 未装配跳过）
}

// NewPaymentRepoImpl 构造。
func NewPaymentRepoImpl(d *data.Data, box *crypto.Box, reg *Registry, lifecycle orderport.OrderLifecycle, wallet walletport.Wallet, points walletport.Points, outbox events.Writer, currency settingsport.CurrencyReader, settings settingsport.Provider, supplier port.SupplierRecharger) *PaymentRepoImpl {
	return &PaymentRepoImpl{data: d, Cipher: box, reg: reg, lifecycle: lifecycle, wallet: wallet, points: points, outbox: outbox, currency: currency, settings: settings, supplier: supplier}
}

// ChargeSnapshot freezes the exchange rate and provider unit before any gateway request.
// Display precision never participates in charging or callback settlement.
type ChargeSnapshot struct {
	Units     int64
	Currency  string
	Rate      float64
	Precision int32
}

func chargeUnits(amount money.Cents, rate decimal.Decimal, unit currencyunit.ChargeUnit) (int64, error) {
	if amount <= 0 || !rate.IsPositive() || unit.Step <= 0 {
		return 0, fmt.Errorf("payment.INVALID_CHARGE_AMOUNT")
	}
	d := decimal.NewFromInt(int64(amount)).Shift(-2).Mul(rate).Shift(unit.Precision).
		Div(decimal.NewFromInt(unit.Step)).Round(0).Mul(decimal.NewFromInt(unit.Step))
	if !d.IsPositive() || d.GreaterThan(decimal.NewFromInt(1<<63-1)) {
		return 0, fmt.Errorf("payment.INVALID_CHARGE_AMOUNT: 换算金额过小或超出范围")
	}
	return d.IntPart(), nil
}

func (r *PaymentRepoImpl) computeCharge(ctx context.Context, driver string, cfg json.RawMessage, amount money.Cents) (ChargeSnapshot, error) {
	base, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return ChargeSnapshot{}, err
	}
	return r.computeChargeWithBase(ctx, driver, cfg, amount, base)
}

// The pricing snapshot and the gateway conversion must share the same base.
func (r *PaymentRepoImpl) computeChargeWithBase(ctx context.Context, driver string, cfg json.RawMessage, amount money.Cents, base string) (ChargeSnapshot, error) {
	target, err := chargeCurrency(driver, cfg, base)
	if err != nil {
		return ChargeSnapshot{}, err
	}
	// Preserve the legacy representation for CNY channels and old callbacks.
	if base == "CNY" && target == "CNY" {
		return ChargeSnapshot{}, nil
	}
	unit, err := currencyunit.CurrencyChargeUnit(driver, target)
	if err != nil {
		return ChargeSnapshot{}, err
	}
	rate := decimal.NewFromInt(1)
	if target != base {
		if r.currency == nil {
			return ChargeSnapshot{}, fmt.Errorf("payment.CURRENCY_MISSING: 未配置币种 %s", target)
		}
		rateStr, _, e := r.currency.CurrencyByCode(ctx, target)
		if e != nil {
			return ChargeSnapshot{}, fmt.Errorf("payment.CURRENCY_MISSING: 未配置币种 %s", target)
		}
		rate, err = decimal.NewFromString(rateStr)
		if err != nil || !rate.IsPositive() {
			return ChargeSnapshot{}, fmt.Errorf("payment.INVALID_EXCHANGE_RATE")
		}
	}
	rate = rate.Round(8)
	rf, _ := rate.Float64()
	if !rate.IsPositive() || rate.GreaterThan(decimal.RequireFromString("999999999999.99999999")) {
		return ChargeSnapshot{}, fmt.Errorf("payment.INVALID_EXCHANGE_RATE")
	}
	rate = decimal.NewFromFloat(rf).Round(8)
	units, err := chargeUnits(amount, rate, unit)
	if err != nil {
		return ChargeSnapshot{}, err
	}
	return ChargeSnapshot{Units: units, Currency: target, Rate: rf, Precision: unit.Precision}, nil
}

func usableChargeRate(value string) bool {
	rate, err := decimal.NewFromString(value)
	return err == nil && rate.Round(8).IsPositive() && rate.Round(8).LessThanOrEqual(decimal.RequireFromString("999999999999.99999999"))
}

// CNY-only drivers must never interpret an AUD base amount as yuan. Multi-currency
// drivers receive an explicit charge snapshot even for a same-currency AUD charge.
func chargeCurrency(driver string, cfg json.RawMessage, base string) (string, error) {
	var probe struct {
		TargetCurrency string `json:"target_currency"`
		Currency       string `json:"currency"`
	}
	if err := json.Unmarshal(cfg, &probe); err != nil {
		return "", fmt.Errorf("payment.CHANNEL_CONFIG_INVALID: %w", err)
	}
	target := strings.ToUpper(strings.TrimSpace(probe.TargetCurrency))
	switch driver {
	case "wallet":
		return base, nil
	case "mpay":
		c, err := adapter.ParseMPayConfig(cfg)
		if err != nil {
			return "", err
		}
		if base != "CNY" && c.FX != "convert" {
			return "", fmt.Errorf("payment.CURRENCY_UNSUPPORTED: MPAY 未开启外币订单换算")
		}
		return "CNY", nil
	case "upay":
		if (base != "CNY" && base != "USD") || (target != "" && target != "CNY") {
			return "", fmt.Errorf("payment.CURRENCY_UNSUPPORTED: UPAY PRO 只能按人民币报价")
		}
		return "CNY", nil
	case "stripe", "paypal":
		if target == "" {
			target = base
		}
		if _, err := currencyunit.CurrencyChargeUnit(driver, target); err != nil {
			return "", err
		}
	case "epusdt":
		fiat := strings.ToUpper(strings.TrimSpace(probe.Currency))
		if fiat == "" {
			fiat = "CNY"
		}
		if target != "" && target != fiat {
			return "", fmt.Errorf("payment.CHANNEL_CONFIG_INVALID: GMPay 请使用 currency 配置法币")
		}
		target = fiat
		if _, err := currencyunit.CurrencyChargeUnit(driver, target); err != nil {
			return "", err
		}
	default:
		if base != "CNY" || (target != "" && target != "CNY") {
			return "", fmt.Errorf("payment.CURRENCY_UNSUPPORTED: %s 不支持基础货币 %s", driver, base)
		}
		target = "CNY"
	}
	if base == "USD" && (target != "USD" || driver == "epusdt") {
		return "", fmt.Errorf("payment.CURRENCY_UNSUPPORTED: USD 账本须使用美元实收渠道")
	}
	return target, nil
}

func (r *PaymentRepoImpl) snapshotCharge(ctx context.Context, paymentID uint64, snap ChargeSnapshot) error {
	if snap.Units == 0 {
		return nil
	}
	_, err := data.Client(ctx, r.data).Payment.UpdateOneID(paymentID).
		SetChargedUnits(snap.Units).SetChargedCurrency(snap.Currency).
		SetExchangeRate(snap.Rate).SetChargedPrecision(snap.Precision).Save(ctx)
	return err
}

// callbackPrecision never consults current display settings. For legacy rows,
// infer only when the original authoritative amount/rate reproduces the exact
// stored provider units; otherwise retain the payment for manual review.
func (r *PaymentRepoImpl) callbackPrecision(ctx context.Context, p *ent.Payment) (int32, bool) {
	if p.ChargedPrecision >= 0 {
		return p.ChargedPrecision, p.ChargedPrecision <= 3
	}
	driver := r.snapshotDriver(ctx, p)
	unit, err := currencyunit.CurrencyChargeUnit(driver, p.ChargedCurrency)
	if err != nil {
		return -1, false
	}
	units, err := chargeUnits(money.Cents(p.Amount), decimal.NewFromFloat(p.ExchangeRate), unit)
	if err == nil && units == p.ChargedUnits {
		return unit.Precision, true
	}
	// Before the fix, PayPal strings/callbacks always used two decimals, even
	// for JPY/HUF/TWD. Recover that legacy scale only when the snapshot matches.
	if driver == "paypal" && unit.Precision == 0 {
		legacy := currencyunit.ChargeUnit{Precision: 2, Step: 100}
		units, err = chargeUnits(money.Cents(p.Amount), decimal.NewFromFloat(p.ExchangeRate), legacy)
		if err == nil && units == p.ChargedUnits {
			return 2, true
		}
	}
	return unit.Precision, false
}

func (r *PaymentRepoImpl) snapshotDriver(ctx context.Context, p *ent.Payment) string {
	if p.DriverSnapshot != "" {
		return p.DriverSnapshot
	}
	if ch, err := r.channelForPayment(ctx, p); err == nil {
		return ch.Driver
	}
	return ""
}

// ── 渠道管理（）────────────────────────────────────────────

// ListChannels 渠道列表（凭据脱敏）。
func (r *PaymentRepoImpl) ListChannels(ctx context.Context) ([]*ent.PaymentChannel, error) {
	return data.Client(ctx, r.data).PaymentChannel.Query().
		Where(paymentchannel.DeletedAtIsNil()).
		Order(ent.Asc(paymentchannel.FieldSort), ent.Asc(paymentchannel.FieldID)).
		All(ctx)
}

// ChannelMethod 支付方式（收银台顾客看到的选项；params 承载网关路由参数）。
type ChannelMethod struct {
	ChannelUsage
	Code                 string            `json:"code"`
	Name                 string            `json:"name"`
	Icon                 string            `json:"icon,omitempty"`
	Enabled              bool              `json:"enabled"`
	Params               map[string]string `json:"params,omitempty"`
	Recommended          bool              `json:"recommended,omitempty"`
	RecommendLabel       string            `json:"recommend_label,omitempty"`
	RecommendDescription string            `json:"recommend_description,omitempty"`
}

// parseMethods 渠道方式列表解析（methods JSON 空 → nil = 单方式渠道旧语义）。
func parseMethods(ch *ent.PaymentChannel) []ChannelMethod {
	if len(ch.Methods) == 0 {
		return nil
	}
	b, err := json.Marshal(ch.Methods)
	if err != nil {
		return nil
	}
	var out []ChannelMethod
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// methodsJSON 校验并归一化方式列表 JSON（空串 → nil）。
func methodsJSON(raw string) ([]map[string]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var ms []ChannelMethod
	if err := json.Unmarshal([]byte(raw), &ms); err != nil {
		return nil, fmt.Errorf("payment.METHODS_INVALID: 支付方式列表格式错误: %w", err)
	}
	seen := map[string]bool{}
	for _, m := range ms {
		if err := validateRecommendation(m.RecommendLabel, m.RecommendDescription); err != nil {
			return nil, err
		}
		if seen[m.Code] {
			return nil, fmt.Errorf("payment.METHODS_INVALID: 支付方式标识不能重复")
		}
		seen[m.Code] = true
		if m.Code == "" || m.Name == "" {
			return nil, fmt.Errorf("payment.METHODS_INVALID: 方式的 code/name 必填")
		}
	}
	b, _ := json.Marshal(ms)
	var out []map[string]any
	_ = json.Unmarshal(b, &out)
	return out, nil
}

func (r *PaymentRepoImpl) createChannel(ctx context.Context, name, code, driver, configJSON string, fee int64, feeType string, enabled bool, sort int32, icon string, methods []map[string]any, usage ...ChannelUsage) (*ent.PaymentChannel, error) {
	if isNativeCryptoDriver(driver) && len(methods) > 0 {
		return nil, fmt.Errorf("payment.METHODS_INVALID: 此渠道不支持本地支付方式列表，请在渠道参数中配置币种与网络")
	}
	if driver == "mpay" {
		if err := validateMPayChannel(&ent.PaymentChannel{Code: code, Methods: methods, Enabled: enabled}, json.RawMessage(configJSON)); err != nil {
			return nil, err
		}
	}
	// Keep retired channel identities and encryption AAD for historical callbacks.
	if isNativeCryptoDriver(driver) || driver == "mpay" {
		c := data.Client(ctx, r.data)
		reserved, err := c.PaymentChannel.Query().Where(paymentchannel.SubsiteID(0), paymentchannel.Code(code), paymentchannel.DeletedAtNotNil()).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if reserved {
			base := code
			for n := 2; ; n++ {
				suffix := fmt.Sprintf("-%d", n)
				code = base[:min(len(base), 30-len(suffix))] + suffix
				exists, err := c.PaymentChannel.Query().Where(paymentchannel.SubsiteID(0), paymentchannel.Code(code)).Exist(ctx)
				if err != nil {
					return nil, err
				}
				if !exists {
					break
				}
			}
		}
	}
	enc, err := r.Cipher.Seal([]byte(configJSON), []byte("payment_channel:"+code))
	if err != nil {
		return nil, fmt.Errorf("payment: 凭据加密失败: %w", err)
	}
	q := data.Client(ctx, r.data).PaymentChannel.Create().
		SetName(name).
		SetCode(code).
		SetDriver(driver).
		SetConfig(enc).
		SetFee(fee).
		SetFeeType(paymentchannel.FeeType(feeType)).
		SetEnabled(enabled).
		SetSort(sort).
		SetIcon(icon)
	if len(usage) > 0 {
		q.SetNillableAllowPurchase(usage[0].AllowPurchase).SetNillableAllowMemberRecharge(usage[0].AllowMemberRecharge).SetNillableAllowSupplyRecharge(usage[0].AllowSupplyRecharge)
	}
	if methods != nil {
		q = q.SetMethods(methods)
	}
	return q.Save(ctx)
}

// CreateChannel 创建渠道（凭据加密入库；methodsJSON=支付方式列表）。
func (r *PaymentRepoImpl) CreateChannel(ctx context.Context, name, code, driver, configJSON string, fee int64, feeType string, enabled bool, sort int32, icon string, methods []map[string]any, usage ...ChannelUsage) (out *ent.PaymentChannel, err error) {
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		var e error
		out, e = r.createChannel(ctx, name, code, driver, configJSON, fee, feeType, enabled, sort, icon, methods, usage...)
		return e
	})
	return out, err
}

// UpdateChannel 更新渠道（config_json=**** 跳过凭据修改；feeType 空=不修改；
// setIcon/setMethods=false 保持原值——proto optional 语义）。
func (r *PaymentRepoImpl) UpdateChannel(ctx context.Context, id uint64, name, configJSON string, fee int64, feeType string, enabled bool, sort int32, setIcon bool, icon string, setMethods bool, methods []map[string]any, usage ...ChannelUsage) (*ent.PaymentChannel, error) {
	var result *ent.PaymentChannel
	err := data.CurrencyTx(ctx, r.data, func(txCtx context.Context) error {
		ch, err := data.Client(txCtx, r.data).PaymentChannel.UpdateOneID(id).AddSort(0).Save(txCtx)
		if err != nil {
			return err
		}
		if !ch.DeletedAt.IsZero() {
			return fmt.Errorf("payment.CHANNEL_DELETED: 渠道已删除，请新建渠道")
		}
		if ch.Driver == "mpay" {
			if err := r.checkMPayChange(txCtx, ch, configJSON, enabled, setMethods, methods); err != nil {
				return err
			}
		}
		result, err = r.updateChannel(txCtx, id, name, configJSON, fee, feeType, enabled, sort, setIcon, icon, setMethods, methods, usage...)
		return err
	})
	return result, err
}

func (r *PaymentRepoImpl) updateChannel(ctx context.Context, id uint64, name, configJSON string, fee int64, feeType string, enabled bool, sort int32, setIcon bool, icon string, setMethods bool, methods []map[string]any, usage ...ChannelUsage) (*ent.PaymentChannel, error) {
	if setMethods && len(methods) > 0 {
		ch, err := data.Client(ctx, r.data).PaymentChannel.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if isNativeCryptoDriver(ch.Driver) {
			return nil, fmt.Errorf("payment.METHODS_INVALID: 此渠道不支持本地支付方式列表，请在渠道参数中配置币种与网络")
		}
	}
	q := data.Client(ctx, r.data).PaymentChannel.UpdateOneID(id)
	if len(usage) > 0 {
		q.SetNillableAllowPurchase(usage[0].AllowPurchase).SetNillableAllowMemberRecharge(usage[0].AllowMemberRecharge).SetNillableAllowSupplyRecharge(usage[0].AllowSupplyRecharge)
	}
	if name != "" {
		q.SetName(name)
	}
	if configJSON != "" && configJSON != `"****"` {
		ch, err := data.Client(ctx, r.data).PaymentChannel.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := r.checkBepusdtConfigChange(ctx, ch, configJSON); err != nil {
			return nil, err
		}
		enc, err := r.Cipher.Seal([]byte(configJSON), []byte("payment_channel:"+ch.Code))
		if err != nil {
			return nil, err
		}
		q.SetConfig(enc)
	}
	if fee >= 0 {
		q.SetFee(fee)
	}
	if feeType != "" {
		q.SetFeeType(paymentchannel.FeeType(feeType))
	}
	q.SetEnabled(enabled)
	if sort >= 0 {
		q.SetSort(sort)
	}
	if setIcon {
		q.SetIcon(icon)
	}
	if setMethods {
		if methods != nil {
			q.SetMethods(methods)
		} else {
			q.ClearMethods()
		}
	}
	return q.Save(ctx)
}

// DeleteChannel 删除渠道。
func (r *PaymentRepoImpl) DeleteChannel(ctx context.Context, id uint64) error {
	return data.Tx(ctx, r.data, func(txCtx context.Context) error {
		c := data.Client(txCtx, r.data)
		ch, err := c.PaymentChannel.UpdateOneID(id).AddSort(0).Save(txCtx)
		if err != nil {
			return err
		}
		if isNativeCryptoDriver(ch.Driver) || ch.Driver == "mpay" {
			if !ch.DeletedAt.IsZero() {
				return nil
			}
			if ch.Enabled {
				return fmt.Errorf("payment.CHANNEL_ENABLED: 请先停用渠道再删除")
			}
			// Keep the original identity and encrypted credentials for late callbacks.
			_, err = c.PaymentChannel.UpdateOneID(id).SetDeletedAt(time.Now().UTC()).Save(txCtx)
			return err
		}
		return c.PaymentChannel.DeleteOneID(id).Exec(txCtx)
	})
}

// DecryptConfig 解密凭据（失败降级为空，铁律 5）。
func (r *PaymentRepoImpl) DecryptConfig(ch *ent.PaymentChannel) json.RawMessage {
	if r.Cipher == nil {
		return json.RawMessage("{}")
	}
	plain, err := r.Cipher.Open(ch.Config, []byte("payment_channel:"+ch.Code))
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(plain)
}

// CallbackURL 渠道回调地址（站点 URL 拼接；site/url 未配置回落相对路径——
// ：admin 配置面板展示复制，填到支付平台 webhook/notify 配置）。
func (r *PaymentRepoImpl) CallbackURL(ctx context.Context, code string) string {
	base := ""
	if r.settings != nil {
		if raw, err := r.settings.Get(ctx, "site", "url"); err == nil && len(raw) > 2 {
			var v string
			if json.Unmarshal(raw, &v) == nil {
				base = strings.TrimRight(strings.TrimSpace(v), "/")
				// 站点设置允许裸域名；先补协议，避免 absolutePayURL 将域名
				// 当作相对路径再次拼接到请求 Host 后。
				if strings.HasPrefix(base, "//") {
					base = "https:" + base
				} else if base != "" && !strings.Contains(base, "://") {
					base = "https://" + base
				}
			}
		}
	}
	return base + "/payments/callback/" + code
}

// ConfiguredFields 已配置字段名列表（解密后统计非空值——仅名不显值，脱敏；
// admin 前端「已配置」状态判定 + 敏感字段编辑时留空不覆盖）。
func (r *PaymentRepoImpl) ConfiguredFields(ch *ent.PaymentChannel) []string {
	cfg := r.DecryptConfig(ch)
	if len(cfg) == 0 || string(cfg) == "{}" {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(cfg, &m) != nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		var sv string
		if json.Unmarshal(v, &sv) == nil {
			if strings.TrimSpace(sv) != "" {
				out = append(out, k)
			}
			continue
		}
		// 数组值（多选字段 token/network）：非空数组算已配置
		var arr []json.RawMessage
		if json.Unmarshal(v, &arr) == nil && len(arr) > 0 {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ── 支付单（）────────────────────────────────────────────

// CreatePayment 创建支付单。
func (r *PaymentRepoImpl) CreatePayment(ctx context.Context, orderID uint64, channel string, amount int64, idemKey string, methods ...string) (*ent.Payment, error) {
	if preflight, ok := r.lifecycle.(interface {
		ValidateSMSPayment(context.Context, uint64) error
	}); ok {
		if err := preflight.ValidateSMSPayment(ctx, orderID); err != nil {
			return nil, err
		}
	}
	if preflight, ok := r.lifecycle.(interface {
		ValidateSocialPayment(context.Context, uint64) error
	}); ok {
		if err := preflight.ValidateSocialPayment(ctx, orderID); err != nil {
			return nil, err
		}
	}
	var result *ent.Payment
	err := data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		client := data.Client(ctx, r.data)
		o, err := client.Order.Get(ctx, orderID)
		if err != nil {
			return err
		}
		if err := r.validateOrderCurrency(ctx, o); err != nil {
			return err
		}
		now := time.Now().UTC()
		if o.Status != order.StatusPendingPayment || o.ExpiredAt.IsZero() || !now.Before(o.ExpiredAt) || o.ExpiryReview {
			return fmt.Errorf("payment.ORDER_EXPIRED: 订单已过期或待核对，请重新下单")
		}
		ch, err := resolveChannel(ctx, r.data, o.SubsiteID, channel)
		if err != nil {
			return err
		}
		if e := data.ValidateSMSPayment(ctx, client, o.ID); e != nil {
			return e
		}
		hasSMS, e := data.HasSMSOrder(ctx, client, o.ID)
		if e != nil {
			return e
		}
		if hasSMS && (ch.Driver != "wallet" || !data.SMSSalesEnabled() || o.UserID == 0 || o.BaseCurrency != "CNY" || ch.Fee != 0) {
			return fmt.Errorf("payment.SMS_WALLET_ONLY: 接码仅支持会员余额付款，请确认销售已启用")
		}
		hasSocial, socialErr := data.HasSocialOrder(ctx, client, o.ID)
		if socialErr != nil {
			return socialErr
		}
		if hasSocial && !money.SupplySettlementCurrency(o.BaseCurrency) {
			return fmt.Errorf("payment.SOCIAL_CURRENCY_UNSUPPORTED: 服务购买仅支持 CNY 或 USD")
		}
		if hasSocial && ch.Driver == "wallet" && (o.UserID == 0 || ch.Fee != 0) {
			return fmt.Errorf("payment.SOCIAL_WALLET_ONLY: 服务余额支付需登录，且通道须免手续费")
		}
		if !ch.Enabled {
			return fmt.Errorf("payment.CHANNEL_DISABLED")
		}
		// Serialize attempt creation against cancellation/settlement without keeping a
		// transaction open during the external gateway request.
		n, err := client.Order.Update().Where(order.ID(o.ID), order.StatusEQ(order.StatusPendingPayment), order.VersionEQ(o.Version), order.ExpiredAtGT(now)).SetVersion(o.Version + 1).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("payment.ORDER_CHANGED")
		}
		method := ""
		if len(methods) > 0 {
			method = methods[0]
		}
		if ch.Driver == "mpay" {
			ch, err = r.lockMPayChannel(ctx, ch, method, scenePurchase)
			if err != nil {
				return err
			}
		}
		price, err := r.price(ctx, ch, o.TotalAmount, method)
		if err == nil {
			price, err = r.preciseOrderPricing(ch, o, price)
		}
		if err != nil {
			return err
		}
		if price.BaseCurrency != orderBaseCurrency(o) {
			return fmt.Errorf("payment.CURRENCY_MISMATCH: 订单支付币种已变更，请重新下单")
		}
		if err = checkCheckoutQuote(ctx, ch, price, o.OrderNo); err != nil {
			return err
		}
		if port.QuoteKey(ctx) != "" {
			candidates, e := client.Payment.Query().Where(payment.OrderID(o.ID), payment.ChannelID(ch.ID), payment.StatusEQ(payment.StatusPending)).Order(ent.Desc(payment.FieldID)).All(ctx)
			if e != nil {
				return e
			}
			for _, prev := range candidates {
				if prev.GatewayOrderRef != "" && len(prev.PricingSnapshot) > 0 && pricingOf(prev) == price {
					result = prev
					return nil
				}
			}
		}
		ref, err := bepusdtNonce()
		if err != nil {
			return err
		}
		if ch.Driver != "wallet" {
			if err := data.AdmitOrderPayment(ctx, r.data, o, ref[:30]); err != nil {
				return err
			}
		}
		result, err = client.Payment.Create().SetPricingSnapshot(pricingJSON(price)).SetFee(price.Fee).SetGatewayOrderRef("ZP" + ref[:30]).SetOrderID(orderID).SetSubsiteID(o.SubsiteID).SetChannel(channel).SetChannelID(ch.ID).SetDriverSnapshot(ch.Driver).SetExpiresAt(o.ExpiredAt).SetAmount(price.Total).SetAmountUnits(price.TotalUnits).SetChargedUnits(price.Charge.Units).SetChargedCurrency(price.Charge.Currency).SetChargedPrecision(price.Charge.Precision).SetExchangeRate(price.Charge.Rate).SetStatus(payment.StatusPending).SetIdempotencyKey(idemKey).Save(ctx)
		return err
	})
	return result, err
}

// CreateRechargePayment 充值支付单（RechargePayer 端口实现）：
// 建单（关联 recharge_order_id）→ 渠道发起（金额=服务端落库值）→ 返回跳转信息。
func (r *PaymentRepoImpl) CreateRechargePayment(ctx context.Context, rechargeOrderID uint64, channel, method string, amount money.Cents) (*port.RechargePaymentInfo, error) {
	client := data.Client(ctx, r.data)
	ro, err := client.RechargeOrder.Get(ctx, rechargeOrderID)
	if err != nil {
		return nil, fmt.Errorf("payment.RECHARGE_NOT_FOUND")
	}
	base, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return nil, err
	}
	if ro.BaseCurrency != "" && ro.BaseCurrency != base {
		return nil, fmt.Errorf("payment.CURRENCY_MISMATCH: 充值单币种已变更，请重新下单")
	}
	ch, err := resolveChannel(ctx, r.data, 0, channel)
	if ent.IsNotFound(err) {
		return nil, fmt.Errorf("payment.CHANNEL_NOT_FOUND")
	}
	if err != nil {
		return nil, err
	}
	if !ch.Enabled {
		return nil, fmt.Errorf("payment.CHANNEL_DISABLED")
	}
	if ch.Driver == "wallet" {
		return nil, fmt.Errorf("payment.RECHARGE_CHANNEL_INVALID: 充值不支持余额渠道")
	}
	scene := sceneMemberRecharge
	if ro.Target == rechargeorder.TargetSupply {
		scene = sceneSupplyRecharge
	}
	if err := r.checkPaymentUsage(ch, method, scene); err != nil {
		return nil, err
	}
	// 方式级路由（与订单支付同口径）：多方式渠道 method 必填且须在启用列表内
	var methodCode string
	var methodParams map[string]string
	if ms := parseMethods(ch); len(ms) > 0 {
		for _, m := range ms {
			if m.Enabled && m.Code == method {
				methodCode, methodParams = m.Code, m.Params
				break
			}
		}
		if methodCode == "" {
			return nil, fmt.Errorf("payment.METHOD_INVALID: 请选择该渠道支持的支付方式")
		}
	}
	if isNativeCryptoDriver(ch.Driver) {
		return r.createBepusdtPayment(ctx, ch.ID, 0, ro.ID, method)
	}
	var price paymentPricing
	var p *ent.Payment
	err = data.CurrencyTx(ctx, r.data, func(ctx context.Context) error {
		if ch.Driver == "mpay" {
			ch, err = r.lockMPayChannel(ctx, ch, method, scene)
			if err != nil {
				return err
			}
		}
		price, err = r.price(ctx, ch, ro.Amount, method)
		if err != nil {
			return err
		}
		if price.BaseCurrency != base {
			return fmt.Errorf("payment.CURRENCY_MISMATCH: 充值支付币种已变更，请重新下单")
		}
		if err = checkCheckoutQuote(ctx, ch, price, scene); err != nil {
			return err
		}
		ref, err := bepusdtNonce()
		if err != nil {
			return err
		}
		p, err = data.Client(ctx, r.data).Payment.Create().SetPricingSnapshot(pricingJSON(price)).SetFee(price.Fee).SetGatewayOrderRef("ZP" + ref[:30]).
			SetChargedUnits(price.Charge.Units).SetChargedCurrency(price.Charge.Currency).SetChargedPrecision(price.Charge.Precision).SetExchangeRate(price.Charge.Rate).
			SetRechargeOrderID(ro.ID).
			SetSubsiteID(0).SetChannelID(ch.ID).SetDriverSnapshot(ch.Driver).
			SetChannel(channel).
			SetAmount(price.Total).
			SetStatus(payment.StatusPending).
			Save(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	provider, err := r.reg.Provider(ch.Driver)
	if err != nil {
		return nil, fmt.Errorf("payment.CHANNEL_UNSUPPORTED: %w", err)
	}
	cfg := r.DecryptConfig(ch)
	if err := provider.ValidateConfig(cfg); err != nil {
		return nil, fmt.Errorf("payment.CHANNEL_CONFIG_INVALID: %w", err)
	}
	if ch.Driver == "mpay" && scene == sceneSupplyRecharge {
		ctx = port.WithRechargeReturnPath(ctx, "/member?tab=supplier")
	}
	snap := price.Charge
	// 回跳/回调绝对化（同订单支付口径）：return 回充值 tab（调用方可经
	// port.WithRechargeReturnPath 指定同站相对路径）——曾不传，
	// 网关回跳空地址即 404；notify 走 site/url 或请求 Host
	info, err := r.dispatchPayment(ctx, p, provider, port.CreatePaymentRequest{
		OrderNo: p.GatewayOrderRef, GatewayOrderRef: p.GatewayOrderRef,
		Channel:      channel,
		Amount:       money.Cents(p.Amount),
		Subject:      "余额充值",
		ChargedUnits: snap.Units, ChargedCurrency: snap.Currency,
		ReturnURL:     absolutePayURL(ctx, port.RechargeReturnPath(ctx)),
		NotifyBaseURL: absolutePayURL(ctx, r.callbackURLFor(ctx, ch)),
		Config:        cfg,
		MethodCode:    methodCode, MethodParams: methodParams,
	})
	if err != nil {
		return nil, fmt.Errorf("payment.CREATE_FAILED: %w", err)
	}
	return &port.RechargePaymentInfo{
		PaymentID: p.ID, Type: info.Type, Payload: string(info.Payload),
		BaseCents: price.Base, FeeCents: price.Fee, TotalCents: price.Total,
		ChargedCurrency: snap.Currency, ChargedUnits: snap.Units, ChargedPrecision: snap.Precision,
	}, nil
}

// GetPayment 按 ID 查支付单。
func (r *PaymentRepoImpl) GetPayment(ctx context.Context, id uint64) (*ent.Payment, error) {
	return data.Client(ctx, r.data).Payment.Get(ctx, id)
}

// ListPayments 支付单列表。
func (r *PaymentRepoImpl) ListPayments(ctx context.Context, status, orderNo string, cursor uint64, limit int32, reviewOnly ...bool) ([]*ent.Payment, error) {
	q := data.Client(ctx, r.data).Payment.Query().
		Where(payment.SubsiteID(tenancy.FromContext(ctx).SubsiteID)).
		Order(ent.Desc(payment.FieldID)).
		Limit(int(limit))
	if len(reviewOnly) > 0 && reviewOnly[0] {
		q = q.Where(payment.ReviewReasonNEQ(""))
	}
	if status != "" {
		q = q.Where(payment.StatusEQ(payment.Status(status)))
	}
	if cursor > 0 {
		q = q.Where(payment.IDLT(cursor))
	}
	if orderNo != "" {
		o, err := data.Client(ctx, r.data).Order.Query().Where(order.OrderNo(orderNo)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		q = q.Where(payment.OrderID(o.ID))
	}
	return q.All(ctx)
}

// HandleCallback 回调处理管线（ 核心——四重校验+幂等+业务推进）。
// 事务内：行锁 payment → 幂等三层 → 按支付单类型分流：
//
//	订单型（order_id>0）：余额渠道先扣款（wallet.DebitInTx，同事务）→
//
// OrderLifecycle.MarkPaid（状态机 CAS + 状态事件 + outbox order.paid， 破环点）
//
//	充值型（recharge_order_id>0）：充值单 pending→success → 余额入账
//
// （amount+gift，reference=recharge:<paymentID> 幂等）→ outbox recharge.succeeded
//
// 支付确认前零入账（铁律 16）；事件与入账同事务，回滚不残留。
func (r *PaymentRepoImpl) HandleCallback(ctx context.Context, paymentID uint64, fact CallbackFact) error {
	if !fact.Success {
		return fmt.Errorf("payment.NOT_SUCCESSFUL")
	}
	// A refused receipt must remain refused. Persist its review only after
	// rollback, independently of the rejected settlement transaction.
	var rejected *ent.Payment
	var category, detail string
	err := data.Tx(ctx, r.data, func(txCtx context.Context) error {
		client := data.Client(txCtx, r.data)

		// 1) 行锁支付单
		p, err := client.Payment.Query().Where(payment.ID(paymentID)).Only(txCtx)
		if ent.IsNotFound(err) {
			return fmt.Errorf("payment.NOT_FOUND")
		}
		if err != nil {
			return err
		}

		flagReceipt := func() {
			if p.RechargeOrderID != 0 && p.Status != payment.StatusSuccess && p.Channel == fact.Channel {
				rejected, category, detail = p, data.ReviewReceipt, receiptReviewDetail(p, fact)
			}
		}
		var rechargeBase string
		if p.RechargeOrderID > 0 && p.Status != payment.StatusSuccess {
			// A recharge callback must serialize with the CNY/USD cutover. A locking
			// read also sees the committed currency on MySQL repeatable read.
			rechargeBase, err = data.LockCurrencyConfiguration(txCtx, r.data)
			if err != nil {
				return err
			}
		}

		if p.DriverSnapshot == "mpay" || isNativeCryptoDriver(p.DriverSnapshot) {
			p, err = r.lockPaymentAttempt(txCtx, p.ID)
			if err != nil {
				return err
			}
		}
		if p.DriverSnapshot == "mpay" {
			if err = matchMPayReceipt(p, fact); err != nil {
				if mpayCents(p) != fact.Amount || fact.Currency != "CNY" {
					flagReceipt()
				}
				return err
			}
		}
		// Native crypto gateways must bind the exact attempt even for duplicate callbacks.
		if isNativeCryptoDriver(p.DriverSnapshot) {
			if fact.GatewayOrderRef == "" || fact.GatewayOrderRef != p.GatewayOrderRef || fact.ChannelOrderNo == "" || (p.ChannelOrderNo != "" && p.ChannelOrderNo != fact.ChannelOrderNo) {
				return fmt.Errorf("payment.GATEWAY_ORDER_MISMATCH")
			}
			if fact.Channel != p.Channel || !nativeReceiptMatches(p, fact) {
				flagReceipt()
				return fmt.Errorf("payment.AMOUNT_MISMATCH")
			}
		}

		// 2) 幂等第一层：已 success 直接 ACK
		if p.Status == payment.StatusSuccess {
			return nil
		}

		// 3) 四重校验（渠道/单号/金额/币种——金额永远对服务端权威值）
		// 跨币路径（ 快照）：回调金额=渠道币种最小单位，对 charged_units
		// 精确核对（网关回显下单金额，零二次换算）；实收换算回基础货币分落 charged_amount。
		// 同币路径（charged_units=0）：旧口径 fact.Amount==amount + CNY。
		if fact.Channel != p.Channel {
			return fmt.Errorf("payment.CHANNEL_MISMATCH")
		}
		chargedBase := fact.Amount
		reviewReason := ""
		precision := p.ChargedPrecision
		if p.ChargedUnits > 0 {
			// Old PayPal zero-decimal callback parsing used x100 units. Preserve
			// the historical snapshot representation; new payments use protocol units.
			if p.ChargedPrecision < 0 && r.snapshotDriver(txCtx, p) == "paypal" {
				unit, err := currencyunit.CurrencyChargeUnit("paypal", p.ChargedCurrency)
				if err == nil && unit.Precision == 0 && fact.Amount > 0 && fact.Amount <= (1<<63-1)/100 && fact.Amount*100 == p.ChargedUnits {
					fact.Amount *= 100
				}
			}
			if fact.Amount != p.ChargedUnits {
				flagReceipt()
				return fmt.Errorf("payment.AMOUNT_MISMATCH: want units %d got %d", p.ChargedUnits, fact.Amount)
			}
			if !strings.EqualFold(fact.Currency, p.ChargedCurrency) {
				flagReceipt()
				return fmt.Errorf("payment.CURRENCY_MISMATCH: want %s got %s", p.ChargedCurrency, fact.Currency)
			}
			var trustworthy bool
			precision, trustworthy = r.callbackPrecision(txCtx, p)
			rate := decimal.NewFromFloat(p.ExchangeRate)
			if !trustworthy || !rate.IsPositive() {
				// Record receipt without crediting wallet or fulfilling an ambiguous payment.
				reviewReason = "历史跨币支付金额单位无法确认，请核对网关实收后补单或退款"
				chargedBase = 0
			} else if p.DriverSnapshot == "mpay" {
				// The verified CNY charge may not round-trip to the original minor units.
				chargedBase = p.Amount
			} else {
				base, _ := money.FromDisplay(fact.Amount, rate, precision)
				chargedBase = int64(base)
			}
		} else {
			if fact.Amount != p.Amount {
				flagReceipt()
				return fmt.Errorf("payment.AMOUNT_MISMATCH: want %d got %d", p.Amount, fact.Amount)
			}
			base, err := r.paymentBaseCurrency(txCtx, p)
			if err != nil {
				return err
			}
			if !strings.EqualFold(fact.Currency, base) {
				flagReceipt()
				return fmt.Errorf("payment.CURRENCY_MISMATCH")
			}
		}

		var lockedOrder *ent.Order
		if p.OrderID > 0 {
			q := client.Order.Query().Where(order.ID(p.OrderID))
			if p.DriverSnapshot == "mpay" && r.data.Dialect != db.SQLite {
				// Different attempts can both be paid. Inspect the current order,
				// not a repeatable-read snapshot taken before the first credit.
				q.ForUpdate()
			}
			o, err := q.Only(txCtx)
			if err != nil {
				return err
			}
			if p.DriverSnapshot == "mpay" {
				lockedOrder = o
			}
			if !paymentMatchesOrderCurrency(p, o) {
				reviewReason = "付款快照与原订单币种不一致，实收待核对"
			} else if lockedOrder != nil && !mpayOrderMatches(p, o) {
				reviewReason = "MPAY 付款快照与订单金额或站点不一致，实收待核对"
			} else if o.Status == order.StatusCanceled || o.Status == order.StatusExpired {
				reviewReason = "已关闭的订单收到迟到付款，请按原实收核对退款"
			} else if p.DriverSnapshot == "mpay" && o.Status == order.StatusPendingPayment && (o.ExpiryReview || !time.Now().Before(o.ExpiredAt)) {
				reviewReason = "MPAY 付款已超过订单截止时间，请核对到账与库存"
			} else if orderBaseCurrency(o) != "USD" && (o.InviteL1 != 0 || (o.SubsiteID != 0 && o.SubsiteProfit > 0)) {
				base, err := data.BaseCurrency(txCtx, r.data)
				if err != nil {
					return err
				}
				if base == "USD" {
					reviewReason = "历史订单包含佣金或分站利润，到账后须按原币对账"
				}
			}
			if fact.OrderNo != "" && fact.OrderNo != o.OrderNo && fact.OrderNo != p.GatewayOrderRef {
				return fmt.Errorf("payment.ORDER_MISMATCH")
			}
			fact.OrderNo = o.OrderNo
		}
		if p.DriverSnapshot == "upay" && p.Status == payment.StatusFailed {
			reviewReason = "支付单已人工确认未到账并关闭，收到迟到付款，请重新核对"
		}
		// 4) 幂等第二层 + 分流推进（支付单 CAS pending→success）
		now := time.Now().UTC()
		affected, err := client.Payment.Update().
			Where(payment.ID(p.ID), payment.StatusNEQ(payment.StatusSuccess)).
			SetStatus(payment.StatusSuccess).
			SetChargedAmount(chargedBase).
			SetChargedPrecision(precision).
			SetReviewReason(reviewReason).
			SetChannelOrderNo(fact.ChannelOrderNo).
			SetPaidAt(now).
			SetRaw(fact.Raw).
			Save(txCtx)
		if err != nil {
			return err
		}

		if affected != 1 {
			return fmt.Errorf("payment.CONCURRENT_UPDATE")
		}
		if reviewReason != "" {
			return data.RecordRechargeReview(txCtx, r.data, p, data.ReviewHold)
		}
		if p.OrderID > 0 {
			o := lockedOrder
			if o == nil {
				o, err = client.Order.Get(txCtx, p.OrderID)
				if err != nil {
					return err
				}
			}
			if o.Status != order.StatusPendingPayment {
				ch, err := r.channelForPayment(txCtx, p)
				if err != nil {
					return err
				}
				if ch.Driver == "wallet" {
					return fmt.Errorf("payment.ORDER_NOT_PENDING")
				}
				reason := "订单已关闭或已有付款，到账待核对，请处理补单或退款"
				if _, err = client.Payment.UpdateOneID(p.ID).SetReviewReason(reason).Save(txCtx); err != nil {
					return err
				}
				_, err = client.OrderStatusEvent.Create().SetOrderID(o.ID).SetFromStatus(string(o.Status)).SetToStatus(string(o.Status)).SetEvent("payment_review").SetOperator("system").SetReason(reason).Save(txCtx)
				return err
			}
			fact.OrderNo = o.OrderNo
		}
		if p.RechargeOrderID > 0 {
			err := r.settleRecharge(txCtx, p, rechargeBase)
			switch err {
			case errRechargeProcessed:
				rejected, category, detail = p, data.ReviewDuplicate, "充值单已处理，请核对本次付款与原入账流水"
			case errRechargeCurrency:
				rejected, category, detail = p, data.ReviewReceipt, "充值单与当前基础货币不一致，请核对原币实收"
			}
			return err
		}
		return r.settleOrder(txCtx, p, fact)
	})

	if err != nil && rejected != nil {
		if e := data.FlagRechargeReview(ctx, r.data, rejected, category, detail); e != nil {
			return fmt.Errorf("%w (充值复核记录写入失败: %v)", err, e)
		}
	}
	return err
}

// Only compare amounts expressed in the same known gateway unit. Do not
// compare a fee-inclusive receipt to the wallet credit or to a bonus.
func receiptReviewDetail(p *ent.Payment, f CallbackFact) string {
	want, currency, precision := p.Amount, pricingOf(p).BaseCurrency, int32(2)
	if currency == "" {
		currency = data.DefaultBaseCurrency
	}
	if p.ChargedUnits > 0 {
		want, currency, precision = p.ChargedUnits, p.ChargedCurrency, p.ChargedPrecision
		if precision < 0 || precision > 3 {
			return "历史支付单位待核对，请核对渠道原始金额与币种"
		}
	}
	if len(currency) != 3 || !strings.EqualFold(f.Currency, currency) || f.Amount < 0 || want <= 0 {
		return "充值回执币种或金额异常，请核对渠道实收"
	}
	for _, ch := range currency {
		if ch < 'A' || ch > 'Z' {
			return "充值回执币种异常，请核对渠道实收"
		}
	}
	format := func(v int64) string { return decimal.New(v, -precision).StringFixed(precision) }
	return fmt.Sprintf("充值回执待核对（%s）应收 %s，渠道回报 %s，差额 %s", currency, format(want), format(f.Amount), format(f.Amount-want))
}

// settleOrder 订单型推进：余额渠道扣款 → OrderLifecycle.MarkPaid（同事务）。
func (r *PaymentRepoImpl) settleOrder(ctx context.Context, p *ent.Payment, fact CallbackFact) error {
	// 余额支付：先扣款（幂等键 order_pay:<orderID>；余额不足整事务回滚）
	ch, err := r.channelForPayment(ctx, p)
	if err != nil {
		return err
	}
	if r.wallet != nil && ch.Driver == "wallet" && p.OrderID > 0 {
		o, err := data.Client(ctx, r.data).Order.Get(ctx, p.OrderID)
		if err != nil {
			return err
		}
		if o.TotalUnits > 0 && p.AmountUnits != o.TotalUnits {
			return fmt.Errorf("payment.PRECISE_AMOUNT_MISMATCH")
		}
		if err := r.wallet.DebitInTx(ctx, walletport.Entry{
			UserID: o.UserID, Direction: walletport.DirectionOut,
			Type: "order_pay", Currency: orderBaseCurrency(o), Amount: money.Cents(p.Amount), AmountUnits: p.AmountUnits,
			Reference: fmt.Sprintf("order_pay:%d", p.OrderID),
			OrderID:   p.OrderID,
		}); err != nil {
			return fmt.Errorf("payment.WALLET_DEBIT_FAILED: %w", err)
		}
	}
	// 订单置 paid（状态机 CAS + 事件 + outbox order.paid；幂等：已 paid 直接成功）
	if r.lifecycle == nil || p.OrderID == 0 {
		return fmt.Errorf("payment.ORDER_LIFECYCLE_UNBOUND")
	}
	return r.lifecycle.MarkPaid(ctx, orderport.PaidFact{
		OrderNo:        fact.OrderNo,
		PaymentID:      p.ID,
		Channel:        p.Channel,
		Amount:         money.Cents(p.Amount),
		ChannelOrderNo: fact.ChannelOrderNo,
	})
}

var (
	errRechargeProcessed = errors.New("payment.RECHARGE_NOT_PENDING")
	errRechargeCurrency  = errors.New("payment.CURRENCY_MISMATCH: 充值单币种与基础货币不一致，需要迁移")
)

// settleRecharge 充值型推进：充值单 success → 余额入账（幂等键 recharge:<paymentID>）
// → outbox recharge.succeeded。金额与赠送全部取服务端落库值（铁律 16）。
func (r *PaymentRepoImpl) settleRecharge(ctx context.Context, p *ent.Payment, base string) error {
	hold := func(category, reason string) error {
		if err := data.Client(ctx, r.data).Payment.UpdateOneID(p.ID).SetReviewReason(reason).Exec(ctx); err != nil {
			return err
		}
		return data.RecordRechargeReview(ctx, r.data, p, category)
	}
	paymentCurrency, err := r.paymentBaseCurrency(ctx, p)
	if err != nil {
		return err
	}
	client := data.Client(ctx, r.data)
	var ro *ent.RechargeOrder
	if isNativeCryptoDriver(p.DriverSnapshot) || p.DriverSnapshot == "mpay" {
		if r.data.Dialect != db.SQLite {
			ro, err = client.RechargeOrder.Query().Where(rechargeorder.ID(p.RechargeOrderID)).ForUpdate().Only(ctx)
		} else {
			ro, err = client.RechargeOrder.UpdateOneID(p.RechargeOrderID).AddAmount(0).Save(ctx)
		}
	} else {
		ro, err = client.RechargeOrder.Get(ctx, p.RechargeOrderID)
	}
	if err != nil {
		return err
	}
	if paymentCurrency != base || (ro.BaseCurrency != "" && ro.BaseCurrency != paymentCurrency && (ro.BaseCurrency == "USD" || paymentCurrency == "USD")) {
		if !money.SupplySettlementCurrency(paymentCurrency) || !money.SupplySettlementCurrency(base) {
			return errRechargeCurrency
		}
		if err := hold(data.ReviewHold, port.RechargeCurrencyHoldReason); err != nil {
			return err
		}
		// Link an authenticated late receipt for reconciliation without scheduling
		// a wallet credit or applying bonuses. Preserve any earlier winning payment.
		if ro.Status != rechargeorder.StatusPending || (ro.BaseCurrency != "" && ro.BaseCurrency != paymentCurrency) {
			return nil
		}
		n, err := client.RechargeOrder.Update().Where(rechargeorder.ID(ro.ID), rechargeorder.StatusEQ(rechargeorder.StatusPending)).
			SetStatus(rechargeorder.StatusSuccess).SetPaymentID(p.ID).SetPaidAt(time.Now().UTC()).Save(ctx)
		if err != nil || n != 1 {
			return err
		}
		if hold, ok := r.supplier.(port.SupplierRechargeHoldRecorder); ok && ro.Target == rechargeorder.TargetSupply && ro.SupplierAccountID > 0 {
			return hold.RecordRechargeHold(ctx, ro.SupplierAccountID, ro.Amount, paymentCurrency, fmt.Sprintf("recharge:%d", p.ID))
		}
		return nil
	}
	reviewOrReject := func() error {
		if isNativeCryptoDriver(p.DriverSnapshot) || p.DriverSnapshot == "mpay" {
			return hold(data.ReviewDuplicate, "充值单已处理，本次到账待核对，请处理退款")
		}
		return errRechargeProcessed
	}
	if ro.Status != rechargeorder.StatusPending {
		return reviewOrReject()
	}
	if p.DriverSnapshot == "mpay" && (ro.Amount != pricingOf(p).Base || ro.BaseCurrency != "" && ro.BaseCurrency != paymentCurrency) {
		return hold(data.ReviewHold, "MPAY 付款快照与充值本金或币种不一致，实收待核对")
	}
	// A second channel can pay the same recharge concurrently. The status CAS
	// claims settlement across channels before either wallet or supplier credit.
	affected, err := client.RechargeOrder.Update().
		Where(rechargeorder.ID(ro.ID), rechargeorder.StatusEQ(rechargeorder.StatusPending)).
		SetStatus(rechargeorder.StatusSuccess).SetPaymentID(p.ID).
		SetPaidAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return err
	}
	if affected != 1 {
		return reviewOrReject()
	}
	// 入账分支（target 由建单时定；金额全部取服务端落库值，铁律 16）：
	// balance → 用户钱包余额（本金+赠送）+ 赠送积分；
	// supply → 对接账户供货余额（本金；供货预存无赠送）。
	total := ro.Amount + ro.GiftAmount
	if ro.Target == rechargeorder.TargetSupply {
		if ro.SupplierAccountID > 0 && r.supplier != nil {
			if err := r.supplier.Recharge(ctx, ro.SupplierAccountID, total,
				fmt.Sprintf("recharge:%d", p.ID),
				fmt.Sprintf("对接账户自助充值到账（用户 #%d，本金 %d 分 + 赠送 %d 分）", ro.UserID, ro.Amount, ro.GiftAmount)); err != nil {
				return fmt.Errorf("payment.SUPPLY_RECHARGE_FAILED: %w", err)
			}
		}
	} else if total > 0 && r.wallet != nil {
		if err := r.wallet.CreditInTx(ctx, walletport.Entry{
			UserID: ro.UserID, Direction: walletport.DirectionIn,
			Type: "recharge", Currency: paymentCurrency, Amount: money.Cents(total),
			Reference: fmt.Sprintf("recharge:%d", p.ID),
			OrderID:   0,
			Remark:    fmt.Sprintf("充值到账（本金 %d 分 + 赠送 %d 分）", ro.Amount, ro.GiftAmount),
		}); err != nil {
			return fmt.Errorf("payment.RECHARGE_CREDIT_FAILED: %w", err)
		}
	}
	// 赠送积分（幂等键 points:recharge:<paymentID>；积分账本 ）
	if ro.GiftPoints > 0 && r.points != nil {
		if err := r.points.PointCreditInTx(ctx, walletport.PointEntry{
			UserID: ro.UserID, Direction: "in", Type: "earn_recharge",
			Amount: int64(ro.GiftPoints), Reference: fmt.Sprintf("points:recharge:%d", p.ID),
			Remark: fmt.Sprintf("充值赠送积分 %d", ro.GiftPoints),
		}); err != nil {
			return fmt.Errorf("payment.RECHARGE_POINTS_FAILED: %w", err)
		}
	}
	// 充值成功事件（notify 消费）
	if r.outbox != nil {
		payload, _ := json.Marshal(map[string]any{
			"recharge_id": ro.ID, "payment_id": p.ID, "user_id": ro.UserID,
			"amount": ro.Amount, "gift_amount": ro.GiftAmount, "total": total, "subsite_id": p.SubsiteID,
		})
		return r.outbox.Write(ctx, "payment", events.RechargeSucceeded,
			fmt.Sprintf("recharge:%d", ro.ID), fmt.Sprintf("recharge:%d:succeeded", ro.ID), payload)
	}
	return nil
}

// isWalletChannel 渠道驱动是否为余额支付（wallet driver）。
func (r *PaymentRepoImpl) isWalletChannel(ctx context.Context, code string) bool {
	ch, err := data.Client(ctx, r.data).PaymentChannel.Query().
		Where(paymentchannel.Code(code)).Only(ctx)
	return err == nil && ch.Driver == "wallet"
}

// CallbackFact 回调事实（适配器产出）。
type CallbackFact struct {
	ChannelID       uint64
	Method          string
	GatewayOrderRef string
	Channel         string
	ChannelOrderNo  string
	OrderNo         string
	Amount          int64 // 分（基础货币）
	Currency        string
	Success         bool
	Raw             json.RawMessage
}

// ── 退款（）───────────────────────────────────────────────

// CreateRefund 创建退款单。
func (r *PaymentRepoImpl) CreateRefund(ctx context.Context, orderID uint64, amount int64, channel, reason string) (*ent.RefundOrder, error) {
	return data.Client(ctx, r.data).RefundOrder.Create().
		SetOrderID(orderID).
		SetAmount(amount).
		SetChannel(refundorder.Channel(channel)).
		SetReason(reason).
		SetStatus(refundorder.StatusCreated).
		Save(ctx)
}

// ListRefunds 退款单列表。
func (r *PaymentRepoImpl) ListRefunds(ctx context.Context, status string, filters ...*adminv1.ListRefundsRequest) ([]*ent.RefundOrder, error) {
	orderFilter := []predicate.Order{order.SubsiteID(tenancy.FromContext(ctx).SubsiteID)}
	var before uint64
	if len(filters) > 0 && filters[0] != nil {
		if filters[0].OrderNo != "" {
			orderFilter = append(orderFilter, order.OrderNo(filters[0].OrderNo))
		}
		before = filters[0].BeforeId
	}
	q := data.Client(ctx, r.data).RefundOrder.Query().Where(refundorder.HasOrderWith(orderFilter...)).Order(ent.Desc(refundorder.FieldID)).Limit(50)
	if status != "" {
		q.Where(refundorder.StatusEQ(refundorder.Status(status)))
	}
	if before > 0 {
		q.Where(refundorder.IDLT(before))
	}
	return q.WithOrder().All(ctx)
}

// ── DTO 转换 ────────────────────────────────────────────────

// ToChannelPB 转 admin 协议（凭据脱敏；icon/methods_json 原样下发）。
func ToChannelPB(ch *ent.PaymentChannel) *adminv1.Channel {
	pb := &adminv1.Channel{
		Id: ch.ID, Name: paymentChannelName(ch), Code: ch.Code, Driver: ch.Driver,
		ConfigJson: `"****"`, // 凭据永不明文下发
		Fee:        ch.Fee, FeeType: string(ch.FeeType), FeeBearer: string(ch.FeeBearer), Recommended: ch.Recommended, RecommendLabel: ch.RecommendLabel, RecommendDescription: ch.RecommendDescription,
		Enabled: ch.Enabled, Sort: ch.Sort,
		Icon:          ch.Icon,
		AllowPurchase: &ch.AllowPurchase, AllowMemberRecharge: &ch.AllowMemberRecharge, AllowSupplyRecharge: &ch.AllowSupplyRecharge,
	}
	if ms := parseMethods(ch); len(ms) > 0 {
		if b, err := json.Marshal(ms); err == nil {
			pb.MethodsJson = string(b)
		}
	}
	return pb
}

// ToPaymentPB 转支付单协议。
func ToPaymentPB(p *ent.Payment, orderNo string) *adminv1.Payment {
	out := &adminv1.Payment{
		Id: p.ID, OrderId: p.OrderID, OrderNo: orderNo,
		Channel: p.Channel, ChannelOrderNo: p.ChannelOrderNo,
		AmountCents: p.Amount, ChargedCents: p.ChargedAmount, FeeCents: p.Fee,
		Status: string(p.Status),
	}
	out.ReviewReason = p.ReviewReason
	out.DriverSnapshot = p.DriverSnapshot
	if p.DriverSnapshot == "mpay" {
		out.GatewayOrderRef = p.GatewayOrderRef
		out.MpayCnyCents = mpayCents(p)
		if p.ChargedUnits > 0 {
			out.MpayRate = decimal.NewFromFloat(p.ExchangeRate).String()
		}
	}
	if !p.ExpiresAt.IsZero() {
		out.ExpiresAt = p.ExpiresAt.Unix()
	}
	if !p.PaidAt.IsZero() {
		out.PaidAt = p.PaidAt.Unix()
	}
	if !p.CreatedAt.IsZero() {
		out.CreatedAt = p.CreatedAt.Unix()
	}
	return out
}

// ToRefundPB 转退款单协议。
func ToRefundPB(rf *ent.RefundOrder, o *ent.Order) *adminv1.RefundOrder {
	allocations, _ := json.Marshal(rf.ItemAllocations)
	return &adminv1.RefundOrder{
		Id: rf.ID, OrderId: rf.OrderID, OrderNo: o.OrderNo, Currency: orderBaseCurrency(o),
		AmountCents: rf.Amount, Amount: money.FormatUnits(money.ResolveUnits(rf.AmountUnits, rf.Amount)), FeeCents: rf.FeeAmount, Channel: string(rf.Channel),
		Status: string(rf.Status), Reason: rf.Reason,
		UpstreamRefundId: rf.UpstreamRefundID, CreatedAt: rf.CreatedAt.Unix(), ShippingCents: rf.ShippingAmount, ItemAllocationsJson: string(allocations), OperatorId: rf.OperatorID,
	}
}

// RefundOrder is used by procurement. There is no automatic gateway refund executor.
// Return an error so procurement transfers the order to manual review instead of
// creating a receipt that can never settle (especially for guest and mixed orders).
func (r *PaymentRepoImpl) RefundOrder(ctx context.Context, orderID uint64, amount money.Cents, reason string) error {
	return fmt.Errorf("payment: 自动退款尚未执行，请在订单详情核实后退款或补发")
}

// Normalize only generated legacy names; preserve operator names and all identities.
func paymentChannelName(ch *ent.PaymentChannel) string {
	if ch.Driver != "epusdt" {
		return ch.Name
	}
	const old = "EPUSDT / GM Pay（多链多币种）"
	if ch.Name == old {
		return "GM Pay"
	}
	if suffix, ok := strings.CutPrefix(ch.Name, old+" "); ok {
		if n, err := strconv.Atoi(suffix); err == nil && n >= 2 && strconv.Itoa(n) == suffix {
			return "GM Pay " + suffix
		}
	}
	return ch.Name
}
