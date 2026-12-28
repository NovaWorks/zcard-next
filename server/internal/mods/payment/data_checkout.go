package payment

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/payment"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/paymentchannel"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/adapter"
	"github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
	"google.golang.org/protobuf/proto"
)

// Fee is a customer surcharge, not the provider's settlement cost.
// Amount on a payment remains the exact gross amount requested from the gateway.
type paymentPricing struct {
	Bepusdt      *bepusdtTerms  `json:"bepusdt,omitempty"`
	MPayMode     string         `json:"mpay_mode,omitempty"`
	BaseUnits    int64          `json:"base_units,omitempty"`
	TotalUnits   int64          `json:"total_units,omitempty"`
	BaseCurrency string         `json:"base_currency,omitempty"`
	Base         int64          `json:"base"`
	Fee          int64          `json:"fee"`
	Total        int64          `json:"total"`
	Rate         int64          `json:"rate"`
	Type         string         `json:"type"`
	Bearer       string         `json:"bearer"`
	Method       string         `json:"method"`
	Charge       ChargeSnapshot `json:"charge"`
}

// Only effective, non-secret payment terms belong in the persisted quote.
type bepusdtTerms struct {
	Mode       string   `json:"mode"`
	TradeType  string   `json:"trade_type,omitempty"`
	Currencies []string `json:"currencies,omitempty"`
	Timeout    int64    `json:"timeout"`
}

func validateFee(fee int64, kind, bearer string) error {
	if fee < 0 || (kind != "fixed" && kind != "percent") || (bearer != "merchant" && bearer != "user") || (kind == "percent" && fee > 10000) || (kind == "fixed" && fee > 100000000) {
		return errors.BadRequest("payment.INVALID_FEE", "手续费须为 0–100% 或 0–1000000 元，承担方须为商家或用户")
	}
	return nil
}
func validateRecommendation(label, description string) error {
	if utf8.RuneCountInString(label) > 6 || utf8.RuneCountInString(description) > 60 || strings.ContainsAny(label+description, "\r\n") {
		return errors.BadRequest("payment.INVALID_RECOMMENDATION", "推荐标签最多 6 字，说明最多 60 字，不能换行")
	}
	return nil
}
func (r *PaymentRepoImpl) price(ctx context.Context, ch *ent.PaymentChannel, base int64, method string) (paymentPricing, error) {
	if ch.Driver == "upay" {
		cfg, err := adapter.ParseUpayConfig(r.DecryptConfig(ch))
		if err != nil {
			return paymentPricing{}, err
		}
		method, err = cfg.SelectTrade(method)
		if err != nil {
			return paymentPricing{}, err
		}
	}
	baseCurrency, err := data.BaseCurrency(ctx, r.data)
	if err != nil {
		return paymentPricing{}, err
	}
	if _, err := chargeCurrency(ch.Driver, r.DecryptConfig(ch), baseCurrency); err != nil {
		return paymentPricing{}, err
	}
	p := paymentPricing{BaseCurrency: baseCurrency, Base: base, Total: base, Rate: ch.Fee, Type: string(ch.FeeType), Bearer: string(ch.FeeBearer), Method: method}
	if ch.Driver == "bepusdt" {
		cfg, err := adapter.ParseBepusdtConfig(r.DecryptConfig(ch))
		if err != nil {
			return p, err
		}
		p.Bepusdt = &bepusdtTerms{Mode: cfg.CheckoutMode, Timeout: cfg.Timeout}
		if cfg.CheckoutMode == "fixed" {
			p.Bepusdt.TradeType = cfg.TradeType
		} else {
			p.Bepusdt.Currencies = cfg.Currencies
		}
	}
	if err := validateFee(p.Rate, p.Type, p.Bearer); err != nil {
		return p, err
	}
	if base <= 0 || !money.ValidCents(base) {
		return p, errors.BadRequest("payment.INVALID_AMOUNT", "支付金额超出允许范围")
	}
	if ch.Driver == "wallet" {
		p.Rate = 0
		p.Bearer = "merchant"
	}
	if p.Bearer == "user" {
		p.Fee = p.Rate
		if p.Type == "percent" {
			p.Fee = (base*p.Rate + 5000) / 10000
		}
		p.Total += p.Fee
	}
	if ch.Driver == "mpay" {
		if err := adapter.ValidateMPayNotifyURL(r.callbackURLFor(ctx, ch)); err != nil {
			return p, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
		}
		cfg, err := adapter.ParseMPayConfig(r.DecryptConfig(ch))
		if err != nil {
			return p, err
		}
		if cfg.Mode == "mapi" {
			p.MPayMode = cfg.Mode
		}
	}
	if !money.ValidCents(p.Total) {
		return p, errors.BadRequest("payment.INVALID_AMOUNT", "含手续费金额超出允许范围")
	}
	if ch.Driver != "wallet" && ch.Driver != "bepusdt" {
		var err error
		p.Charge, err = r.computeChargeWithBase(ctx, ch.Driver, r.DecryptConfig(ch), money.Cents(p.Total), p.BaseCurrency)
		if err != nil {
			return p, err
		}
	}
	if ch.Driver == "mpay" {
		amount := p.Total
		if p.Charge.Units != 0 {
			amount = p.Charge.Units
		}
		if amount > adapter.MPayMaxCents {
			return p, errors.BadRequest("payment.INVALID_AMOUNT", "MPAY 换算后含手续费金额不能超过 9,999,999.99 元")
		}
	}
	return p, nil
}
func pricingOf(p *ent.Payment) paymentPricing {
	var out paymentPricing
	if len(p.PricingSnapshot) > 0 && json.Unmarshal(p.PricingSnapshot, &out) == nil {
		return out
	}
	return paymentPricing{Base: p.Amount, Total: p.Amount, Type: "fixed", Bearer: "merchant", Charge: ChargeSnapshot{Units: p.ChargedUnits, Currency: p.ChargedCurrency, Rate: p.ExchangeRate, Precision: p.ChargedPrecision}}
}
func pricingJSON(p paymentPricing) json.RawMessage { b, _ := json.Marshal(p); return b }
func pricingQuote(p paymentPricing, channel string, channelID uint64, scope string, paymentID uint64) *storefrontv1.PaymentQuote {
	// This is an optimistic version, not an authorization token. Every amount is recomputed server-side.
	raw, _ := json.Marshal(struct {
		P  paymentPricing
		C  uint64
		S  string
		ID uint64
	}{p, channelID, scope, paymentID})
	return &storefrontv1.PaymentQuote{BaseCents: p.Base, FeeCents: p.Fee, TotalCents: p.Total, BaseAmount: money.FormatUnits(money.ResolveUnits(p.BaseUnits, p.Base)), FeeAmount: money.FormatUnits(money.UnitsFromCents(p.Fee)), TotalAmount: money.FormatUnits(money.ResolveUnits(p.TotalUnits, p.Total)), FeeType: p.Type, FeeRate: p.Rate, FeeBearer: p.Bearer, QuoteKey: fmt.Sprintf("%x", sha256.Sum256(raw)), PaymentId: paymentID, Channel: channel, Method: p.Method, ChargedCurrency: p.Charge.Currency, ChargedUnits: p.Charge.Units, ChargedPrecision: p.Charge.Precision}
}
func checkCheckoutQuote(ctx context.Context, ch *ent.PaymentChannel, price paymentPricing, scope string) error {
	// A zero fee must not bypass FX confirmation or MPAY API attempt reuse.
	if ch.Driver == "mpay" && (price.Charge.Units > 0 || price.MPayMode == "mapi") && port.QuoteKey(ctx) == "" {
		return errors.BadRequest("payment.QUOTE_CHANGED", "请刷新费用明细并确认 MPAY 应付金额")
	}
	return checkQuote(ctx, pricingQuote(price, ch.Code, ch.ID, scope, 0))
}

func checkQuote(ctx context.Context, q *storefrontv1.PaymentQuote) error {
	key := port.QuoteKey(ctx)
	if (key != "" && key != q.QuoteKey) || (key == "" && q.FeeCents > 0) {
		return errors.BadRequest("payment.QUOTE_CHANGED", "支付金额已变化，请刷新费用明细后再次确认")
	}
	return nil
}

func setCryptoPayment(q *storefrontv1.PaymentQuote, payment *port.CryptoPayment) {
	if payment != nil {
		q.CryptoPayment = &storefrontv1.CryptoPayment{Amount: payment.Amount, Asset: payment.Asset, Network: payment.Network}
	}
}

func paymentOrderOwner(ctx context.Context, o *ent.Order) bool {
	claims := identity.ClaimsFromContext(ctx)
	return claims != nil && o.UserID != 0 && claims.Subject == o.UserID
}

// Both public payment entry points require the same tenant and order access.
// A legacy order without a password can only be paid by its signed-in owner.
func (s *StorePaymentService) paymentOrder(ctx context.Context, no, password string, suppliedToken ...string) (*ent.Order, error) {
	var explicit string
	if len(suppliedToken) > 0 {
		explicit = suppliedToken[0]
	}
	token := explicit
	if token == "" {
		if tr, ok := transport.FromServerContext(ctx); ok {
			token = tr.RequestHeader().Get("X-Order-Access-Token")
		}
	}
	o, err := data.Client(ctx, s.data).Order.Query().
		Where(order.OrderNo(no), order.SubsiteID(tenancy.FromContext(ctx).SubsiteID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, errors.NotFound("order.NOT_FOUND", "订单不存在或查询密码错误")
	}
	if err != nil {
		return nil, err
	}
	if !paymentOrderOwner(ctx, o) {
		valid := orderaccess.VerifyToken(o.OrderAccessTokenHash, o.SubsiteID, o.OrderNo, token) || o.QueryPasswordHash != "" && crypto.VerifyPassword(o.QueryPasswordHash, password)
		if !valid {
			if o.OrderAccessTokenHash != "" {
				return nil, orderaccess.Required(ctx)
			}
			return nil, errors.NotFound("order.NOT_FOUND", "订单不存在或查询凭证无效")
		}
	}
	return o, nil
}

func authorizeWalletPayment(ctx context.Context, o *ent.Order) error {
	if identity.ClaimsFromContext(ctx) == nil {
		return errors.Unauthorized("identity.UNAUTHORIZED", "余额支付需登录订单所属账户")
	}
	if !paymentOrderOwner(ctx, o) {
		return errors.Forbidden("payment.ORDER_OWNER_REQUIRED", "余额支付只能由订单所属账户操作")
	}
	return nil
}

func (s *StorePaymentService) QuotePayment(ctx context.Context, req *storefrontv1.PaymentQuoteRequest) (*storefrontv1.PaymentQuote, error) {
	scene := req.GetScene()
	if scene == "" {
		scene = scenePurchase
	}
	base := req.GetAmountCents()
	var subsite, orderID uint64
	var purchaseOrder *ent.Order
	scope := scene
	if scene == scenePurchase {
		o, err := s.paymentOrder(ctx, req.GetOrderNo(), req.GetQueryPassword(), req.GetOrderAccessToken())
		if err != nil {
			return nil, err
		}
		if err := s.repo.validateOrderCurrency(ctx, o); err != nil {
			return nil, errors.BadRequest("payment.CURRENCY_MISMATCH", err.Error())
		}
		if o.Status != order.StatusPendingPayment || o.ExpiryReview || !time.Now().Before(o.ExpiredAt) {
			return nil, errors.BadRequest("payment.ORDER_NOT_PENDING", "订单不在待支付状态")
		}
		if err := s.repo.verifySupplyBeforePayment(ctx, o); err != nil {
			return nil, err
		}
		if preflight, ok := s.repo.lifecycle.(interface {
			ValidateSocialPayment(context.Context, uint64) error
		}); ok && o.BaseCurrency == "USD" {
			if err := preflight.ValidateSocialPayment(ctx, o.ID); err != nil {
				return nil, errors.Conflict("payment.SOCIAL_QUOTE_CHANGED", err.Error())
			}
		}
		base, subsite, orderID, scope = o.TotalAmount, o.SubsiteID, o.ID, o.OrderNo
		purchaseOrder = o
	} else if scene == sceneMemberRecharge || scene == sceneSupplyRecharge {
		if identity.ClaimsFromContext(ctx) == nil {
			return nil, errors.Unauthorized("identity.UNAUTHORIZED", "请先登录")
		}
	} else {
		return nil, errors.BadRequest("payment.SCENE_INVALID", "不支持的支付用途")
	}
	ch, err := resolveChannel(ctx, s.data, subsite, req.GetChannel())
	if err != nil || !ch.DeletedAt.IsZero() {
		return nil, errors.BadRequest("payment.CHANNEL_NOT_FOUND", "支付渠道不可用")
	}
	if err = s.repo.checkPaymentUsage(ch, req.GetMethod(), scene); err != nil {
		return nil, errors.BadRequest("payment.SCENE_DISABLED", err.Error())
	}
	if ch.Driver == "wallet" && purchaseOrder != nil {
		if err := authorizeWalletPayment(ctx, purchaseOrder); err != nil {
			return nil, err
		}
	}
	if purchaseOrder != nil {
		if _, err := s.repo.preciseOrderPricing(ch, purchaseOrder, paymentPricing{}); err != nil {
			return nil, err
		}
	}
	if isNativeCryptoDriver(ch.Driver) && orderID > 0 {
		old, e := s.repo.nativeAttempt(ctx, data.Client(ctx, s.data).Payment.Query().Where(payment.ChannelID(ch.ID), payment.OrderID(orderID), payment.DriverSnapshot(ch.Driver)), ch, req.GetMethod())
		if e == nil {
			if old.Status != payment.StatusPending || !time.Now().Before(old.ExpiresAt) {
				return nil, errors.BadRequest("payment.ORDER_EXPIRED", "支付已关闭或过期，请重新下单")
			}
			q := pricingQuote(pricingOf(old), ch.Code, ch.ID, scope, old.ID)
			if ch.Driver == "bepusdt" {
				return s.bepusdtPreview(ch, purchaseOrder, old, q)
			}
			if old.DriverSnapshot == "upay" {
				var attempt bepusdtAttempt
				if json.Unmarshal(old.GatewayContext, &attempt) == nil {
					setCryptoPayment(q, attempt.CryptoPayment)
				}
			}
			return q, nil
		}
		if e != nil && !ent.IsNotFound(e) {
			return nil, e
		}
	}
	p, err := s.repo.price(ctx, ch, base, req.GetMethod())
	if err == nil && purchaseOrder != nil {
		p, err = s.repo.preciseOrderPricing(ch, purchaseOrder, p)
	}
	if err != nil {
		return nil, err
	}
	q := pricingQuote(p, ch.Code, ch.ID, scope, 0)
	if ch.Driver == "bepusdt" && purchaseOrder != nil {
		return s.bepusdtPreview(ch, purchaseOrder, nil, q)
	}
	return q, nil
}

func (s *StorePaymentService) bepusdtPreview(ch *ent.PaymentChannel, o *ent.Order, existing *ent.Payment, q *storefrontv1.PaymentQuote) (*storefrontv1.PaymentQuote, error) {
	cfg, err := adapter.ParseBepusdtConfig(s.repo.DecryptConfig(ch))
	if err != nil {
		return nil, errors.BadRequest("payment.CHANNEL_CONFIG_INVALID", err.Error())
	}
	asset, network := cfg.FixedAsset()
	preview := &storefrontv1.BepusdtCheckout{Mode: cfg.CheckoutMode, Asset: asset, Network: network}
	// A cached link is still usable below the gateway's minimum creation time.
	deadline := o.ExpiredAt
	if existing != nil {
		deadline = existing.ExpiresAt
		preview.ExpiresAt = deadline.Unix()
		var attempt bepusdtAttempt
		if json.Unmarshal(existing.GatewayContext, &attempt) == nil && attempt.PaymentURL != "" {
			q.BepusdtCheckout = preview
			return q, nil
		}
	}
	if time.Until(deadline) <= bepusdtCreationCutoff {
		return nil, errors.BadRequest("payment.ORDER_EXPIRED", "剩余支付时间不足 180 秒，请重新下单")
	}
	if existing == nil && cfg.CheckoutMode == "fixed" && cfg.SwapHelpEnabled {
		preview.HelpUrl, preview.HelpText = cfg.SwapHelpURL, cfg.SwapHelpText
	}
	q.BepusdtCheckout = preview
	return q, nil
}
func (s *AdminPaymentService) saveCheckout(ctx context.Context, ch *ent.PaymentChannel, bearer string, recommended bool, label, description string) (*ent.PaymentChannel, error) {
	if bearer == "" {
		bearer = string(ch.FeeBearer)
	}
	if err := validateFee(ch.Fee, string(ch.FeeType), bearer); err != nil {
		return nil, err
	}
	if ch.Driver == "wallet" && (ch.Fee != 0 || bearer == "user") {
		return nil, errors.BadRequest("payment.INVALID_FEE", "余额支付固定免手续费")
	}
	if err := validateRecommendation(label, description); err != nil {
		return nil, err
	}
	return data.Client(ctx, s.data).PaymentChannel.UpdateOneID(ch.ID).SetFeeBearer(paymentchannel.FeeBearer(bearer)).SetRecommended(recommended).SetRecommendLabel(strings.TrimSpace(label)).SetRecommendDescription(strings.TrimSpace(description)).Save(ctx)
}
func (s *AdminPaymentService) UpdateChannel(ctx context.Context, req *adminv1.UpdateChannelRequest) (*adminv1.Channel, error) {
	if req.Fee != nil && req.GetFee() < 0 {
		return nil, errors.BadRequest("payment.INVALID_FEE", "手续费不能为负数")
	}
	if req.Sort != nil && req.GetSort() < 0 {
		return nil, errors.BadRequest("payment.INVALID_SORT", "排序不能为负数")
	}
	var result *adminv1.Channel
	err := data.Tx(ctx, s.data, func(tx context.Context) error {
		old, e := data.Client(tx, s.data).PaymentChannel.UpdateOneID(req.GetId()).AddSort(0).Save(tx)
		if e != nil {
			return e
		}
		// Copy before filling missing fields: caller-owned protobufs must not be mutated.
		copyReq := proto.Clone(req).(*adminv1.UpdateChannelRequest)
		if copyReq.Fee == nil {
			copyReq.Fee = &old.Fee
		}
		if copyReq.Sort == nil {
			copyReq.Sort = &old.Sort
		}
		if copyReq.Enabled == nil {
			copyReq.Enabled = &old.Enabled
		}
		if copyReq.FeeBearer == nil {
			v := string(old.FeeBearer)
			copyReq.FeeBearer = &v
		}
		if copyReq.Recommended == nil {
			copyReq.Recommended = &old.Recommended
		}
		if copyReq.RecommendLabel == nil {
			copyReq.RecommendLabel = &old.RecommendLabel
		}
		if copyReq.RecommendDescription == nil {
			copyReq.RecommendDescription = &old.RecommendDescription
		}
		result, e = s.updateChannel(tx, copyReq)
		return e
	})
	return result, err
}

func paymentCreationError(err error) error {
	if errors.Code(err) == 400 || checkoutguard.IsError(err) {
		return err
	}
	return errors.InternalServer("payment.CREATE_FAILED", "创建支付失败")
}

func (r *PaymentRepoImpl) preciseOrderPricing(ch *ent.PaymentChannel, o *ent.Order, p paymentPricing) (paymentPricing, error) {
	if o.TotalUnits <= 0 {
		return p, nil
	}
	if !money.ValidUnits(o.TotalUnits) || money.CeilCents(o.TotalUnits) != o.TotalAmount {
		return p, errors.BadRequest("payment.INVALID_AMOUNT", "订单精确金额异常")
	}
	if o.TotalUnits%money.UnitsPerCent != 0 && ch.Driver != "wallet" {
		return p, errors.BadRequest("payment.PRECISION_UNSUPPORTED", "此金额精确到五位小数，当前在线支付通道仅支持整分，请使用会员余额支付")
	}
	p.BaseUnits = o.TotalUnits
	p.TotalUnits = o.TotalUnits + money.UnitsFromCents(p.Fee)
	if !money.ValidUnits(p.TotalUnits) {
		return p, errors.BadRequest("payment.INVALID_AMOUNT", "支付精确金额超限")
	}
	return p, nil
}
