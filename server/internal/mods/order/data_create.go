package order

// 下单用例 + 状态机落地（ 核心交易编排）。
//
// CreateOrder 事务编排（ 时序）：
// 1. 校验（商品可见 → 控件必填 → 限购）
// 2. inventory.Reserve（锁卡；不足整批回滚）
// 3. BindOrder（回填 order_id）
// 4. 管线算价 → 写 orders + order_items + order_amount_lines
// 5. outbox.Write(order.created)
// 6. 返回订单号 + 应付金额

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/platform/shipping"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderamountline"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderstatusevent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/refundorder"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/user"
	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	couponport "github.com/NovaWorks/zcard-next/server/internal/mods/coupon/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory"
	"github.com/NovaWorks/zcard-next/server/internal/mods/inventory/port"
	memberlevelport "github.com/NovaWorks/zcard-next/server/internal/mods/memberlevel/port"
	settingsport "github.com/NovaWorks/zcard-next/server/internal/mods/notify/port"
	orderport "github.com/NovaWorks/zcard-next/server/internal/mods/order/port"
	paymentport "github.com/NovaWorks/zcard-next/server/internal/mods/payment/port"
	pluginport "github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	resellerport "github.com/NovaWorks/zcard-next/server/internal/mods/reseller/port"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	walletport "github.com/NovaWorks/zcard-next/server/internal/mods/wallet/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"

	"github.com/shopspring/decimal"
)

// OrderUsecase 扩展（持有依赖）。
type OrderUsecase struct {
	Data         *data.Data
	Inv          port.Inventory
	Gen          *id.Generator
	MemberRate   memberlevelport.RateResolver
	Coupon       couponport.CouponResolver
	Catalog      catalogport.PricingResolver
	Outbox       events.Writer                  // order.* 事件发布（：procurement 订阅 order.paid）
	Gate         auditport.RiskGate             // 下单风控闸门（nil = 未装配跳过）
	Flash        couponport.FlashResolver       // ：秒杀（nil 跳过）
	Promos       couponport.PromotionResolver   // ：促销（nil 跳过）
	Settings     settingsport.SettingsReader    // ：互斥开关读取（nil 默认互斥）
	Reseller     resellerport.Pricer            // ：管线步骤 7 分站定价 + 防自购快照（nil 跳过）
	Points       walletport.PointsDebiter       // ：积分兑换下单扣分（nil = 积分单不可用）
	SlowPay      paymentport.SlowPaymentChecker // ：慢通道顺延探测（nil = 不顺延直接取消；newApp 破环点注入）
	StockGate    orderport.UpstreamStockGate    // ：上游代发项下单前实时库存预检（nil = 跳过；newApp 破环点注入）
	AccessCipher *inventory.CardCipher
	PluginGate   pluginport.PurchaseGate // 插件购买门禁（nil 时仅靠持久化要求判定：有必需要求即拒绝）
}

// ttlMinutes 订单超时分钟数（settings trade.order_ttl_minutes；缺省/非法回落 30）。
func (uc *OrderUsecase) ttlMinutes(ctx context.Context) int {
	const def = 30
	if uc.Settings == nil {
		return def
	}
	raw, err := uc.Settings.GetJSON(ctx, "trade", "order_ttl_minutes")
	if err != nil || len(raw) == 0 {
		return def
	}
	var v int
	if json.Unmarshal(raw, &v) != nil || v < 1 || v > 1440 {
		return def
	}
	return v
}

// NewOrderUsecaseDep 构造（wire 注入依赖版）。
// SlowPay 经 SetSlowPaymentChecker 由 cmd/zcard newApp 注入（order↔payment wire 环破环点）。
func NewOrderUsecaseDep(d *data.Data, inv port.Inventory, gen *id.Generator, memberRate memberlevelport.RateResolver, coupon couponport.CouponResolver, cat catalogport.PricingResolver, outbox events.Writer, gate auditport.RiskGate, flash couponport.FlashResolver, promos couponport.PromotionResolver, settings settingsport.SettingsReader, reseller resellerport.Pricer, points walletport.PointsDebiter, cipher *inventory.CardCipher) *OrderUsecase {
	return &OrderUsecase{Data: d, Inv: inv, Gen: gen, MemberRate: memberRate, Coupon: coupon, Catalog: cat, Outbox: outbox, Gate: gate, Flash: flash, Promos: promos, Settings: settings, Reseller: reseller, Points: points, AccessCipher: cipher}
}

// SetSlowPaymentChecker 慢通道探测注入（装配期一次；payment 侧实现，
// wire 环：OrderUsecase → payment/port.SlowPaymentChecker → PaymentRepoImpl →
// order/port.OrderLifecycle → OrderUsecase，故走 newApp 手工装配点）。
func (uc *OrderUsecase) SetSlowPaymentChecker(c paymentport.SlowPaymentChecker) {
	uc.SlowPay = c
}

// SetStockGate 上游库存预检闸门注入（装配期一次；supply 网关实现，
// order → supply 无 wire 依赖，同走 newApp 手工装配点）。
func (uc *OrderUsecase) SetStockGate(g orderport.UpstreamStockGate) {
	uc.StockGate = g
}

// CreateOrderInput 下单输入。
type CreateOrderInput struct {
	SocialQuoteID   string
	SocialQuoteIDs  []string
	SMSQuoteID      string
	ShippingAddress map[string]string
	QuoteKey        string
	QuoteOnly       bool
	Items           []OrderItemInput
	UserID          uint64 // 0=游客
	GuestContact    string
	QueryPassword   string // 明文（bcrypt 哈希后存储）
	Contact         string
	ClientIP        string
	SubsiteID       uint64
	CouponCode      string            // 优惠券码（可选）
	ControlAnswers  map[string]string // 兼容旧客户端的控件答案（新数据落订单项快照）
	UsePoints       bool              // ：积分兑换下单（全部商品须为积分商品；同事务扣分直落 paid）
	IdempotencyKey  string            // ：下单幂等键（头 Idempotency-Key；同 key 返回首单）
	RefCode         string            // 推广归因码（游客/无链用户：实时解析推广者 → 订单级快照）
}

// OrderItemInput 商品行。
type OrderItemInput struct {
	CardSelection  string `json:",omitempty"`
	ControlAnswers map[string]string
	ProductID      uint64
	SkuID          uint64
	Quantity       int32
}

// CreateOrderResult 下单结果。
type CreateOrderResult struct {
	PointsTotal      int64
	OrderAccessToken string
	ShippingCents    int64
	ShippingCollect  bool
	QuoteKey         string
	OrderNo          string
	TotalCents       int64
	ExpiresAt        time.Time
}

// CreateOrder 下单（单事务编排）。
func (uc *OrderUsecase) CreateOrder(ctx context.Context, in CreateOrderInput) (*CreateOrderResult, error) {
	if in.SocialQuoteID != "" {
		return uc.createSocialOrder(ctx, in)
	}
	tc := tenancy.FromContext(ctx)
	if in.SubsiteID == 0 {
		in.SubsiteID = tc.SubsiteID
	}
	// 显式租户上下文必须与下单子站一致；随后把子站写回上下文，门禁按同一范围校验。
	if explicit, e := tenancy.Require(ctx); e == nil && explicit.SubsiteID != in.SubsiteID {
		return nil, fmt.Errorf("PLUGIN_FORBIDDEN")
	}
	tc.SubsiteID = in.SubsiteID
	tc.IsMain = in.SubsiteID == tenancy.MainSubsiteID
	ctx = tenancy.WithContext(ctx, tc)

	// Stable lock ordering for carts containing the same products in a different order.
	in.Items = append([]OrderItemInput(nil), in.Items...)
	sort.Slice(in.Items, func(i, j int) bool {
		if in.Items[i].ProductID == in.Items[j].ProductID {
			return in.Items[i].SkuID < in.Items[j].SkuID
		}
		return in.Items[i].ProductID < in.Items[j].ProductID
	})
	if len(in.Items) == 0 || len(in.Items) > 100 {
		return nil, fmt.Errorf("order.FORM_INVALID: 商品数量无效")
	}
	if prev, e := uc.ReplayOrder(ctx, in); e != nil || prev != nil {
		return prev, e
	}
	// 插件门禁会话必须先于任何商品行锁取得；会话持有运行时租约直到事务结束。
	var pluginSession pluginport.PurchaseSession
	if uc.PluginGate != nil {
		var err error
		pluginSession, err = uc.PluginGate.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer pluginSession.Release()
	}
	productIDs := make([]uint64, 0, len(in.Items))
	for _, it := range in.Items {
		productIDs = append(productIDs, it.ProductID)
	}
	var admission data.OrderRisk
	if !in.QuoteOnly {
		var riskErr error
		admission, riskErr = data.ResolveOrderRisk(ctx, uc.Data, in.SubsiteID, in.UserID, in.ClientIP)
		if riskErr != nil {
			return nil, riskErr
		}
		in.ClientIP = admission.ClientIP
		if uc.Gate != nil && in.ClientIP != "" {
			if err := uc.Gate.Check(ctx, auditport.GateInput{RiskIP: in.ClientIP, UserID: in.UserID}); err != nil {
				return nil, err
			}
		}
	}

	// Snapshot routing before network checks; a concurrent configuration change must retry.
	revisions := map[uint64]int64{}
	smsQuotes := map[uint64]supplyport.SMSQuote{}
	hasSMS := false
	hasPhysical := false
	hasVirtual := false
	shippingByProduct := map[uint64]int64{}
	collectProducts := map[string]any{}
	var shippingTotal int64
	for _, item := range in.Items {
		p, err := data.ProductForDelivery(ctx, data.Client(ctx, uc.Data), in.SubsiteID, item.ProductID)
		if err != nil {
			return nil, err
		}
		if p.ProductKind != "sms_channel" && (in.SMSQuoteID != "") {
			return nil, fmt.Errorf("order.FORM_INVALID: 报价仅适用于接码渠道商品")
		}
		revisions[p.ID] = p.LockVersion
		if p.DeliveryKind != "" && p.DeliveryKind != "card" {
			if p.DeliveryKind != supplyport.SMSDelivery {
				return nil, fmt.Errorf("order.FORM_INVALID: 不支持的商品交付类型")
			}
			if !data.SMSSalesEnabled() || in.UserID == 0 || len(in.Items) != 1 || item.Quantity != 1 || item.SkuID != 0 || in.UsePoints || in.CouponCode != "" || p.UpstreamSourceID == 0 || p.GoodsType == "physical" {
				return nil, fmt.Errorf("order.FORM_INVALID: 接码仅支持登录会员余额单件独立购买，暂不支持优惠券和积分；请确认接码销售已启用")
			}
			currency, e := data.BaseCurrency(ctx, uc.Data)
			if e != nil {
				return nil, e
			}
			if currency != "CNY" {
				return nil, fmt.Errorf("order.FORM_INVALID: 接码仅支持人民币基础币种")
			}
			if data.FulfillmentMode(p, nil) != "upstream" {
				return nil, fmt.Errorf("order.FORM_INVALID: 接码须使用上游履约")
			}
			if p.ProductKind == "sms_channel" {
				if in.SubsiteID != 0 || in.QuoteOnly || in.IdempotencyKey == "" {
					return nil, fmt.Errorf("order.FORM_INVALID: 渠道接码须在主站使用有效报价和请求标识")
				}
				q, e := uc.retailSMSQuote(ctx, p, in, false, "")
				if e != nil {
					return nil, e
				}
				smsQuotes[p.ID] = supplyport.SMSQuote{ProductID: q.UpstreamProductID, ConnectionID: q.ConnectionID, Identity: q.ConnectionIdentity, Amount: q.CostCents}
			} else {
				gateway, ok := uc.StockGate.(supplyport.SMSGateway)
				if !ok {
					return nil, fmt.Errorf("order.FORM_INVALID: 接码服务未就绪")
				}
				quote, e := gateway.PrepareSMS(ctx, p.UpstreamSourceID, p.UpstreamProductCode)
				if e != nil {
					return nil, fmt.Errorf("order.FORM_INVALID: %w", e)
				}
				smsQuotes[p.ID] = quote
			}
			hasSMS = true
		}
		if p.GoodsType != "physical" {
			hasVirtual = true
		}
		if p.GoodsType == "physical" {
			if in.UsePoints {
				return nil, fmt.Errorf("order.FORM_INVALID: 实体商品暂不支持积分兑换")
			}
			if !hasPhysical {
				a, e := shipping.Validate(in.ShippingAddress)
				if e != nil {
					return nil, fmt.Errorf("order.FORM_INVALID: %w", e)
				}
				in.ShippingAddress = a
			}
			hasPhysical = true
			allowed := false
			for _, c := range p.ShippingCountries {
				if c == in.ShippingAddress["country"] {
					allowed = true
				}
			}
			if !allowed {
				return nil, fmt.Errorf("order.FORM_INVALID: 商品不配送至所选国家")
			}
			if _, ok := shippingByProduct[p.ID]; !ok {
				fee := int64(0)
				switch p.ShippingMode {
				case shipping.ModeFixed:
					fee = p.ShippingFee
				case shipping.ModeCollect:
					collectProducts[strconv.FormatUint(p.ID, 10)] = true
				}
				if !money.ValidCents(fee) {
					return nil, fmt.Errorf("order.FORM_INVALID: 商品运费无效")
				}
				shippingByProduct[p.ID] = fee
				shippingTotal += fee
			}
		}
	}
	purePhysical := hasPhysical && !hasVirtual
	if purePhysical {
		if in.QueryPassword != "" && len(in.QueryPassword) < 4 {
			return nil, fmt.Errorf("order.QUERY_PASSWORD_REQUIRED: 查询密码至少4位")
		}
		if in.UserID == 0 && in.QueryPassword == "" {
			if _, err := orderaccess.EmailAddress(in.Contact); err != nil {
				return nil, fmt.Errorf("order.CONTACT_INVALID: 请填写有效邮箱，用于实体订单查询与售后")
			}
			if in.IdempotencyKey != "" && !orderaccess.SecureRequestKey(in.IdempotencyKey) {
				return nil, fmt.Errorf("order.FORM_INVALID: 请使用安全随机请求标识")
			}
		}
	} else {
		if hasPhysical && in.UserID == 0 && len(in.QueryPassword) < 4 {
			return nil, fmt.Errorf("order.QUERY_PASSWORD_REQUIRED: 混合订单请设置至少4位查询密码")
		}
		if err := uc.validateTradeRequirements(ctx, in); err != nil {
			return nil, err
		}
	}
	// ：上游代发项实时库存预检（事务前快速失败——
	// 上游明确无货直接拒单，不再让顾客"下单付款后等采购失败退款"。
	// 本地卡密项的强校验在下方事务内锁卡 Reserve；闸门查询失败/库存未知拒单，仅明确不限库存放行）
	if uc.StockGate != nil && len(in.Items) > 0 {
		gateItems := make([]orderport.UpstreamStockItem, 0, len(in.Items))
		for _, item := range in.Items {
			if item.Quantity > 0 {
				gateItems = append(gateItems, orderport.UpstreamStockItem{ProductID: item.ProductID, SkuID: item.SkuID, Quantity: item.Quantity})
			}
		}
		if len(gateItems) > 0 {
			if err := uc.StockGate.CheckItems(ctx, in.SubsiteID, gateItems); err != nil {
				return nil, fmt.Errorf("order.INSUFFICIENT_STOCK: %w", err)
			}
		}
	}

	cardQuotes, err := uc.prepareCardQuotes(ctx, in)
	if err != nil {
		return nil, err
	}
	hasDynamicCard := len(cardQuotes) > 0
	if !hasPhysical {
		in.ShippingAddress = nil
	}
	if in.QuoteOnly {
		in.IdempotencyKey = ""
	}
	requestHash := orderRequestHash(in)
	var result *CreateOrderResult
	// 事务体两路复用：gated=false 为原下单事务（驱动默认隔离，不重试）；
	// 读到必需插件要求时以哨兵放弃，改用 gated=true 的可重复读购买事务（PurchaseRetry + 门禁）。
	createTx := func(txCtx context.Context, gated bool) error {
		// Subject locks must precede the order snapshot, even across different products.
		if !in.QuoteOnly && !in.UsePoints {
			if err := admission.Lock(txCtx, uc.Data); err != nil {
				return err
			}
		}
		client := data.Client(txCtx, uc.Data)
		// 商品行排他锁必须先于商品及幂等查询：要求读取与幂等查询都在锁之后，
		// MySQL 可重复读的快照才能包含等锁期间提交的首条规则（规则写入持有商品排他锁）。
		// 原下单事务稍后在 prepareServices 中本就对每个商品做 AddLockVersion(0) 排他锁，
		// 这里只是按相同顺序（商品 ID 升序）提前获取；用共享锁会在其后升级为排他锁时死锁。
		if err := data.LockPurchaseProducts(txCtx, uc.Data, in.SubsiteID, productIDs); err != nil {
			if ent.IsNotFound(err) {
				return fmt.Errorf("order.PRODUCT_NOT_FOUND")
			}
			return err
		}
		// 插件门禁：只有可靠读到“无必需要求”才走原下单路径；要求存在但门禁不可用时拒绝。
		required, err := data.HasPurchaseRequirements(txCtx, uc.Data, in.SubsiteID, productIDs)
		if err != nil {
			return fmt.Errorf("PLUGIN_UNAVAILABLE: requirement read failed: %w", err)
		}
		if required && !gated {
			return errPurchaseGated
		}
		baseCurrency, err := data.BaseCurrency(txCtx, uc.Data)
		if err != nil {
			return err
		}

		// Idempotency-Key：哈希落库唯一索引；同 key 双击返回首单（）
		var idemHash string
		if in.IdempotencyKey != "" {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%s", in.SubsiteID, in.UserID, in.Contact, in.IdempotencyKey)))
			idemHash = "idem-" + hex.EncodeToString(sum[:])
			if prev, err := client.Order.Query().
				Where(order.IdempotencyKey(idemHash)).Only(txCtx); err == nil {
				if prev.RequestHash != "" && prev.RequestHash != requestHash {
					return fmt.Errorf("order.FORM_INVALID: 同一请求标识不能用于不同订单内容")
				}
				exp := prev.ExpiredAt
				if exp.IsZero() {
					exp = time.Now().Add(time.Duration(uc.ttlMinutes(txCtx)) * time.Minute).UTC()
				}
				result, err = uc.replayOrderResult(prev, in)
				if err != nil {
					return err
				}
				result.ExpiresAt = exp
				return nil // 幂等快路径：重复请求返回首次结果
			}
		}

		// 会员等级在门禁前于同一快照解析一次，门禁与计价共用同一结果。
		// 解析失败：涉及必需插件规则时按 PLUGIN_UNAVAILABLE 拒绝；否则保留到原计价位置按原错误码中止。
		var memberRate int32
		var memberLevelID uint64
		var memberErr error
		if uc.MemberRate != nil && in.UserID > 0 {
			memberRate, memberLevelID, memberErr = uc.MemberRate.EffectiveRate(txCtx, in.UserID)
		}
		var pluginDecisions []map[string]any
		if required {
			if memberErr != nil {
				return fmt.Errorf("PLUGIN_UNAVAILABLE: member resolution failed: %w", memberErr)
			}
			if pluginSession == nil {
				return fmt.Errorf("PLUGIN_UNAVAILABLE")
			}
			if err := validatePurchaseItems(in); err != nil {
				return err
			}
			gateItems := make([]pluginport.PurchaseItem, 0, len(in.Items))
			for _, it := range in.Items {
				gateItems = append(gateItems, pluginport.PurchaseItem{ProductID: it.ProductID, SKUID: it.SkuID, Quantity: it.Quantity})
			}
			pluginDecisions, err = pluginSession.Check(txCtx, pluginport.PurchaseInput{SubsiteID: in.SubsiteID, UserID: in.UserID, LevelID: memberLevelID, Channel: "storefront", Items: gateItems})
			if err != nil {
				return err
			}
		}

		// ：积分兑换前置（登录 + 引擎装配；游客/未装配直接拒绝不建单）
		if in.UsePoints {
			if in.UserID == 0 {
				return fmt.Errorf("order.POINTS_LOGIN_REQUIRED")
			}
			if uc.Points == nil {
				return fmt.Errorf("order.POINTS_UNAVAILABLE")
			}
		}

		// 1) 锁卡（库存不足整批回滚）。上游代发商品跳过本地锁卡——卡密在
		// 支付后由 procurement 向上游采购回填（ 链路；本地池无其卡）。
		// url/code 直发商品同样跳过——直发内容商品级共享（同一链接/兑换码
		// 反复发货，无卡池概念），支付后由 fulfillment 直写交付记录。
		hiddenCategories, err := data.HiddenCategoryIDs(txCtx, client, in.SubsiteID)
		if err != nil {
			return err
		}
		services, err := uc.prepareServices(txCtx, in, revisions)
		if err != nil {
			return err
		}
		upstreamItem := map[[2]uint64]bool{} // product + SKU fulfillment route
		directItem := map[[2]uint64]bool{}   // product + SKU direct route（url/code）
		var reserveItems []port.ReserveItem
		for _, item := range in.Items {
			if item.Quantity <= 0 {
				continue
			}
			p, err := client.Product.Query().
				Where(product.ID(item.ProductID), product.SubsiteID(in.SubsiteID)).
				Only(txCtx)
			if err != nil {
				continue // 商品校验在计价循环统一做（PRODUCT_NOT_FOUND）
			}
			if services[itemKey(item.ProductID, item.SkuID)].mode == "manual" || services[itemKey(item.ProductID, item.SkuID)].mode == "shipping" {
				continue
			}
			if services[itemKey(item.ProductID, item.SkuID)].mode == "reuse" {
				directItem[itemKey(item.ProductID, item.SkuID)] = true
				continue
			}
			if services[itemKey(item.ProductID, item.SkuID)].mode == "upstream" {
				upstreamItem[itemKey(item.ProductID, item.SkuID)] = true
				continue
			}
			if p.StockType != product.StockTypeCard {
				directItem[itemKey(item.ProductID, item.SkuID)] = true
				continue // 链接/兑换码直发：不占卡池
			}
			reserveItems = append(reserveItems, port.ReserveItem{
				ProductID: item.ProductID,
				SkuID:     item.SkuID,
				Quantity:  item.Quantity,
			})
		}
		var reservedIDs []uint64
		if len(reserveItems) > 0 {
			res, err := uc.Inv.Reserve(txCtx, in.SubsiteID, reserveItems)
			if err != nil {
				return fmt.Errorf("order.INSUFFICIENT_STOCK: %w", err)
			}
			if res != nil {
				for _, v := range res.Cards {
					reservedIDs = append(reservedIDs, v.CardID)
				}
			}
		}

		// 2) 生成订单号（雪花）
		snowflakeID, err := uc.Gen.Next()
		if err != nil {
			return err
		}
		orderNo := id.FormatNo("S", snowflakeID)

		// 3) 会员折扣（万分比，按用户累计消费匹配；已在门禁前解析，解析失败则中止，避免指定等级失效时以错误价格成交）
		if memberErr != nil {
			return fmt.Errorf("order.MEMBER_LEVEL_INVALID: %w", memberErr)
		}

		// 4) 算价管线（每商品行独立跑管线；会员折扣逐行，优惠券整单后置）
		type itemResult struct {
			input            OrderItemInput
			res              PriceResult
			cost             int64
			productName      string
			inventoryTracked bool
		}
		var results []itemResult
		var totalCents int64
		var pointsTotal int64               // ：积分兑换单合计（积分单位）
		var cartItems []couponport.CartItem // 券范围判定输入
		var flashReservations []flashReservation
		flashApplied := false        // 券×秒杀互斥判据
		var totalSubsiteMarkup int64 // 分站加价合计（利润基数快照）

		for _, item := range in.Items {
			// 共享锁允许同商品并发下单，并让下架/删除等待已开始的下单事务。
			// SQLite 由事务快照及写入冲突保证一致性，不支持行级锁。
			q := client.Product.Query().Where(product.ID(item.ProductID), product.SubsiteID(in.SubsiteID))
			if uc.Data.Dialect != db.SQLite {
				q = q.ForShare()
			}
			p, err := q.Only(txCtx)
			if ent.IsNotFound(err) {
				return fmt.Errorf("order.PRODUCT_NOT_FOUND")
			}
			if err != nil {
				return err
			}
			if (p.Status != 1 && !(p.ProductKind == "sms_channel" && p.Status == 2 && in.UserID > 0)) || data.CategoryHidden(hiddenCategories, p.CategoryID) {
				return fmt.Errorf("order.PRODUCT_NOT_AVAILABLE") // 下架/隐藏
			}
			// ：积分兑换单——全部商品须为积分商品（混合单拒绝，口径清晰）
			if in.UsePoints {
				if p.PointsRequired <= 0 {
					return fmt.Errorf("order.POINTS_MIXED_CART")
				}
				pointsTotal += p.PointsRequired * int64(item.Quantity)
			}

			// Invalid/missing SKUs must not silently fall back to the product price.
			basePrice := money.Cents(p.Price)
			if uc.Catalog != nil && p.ProductKind != "sms_channel" {
				sp, err := uc.Catalog.ResolvePrice(txCtx, item.ProductID, item.SkuID)
				if err != nil {
					return fmt.Errorf("order.SKU_INVALID: %w", err)
				}
				basePrice = sp
			}
			if p.ProductKind == "sms_channel" {
				q, e := uc.retailSMSQuote(txCtx, p, in, false, "")
				if e != nil {
					return e
				}
				basePrice = money.Cents(q.AmountCents)
			}
			if cq, ok := cardQuotes[itemKey(item.ProductID, item.SkuID)]; ok {
				basePrice = money.Cents(cq.Quote.AmountCents / int64(item.Quantity))
			}
			// 商品组必须携带叠加策略；解析失败不能绕过禁止叠加的设置。
			var group catalogport.GroupDiscount
			if uc.Catalog != nil {
				group, err = uc.Catalog.ResolveGroupDiscount(txCtx, item.ProductID)
				if err != nil {
					return fmt.Errorf("order.GROUP_LOOKUP_FAILED: %w", err)
				}
			}
			itemMemberRate, groupRate := itemDiscountRates(memberRate, group)
			if p.ProductKind == "sms_channel" {
				itemMemberRate, groupRate = 0, 0
			}
			priceInput := PriceInput{BasePrice: basePrice, Quantity: 1, MemberRate: itemMemberRate, GroupRate: groupRate}
			discountedUnit := PriceCalculator(priceInput).Total

			// 步骤 4：秒杀（窗口判定 + 限购 + 待付款预占；正式扣减在 MarkPaid）
			var flashPrice money.Cents
			if uc.Flash != nil && !hasSMS {
				fs, err := uc.Flash.Active(txCtx, item.ProductID, item.SkuID)
				if err != nil {
					return fmt.Errorf("order.FLASH_LOOKUP_FAILED: %w", err)
				}
				if fs != nil {
					// 限购：窗口内 paid+pending 累计
					if fs.PerUserLimit > 0 && in.UserID > 0 {
						bought, err := uc.Flash.UserPurchasedCount(txCtx, item.ProductID, in.UserID, fs.StartAt)
						if err != nil {
							return err
						}
						if bought+item.Quantity > fs.PerUserLimit {
							return couponport.ErrFlashUserLimit
						}
					}
					// 临时预占与订单同事务落库，未付款不增加 sold_qty。
					if err := uc.Flash.Reserve(txCtx, fs.ID, item.Quantity); err != nil {
						return err
					}
					flashReservations = append(flashReservations, newFlashReservation(fs.ID, item.Quantity))
					flashPrice = fs.FlashPrice
					flashApplied = true
				}
			}

			// 步骤 4.5：促销（会员折扣后、券前；与秒杀互斥——flash 生效时跳过）
			var promoDiscount money.Cents
			var promoName string
			if uc.Promos != nil && flashPrice == 0 && !hasSMS {
				if pi, err := uc.Promos.BestFor(txCtx, item.ProductID, p.CategoryID, discountedUnit); err == nil && pi != nil {
					if d := pi.DiscountFor(discountedUnit); d > 0 {
						promoDiscount, promoName = d, pi.Name
					}
				}
			}

			// 步骤 7：分站定价（listing 与 checkout 共用同一 ResolveUnitPrice——
			// 1.x 铁律，分站价只在一处计算）。秒杀价覆盖分站价（flash 生效时跳过）。
			var subsiteMarkup money.Cents
			if uc.Reseller != nil && in.SubsiteID != tenancy.MainSubsiteID && flashPrice == 0 {
				if sp, err := uc.Reseller.ResolveUnitPrice(txCtx, in.SubsiteID, item.ProductID, item.SkuID, basePrice); err == nil && sp > basePrice {
					subsiteMarkup = sp - basePrice
				}
			}
			totalSubsiteMarkup += int64(subsiteMarkup) * int64(item.Quantity)

			priceInput.Quantity = item.Quantity
			priceInput.FlashPrice = flashPrice
			priceInput.PromoDiscount = promoDiscount
			priceInput.PromoName = promoName
			priceInput.SubsiteMarkup = subsiteMarkup
			pr := PriceCalculator(priceInput)
			if cq, ok := cardQuotes[itemKey(item.ProductID, item.SkuID)]; ok {
				if e := uc.verifyCardQuote(txCtx, cq); e != nil {
					return e
				}
				pr = cardPriceCalculator(priceInput, money.Cents(cq.Quote.AmountCents))
			}
			cost := p.FactoryPrice
			if cq, ok := cardQuotes[itemKey(item.ProductID, item.SkuID)]; ok {
				cost = cq.Quote.CostCents / int64(item.Quantity)
			}
			if p.GoodsType == "physical" && item.SkuID != 0 {
				sk, e := data.DeliverySKU(txCtx, client, p, item.SkuID)
				if e != nil {
					return e
				}
				if sk.Cost > 0 {
					cost = sk.Cost
				}
			}
			results = append(results, itemResult{
				input: item, res: pr, cost: cost,
				productName:      p.Name,
				inventoryTracked: p.GoodsType == "physical" && p.TrackInventory,
			})
			totalCents += int64(pr.Total)
			if groupRate == 0 || group.StackCoupon {
				// 券在会员/商品组/促销之后计算，不能抵扣分站加价或禁止用券的商品。
				couponBase := pr.Total - subsiteMarkup*money.Cents(item.Quantity)
				cartItems = append(cartItems, couponport.CartItem{
					ProductID: item.ProductID, SkuID: item.SkuID, CategoryID: p.CategoryID,
					Quantity: item.Quantity, UnitPrice: pr.Total/money.Cents(item.Quantity) - subsiteMarkup, TotalAmount: &couponBase,
				})
			}
		}

		// 4.6) 优惠券（整单一次性；范围矩阵 + 每人限用；券×秒杀互斥默认开）
		// ：积分兑换单不参与券/金额管线——应付恒 0，凭据=积分流水（type=redeem）
		var couponValue int64
		var couponID uint64
		if in.UsePoints {
			totalCents = 0
		} else if uc.Coupon != nil && in.CouponCode != "" && !uc.flashCouponExclusive(txCtx, flashApplied) {
			v, cid, err := uc.Coupon.ResolveScoped(txCtx, in.CouponCode, in.UserID, memberLevelID, cartItems)
			if err != nil {
				return fmt.Errorf("order.COUPON_INVALID: %w", err)
			}
			couponValue = int64(v)
			couponID = cid
		}
		if couponValue > totalCents {
			couponValue = totalCents
		}
		totalCents -= couponValue

		totalCents += shippingTotal
		if !money.ValidCents(totalCents) {
			return fmt.Errorf("order.FORM_INVALID: 订单金额超出上限")
		}
		quotePrices := []int64{}
		for _, r := range results {
			quotePrices = append(quotePrices, int64(r.res.Total))
		}
		quoteParts := []any{requestHash, totalCents, shippingTotal, couponValue, quotePrices, shippingByProduct, revisions, pointsTotal}
		if hasDynamicCard {
			bindings := map[string]any{}
			for k, q := range cardQuotes {
				bindings[fmt.Sprintf("%d:%d", k[0], k[1])] = []any{q.Quote.ConfigurationHash, q.Quote.AmountCents, q.Quote.CostCents}
			}
			quoteParts = append(quoteParts, bindings)
		}
		if len(collectProducts) > 0 {
			quoteParts = append(quoteParts, collectProducts)
		}
		quoteBytes, _ := json.Marshal(quoteParts)
		quoteKey := fmt.Sprintf("%x", sha256.Sum256(quoteBytes))
		if (hasPhysical || hasDynamicCard) && !in.QuoteOnly && in.QuoteKey != quoteKey {
			if hasDynamicCard {
				return fmt.Errorf("order.QUOTE_CHANGED: 请重新确认商品金额")
			}
			return fmt.Errorf("order.FORM_INVALID: 请重新确认订单金额和运费")
		}
		var allocationBefore, allocationBase int64
		couponWeights := map[[2]uint64]int64{}
		if hasPhysical && couponValue > 0 {
			resolver, ok := uc.Coupon.(interface {
				EligibleItems(context.Context, uint64, uint64, []couponport.CartItem) ([]couponport.CartItem, error)
			})
			if !ok {
				return fmt.Errorf("order.COUPON_INVALID: 商品券分摊服务不可用")
			}
			eligible, e := resolver.EligibleItems(txCtx, couponID, memberLevelID, cartItems)
			if e != nil {
				return e
			}
			for _, it := range eligible {
				weight := int64(it.Amount())
				couponWeights[itemKey(it.ProductID, it.SkuID)] = weight
				allocationBase += weight
			}
		}
		shippingAssigned := map[uint64]bool{}

		// 4) 查询密码哈希
		var queryPwdHash string
		if in.QueryPassword != "" && !in.QuoteOnly {
			// 接 argon2；当前 bcrypt（crypto 包）
			hash, err := hashQueryPassword(in.QueryPassword)
			if err != nil {
				return err
			}
			queryPwdHash = hash
		}

		// 5) 写 orders（父单）
		ttl := time.Duration(uc.ttlMinutes(txCtx)) * time.Minute
		exp := time.Now().Add(ttl).UTC()
		for _, q := range cardQuotes {
			if q.Quote.ExpiresAt <= time.Now().Unix() {
				return fmt.Errorf("order.QUOTE_EXPIRED")
			}
			if t := time.Unix(q.Quote.ExpiresAt, 0).UTC(); t.Before(exp) {
				exp = t
			}
		}
		if in.SMSQuoteID != "" {
			q, e := client.SMSRetailQuote.Get(txCtx, in.SMSQuoteID)
			if e != nil {
				return e
			}
			deadline := time.Unix(q.ExpiresAt, 0).UTC()
			if deadline.Before(exp) {
				exp = deadline
			}
		}
		extra := map[string]any{}
		if len(collectProducts) > 0 {
			extra[shippingCollectProductsKey] = collectProducts
		}
		if len(flashReservations) > 0 {
			extra["flash_reservations"] = flashReservations
		}

		if in.UsePoints {
			extra["points_total"] = pointsTotal // 积分口径快照（退款/审计读此处）
		}
		// ：三级分销归因链快照（下单瞬间锁定）。优先级：
		// 1) 登录用户读自身邀请链（注册时绑定）；
		// 2) 链为空且带 ref_code（推广链接进站）→ 实时解析推广者订单级归因
		// （不改用户链——一次性快照；游客/无链老用户下单均发佣）
		var invL1, invL2, invL3 uint64
		if in.UserID > 0 {
			if u, err := client.User.Get(txCtx, in.UserID); err == nil {
				invL1, invL2, invL3 = u.InviteL1, u.InviteL2, u.InviteL3
			}
		}
		if invL1 == 0 && in.RefCode != "" {
			if inviter := uc.resolveRefCode(txCtx, in.RefCode); inviter != nil && inviter.ID != in.UserID {
				invL1, invL2, invL3 = inviter.ID, inviter.InviteL1, inviter.InviteL2
			}
		}
		// ：分站快照（下单瞬间锁定——分账与退款逆向只认快照，不回溯）
		profitEligible := true
		if uc.Reseller != nil && in.SubsiteID != tenancy.MainSubsiteID {
			profitEligible = uc.Reseller.ProfitEligible(txCtx, in.SubsiteID, in.UserID)
		}
		var subsiteDomain *string
		if in.SubsiteID != tenancy.MainSubsiteID && tc.Host != "" {
			host := tc.Host
			subsiteDomain = &host
		}
		if hasSMS {
			if totalCents <= 0 {
				return fmt.Errorf("order.FORM_INVALID: 接码实付必须大于零")
			}
			invL1, invL2, invL3 = 0, 0, 0
		}
		if !in.QuoteOnly && !in.UsePoints && totalCents > 0 {
			if err := admission.Check(txCtx, uc.Data); err != nil {
				return err
			}
		}
		create := client.Order.Create().
			SetOrderNo(orderNo).
			SetSubsiteID(in.SubsiteID).
			SetSubsiteProfit(totalSubsiteMarkup).
			SetProfitEligible(profitEligible).
			SetNillableSubsiteDomain(subsiteDomain).
			SetNillableInviteL1(nilOrZero(invL1)).
			SetNillableInviteL2(nilOrZero(invL2)).
			SetNillableInviteL3(nilOrZero(invL3)).
			SetUserID(in.UserID).
			SetNillableUserID(nilOrZero(in.UserID)).
			SetGuestContact(in.GuestContact).
			SetQueryPasswordHash(queryPwdHash).
			SetStatus(order.StatusPendingPayment).
			SetTotalAmount(totalCents).
			SetRequestHash(requestHash).
			SetShippingAmount(shippingTotal).
			SetShippingAddress(in.ShippingAddress).
			SetBaseCurrency(baseCurrency).
			SetContact(in.Contact).
			SetClientIP(in.ClientIP).
			SetRiskIP(auditport.NormalizeIP(in.ClientIP)).
			SetExpiredAt(exp).
			SetVersion(0).
			SetExtra(extra)
		if hasPhysical {
			create.SetCommerceVersion(1).SetShippingStatus("pending_payment")
		}
		var accessToken string
		if purePhysical && in.UserID == 0 && in.QueryPassword == "" && !in.QuoteOnly {
			if uc.AccessCipher == nil {
				return fmt.Errorf("order.CREATE_FAILED: 订单授权服务未就绪")
			}
			accessToken, err = orderaccess.NewToken()
			if err != nil {
				return err
			}
			secret, e := uc.AccessCipher.SealOrderAccess(accessToken, orderNo, in.SubsiteID)
			if e != nil {
				return e
			}
			create.SetOrderAccessTokenHash(orderaccess.TokenHash(in.SubsiteID, orderNo, accessToken)).SetOrderAccessTokenSecret(secret)
		}
		if idemHash != "" {
			create.SetIdempotencyKey(idemHash)
		}
		if len(pluginDecisions) > 0 {
			create.SetPluginDecisions(pluginDecisions)
		}
		o, err := create.Save(txCtx)

		if err != nil {
			return fmt.Errorf("order.CREATE_FAILED: %w", err)
		}

		// 6) 绑定订单到卡（Reserve 后回填 order_id；上游/直发项无本地卡可绑）
		if binder, ok := uc.Inv.(interface {
			BindReserved(context.Context, uint64, []uint64) error
		}); ok {
			if err := binder.BindReserved(txCtx, o.ID, reservedIDs); err != nil {
				return err
			}
		} else {
			for _, item := range in.Items {
				if services[itemKey(item.ProductID, item.SkuID)].mode == "manual" || services[itemKey(item.ProductID, item.SkuID)].mode == "shipping" {
					continue
				}
				if upstreamItem[itemKey(item.ProductID, item.SkuID)] {
					continue
				}
				if directItem[itemKey(item.ProductID, item.SkuID)] {
					continue
				}
				if err := uc.Inv.BindOrder(txCtx, in.SubsiteID, item.ProductID, o.ID, item.Quantity); err != nil {
					return err
				}
			}
		}

		// 7) 写 order_items + order_amount_lines
		var amountSeq int32
		for _, r := range results {
			paid := int64(r.res.Total)
			fee := int64(0)
			kind := "virtual"
			if hasPhysical {
				weight := couponWeights[itemKey(r.input.ProductID, r.input.SkuID)]
				paid -= allocateCents(couponValue, allocationBefore, allocationBefore+weight, allocationBase)
				allocationBefore += weight
			}
			if services[itemKey(r.input.ProductID, r.input.SkuID)].mode == "shipping" {
				kind = "physical"
				if !shippingAssigned[r.input.ProductID] {
					fee = shippingByProduct[r.input.ProductID]
					shippingAssigned[r.input.ProductID] = true
				}
			}
			orderItem, err := client.OrderItem.Create().
				SetOrderID(o.ID).
				SetSubsiteID(in.SubsiteID).
				SetProductID(r.input.ProductID).
				SetSkuID(r.input.SkuID).
				SetUnitPrice(itemUnitPrice(r.res, r.input.Quantity)).
				SetQuantity(r.input.Quantity).
				SetAmount(int64(r.res.Total)).
				SetGoodsType(kind).SetInventoryTracked(r.inventoryTracked).SetPaidAmount(paid).SetShippingAmount(fee).
				SetProfitSnapshot(func() map[string]any {
					var markup int64
					for _, line := range r.res.Lines {
						if line.Type == "subsite_markup" {
							markup += lineAmount(line, r.input.Quantity)
						}
					}
					snapshot := map[string]any{"markup": markup}
					if cq, ok := cardQuotes[itemKey(r.input.ProductID, r.input.SkuID)]; ok {
						snapshot["card_cost_total_cents"] = cq.Quote.CostCents
					}
					return snapshot
				}()).
				SetCost(func() int64 {
					if services[itemKey(r.input.ProductID, r.input.SkuID)].mode == "reuse" {
						return 0
					}
					return r.cost
				}()).
				SetFulfillmentType(orderitem.FulfillmentType(services[itemKey(r.input.ProductID, r.input.SkuID)].mode)).
				SetDeliverySourceID(services[itemKey(r.input.ProductID, r.input.SkuID)].sourceID).
				SetProductName(services[itemKey(r.input.ProductID, r.input.SkuID)].name).
				SetSkuName(services[itemKey(r.input.ProductID, r.input.SkuID)].skuName).
				SetFormAnswers(services[itemKey(r.input.ProductID, r.input.SkuID)].answers).
				SetUpstreamSourceSnapshot(services[itemKey(r.input.ProductID, r.input.SkuID)].sourceSnapshot).
				SetFulfillmentStatus("pending").
				Save(txCtx)
			if err != nil {
				return fmt.Errorf("order.ITEM_CREATE_FAILED: %w", err)
			}

			if cq, ok := cardQuotes[itemKey(r.input.ProductID, r.input.SkuID)]; ok {
				if err := uc.freezeCardPurchase(txCtx, orderItem, cq); err != nil {
					return err
				}
			}
			if hasSMS {
				if err := uc.freezeSMSSelection(txCtx, orderItem, smsQuotes[r.input.ProductID], in, orderNo); err != nil {
					return err
				}
			}
			if kind == "physical" && orderItem.InventoryTracked {
				if err := data.MovePhysicalStock(txCtx, uc.Data, o.SubsiteID, r.input.ProductID, r.input.SkuID, o.ID, -int64(r.input.Quantity), fmt.Sprintf("reserve:%d", orderItem.ID), "下单预占"); err != nil {
					return err
				}
			}
			if fee > 0 {
				if err := client.OrderAmountLine.Create().SetOrderID(o.ID).SetItemID(orderItem.ID).SetType("shipping").SetAmount(fee).SetSeq(amountSeq).Exec(txCtx); err != nil {
					return err
				}
				amountSeq++
			}
			for _, line := range r.res.Lines {
				_, err := client.OrderAmountLine.Create().
					SetOrderID(o.ID).
					SetItemID(orderItem.ID).
					SetType(orderamountline.Type(line.Type)).
					SetAmount(lineAmount(line, r.input.Quantity)).
					SetSourceType(line.SourceType).
					SetSourceID(line.SourceID).
					SetSeq(amountSeq).
					SetMeta(line.Meta).
					Save(txCtx)
				if err != nil {
					return fmt.Errorf("order.AMOUNT_LINE_FAILED: %w", err)
				}
				amountSeq++
			}
		}

		// 7.5) 优惠券金额行 + 核销
		if couponValue > 0 {
			_, err := client.OrderAmountLine.Create().
				SetOrderID(o.ID).
				SetType(orderamountline.TypeCouponDiscount).
				SetAmount(-couponValue).
				SetSourceType("coupon").
				SetSourceID(couponID).
				SetSeq(amountSeq).
				Save(txCtx)
			if err != nil {
				return fmt.Errorf("order.COUPON_LINE_FAILED: %w", err)
			}
			if uc.Coupon != nil {
				if err := uc.Coupon.MarkUsed(txCtx, couponID, o.ID); err != nil {
					return fmt.Errorf("order.COUPON_MARK_FAILED: %w", err)
				}
			}
		}

		// 8) 状态事件溯源（初始 created）
		_, _ = client.OrderStatusEvent.Create().
			SetOrderID(o.ID).
			SetFromStatus("").
			SetToStatus(string(order.StatusPendingPayment)).
			SetEvent("created").
			SetOperator(orderstatusevent.OperatorSystem).
			SetClientIP(in.ClientIP).
			Save(txCtx)

		if in.QuoteOnly {
			result = &CreateOrderResult{TotalCents: totalCents, ShippingCents: shippingTotal, ShippingCollect: len(collectProducts) > 0, QuoteKey: quoteKey, ExpiresAt: exp, PointsTotal: pointsTotal}
			return errQuoteRollback
		}
		if err := uc.publishCreated(txCtx, o); err != nil {
			return err
		}
		if hasPhysical && totalCents == 0 {
			if err := uc.MarkPaid(txCtx, orderNo); err != nil {
				return err
			}
		}
		// 9) 积分兑换收尾：同事务扣分（幂等键 points_pay:<orderNo>；
		// 不足整单回滚）→ 直落 paid（状态机 CAS + order.paid 事件 → 自动交付）。
		if in.UsePoints {
			if err := uc.Points.PointDebitInTx(txCtx, walletport.PointEntry{
				UserID:    in.UserID,
				Direction: "out",
				Type:      "redeem",
				Amount:    pointsTotal,
				Reference: "points_pay:" + orderNo,
				OrderID:   o.ID,
				Remark:    "积分商城兑换",
			}); err != nil {
				return fmt.Errorf("order.POINTS_INSUFFICIENT: %w", err)
			}
			if err := uc.MarkPaid(txCtx, orderNo); err != nil {
				return fmt.Errorf("order.POINTS_MARK_PAID_FAILED: %w", err)
			}
		}

		result = &CreateOrderResult{
			OrderAccessToken: accessToken,
			OrderNo:          orderNo,
			ShippingCollect:  len(collectProducts) > 0,
			ShippingCents:    shippingTotal, QuoteKey: quoteKey, PointsTotal: pointsTotal,
			TotalCents: totalCents,
			ExpiresAt:  exp,
		}
		return nil
	}
	err = data.Tx(ctx, uc.Data, func(txCtx context.Context) error { return createTx(txCtx, false) })
	if errors.Is(err, errPurchaseGated) {
		err = data.PurchaseRetry(ctx, uc.Data, func(txCtx context.Context) error { return createTx(txCtx, true) })
	}
	if errors.Is(err, errQuoteRollback) {
		return result, nil
	}
	// A unique-key race must roll back all reservations before returning the first order.
	if ent.IsConstraintError(err) && in.IdempotencyKey != "" {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s:%s", in.SubsiteID, in.UserID, in.Contact, in.IdempotencyKey)))
		if prev, qerr := data.Client(ctx, uc.Data).Order.Query().Where(order.IdempotencyKey("idem-" + hex.EncodeToString(sum[:]))).Only(ctx); qerr == nil {
			if prev.RequestHash != "" && prev.RequestHash != requestHash {
				return nil, fmt.Errorf("order.FORM_INVALID: 请求内容已变化")
			}
			return uc.replayOrderResult(prev, in)
		}
	}
	return result, err
}

// publishCreated runs in the order transaction after all items have been saved.
func (uc *OrderUsecase) publishCreated(ctx context.Context, o *ent.Order) error {
	if uc.Outbox == nil {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"order_no": o.OrderNo, "order_id": o.ID,
		"subsite_id": o.SubsiteID, "user_id": o.UserID,
		"total_cents": o.TotalAmount,
	})
	if err != nil {
		return err
	}
	return uc.Outbox.Write(ctx, "order", events.OrderCreated, o.OrderNo, DedupeKey(o.OrderNo, "created"), payload)
}

// MarkPaid 支付回调事务内调用（ payment 消费）。
func (uc *OrderUsecase) MarkPaid(ctx context.Context, orderNo string) error {
	return data.Tx(ctx, uc.Data, func(ctx context.Context) error { return uc.markPaid(ctx, orderNo) })
}

func (uc *OrderUsecase) markPaid(ctx context.Context, orderNo string) error {
	client := data.Client(ctx, uc.Data)
	o, err := client.Order.Query().Where(order.OrderNo(orderNo)).Only(ctx)
	if ent.IsNotFound(err) {
		return fmt.Errorf("order.NOT_FOUND")
	}
	if err != nil {
		return err
	}
	// 幂等：已 paid 直接成功
	if o.Status == order.StatusPaid {
		return nil
	}
	if err := uc.validateSocialPayment(ctx, o.ID); err != nil {
		return err
	}
	if !Allow(string(o.Status), string(order.StatusPaid)) {
		return fmt.Errorf("order.TRANSITION_NOT_ALLOWED: %s → paid", o.Status)
	}
	// 乐观锁 CAS
	affected, err := client.Order.Update().
		Where(order.ID(o.ID), order.StatusEQ(o.Status), order.VersionEQ(o.Version)).
		SetStatus(order.StatusPaid).
		SetPaidAt(time.Now().UTC()).
		SetVersion(o.Version + 1).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("order.CONCURRENT_UPDATE")
	}
	if err := uc.settleFlashReservations(ctx, o, true); err != nil {
		return err
	}
	if o.CommerceVersion > 0 {
		if err = client.Order.UpdateOneID(o.ID).SetShippingStatus("pending").Exec(ctx); err != nil {
			return err
		}
	}
	// 状态事件溯源
	_, err = client.OrderStatusEvent.Create().
		SetOrderID(o.ID).
		SetFromStatus(string(o.Status)).
		SetToStatus(string(order.StatusPaid)).
		SetEvent("paid").
		SetOperator(orderstatusevent.OperatorSystem).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := uc.createSMSIntents(ctx, o); err != nil {
		return err
	}
	if err := uc.createSocialTasks(ctx, o); err != nil {
		return err
	}
	return uc.publishPaid(ctx, client, o)
}

// publishPaid 发布 order.paid（ procurement 订阅；payload 含 upstream 项，
// 消费方无需回查订单——跨模块查询受限）。
func (uc *OrderUsecase) publishPaid(ctx context.Context, client *ent.Client, o *ent.Order) error {
	if uc.Outbox == nil {
		return nil
	}
	items, err := client.OrderItem.Query().
		Where(orderitem.OrderID(o.ID)).
		All(ctx)
	if err != nil {
		return err
	}
	type paidItem struct {
		OrderItemID     uint64 `json:"order_item_id"`
		ProductID       uint64 `json:"product_id"`
		SkuID           uint64 `json:"sku_id"`
		Quantity        int32  `json:"quantity"`
		FulfillmentType string `json:"fulfillment_type"`
	}
	rows := []paidItem{}
	for _, it := range items {
		rows = append(rows, paidItem{
			OrderItemID: it.ID,
			ProductID:   it.ProductID,
			SkuID:       it.SkuID,
			Quantity:    it.Quantity,
			FulfillmentType: func() string {
				if it.DeliveryKind == "social_service" {
					return "social_service"
				}
				if it.DeliveryKind == "sms_activation" {
					return "sms_activation"
				}
				return string(it.FulfillmentType)
			}(),
		})
	}
	payload := map[string]any{
		"order_no":   o.OrderNo,
		"order_id":   o.ID,
		"subsite_id": o.SubsiteID,
		"user_id":    o.UserID,
		// ：归因链快照（affiliate 消费；事件自带免回查）
		"invite_l1": o.InviteL1, "invite_l2": o.InviteL2, "invite_l3": o.InviteL3,
		"total_cents": o.TotalAmount - o.ShippingAmount,
		// 毛利口径基数（amount − cost；affiliate BaseScope=profit 消费）
		"profit_cents": o.TotalAmount - o.ShippingAmount - orderCostOf(items),
		// ：分站快照（reseller 分账消费；自购快照不产生利润）
		"subsite_profit":  o.SubsiteProfit,
		"profit_eligible": o.ProfitEligible,
		"items":           rows,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return uc.Outbox.Write(ctx, "order", events.OrderPaid, o.OrderNo, DedupeKey(o.OrderNo, "paid"), raw)
}

// ListUserOrders 用户订单列表（登录态「我的订单」；offset 分页——单用户量级安全）。
func (uc *OrderUsecase) ListUserOrders(ctx context.Context, userID uint64, status string, page, size int) ([]*ent.Order, int64, error) {
	if userID == 0 {
		return nil, 0, fmt.Errorf("order.USER_REQUIRED")
	}
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 50 {
		size = 20
	}
	q := data.Client(ctx, uc.Data).Order.Query().
		Where(order.UserID(userID), order.SubsiteID(tenancy.FromContext(ctx).SubsiteID)).
		Order(ent.Desc(order.FieldID))
	if status != "" {
		q = q.Where(order.StatusEQ(order.Status(status)))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := q.Clone().WithItems().Offset((page - 1) * size).Limit(size).All(ctx)
	return rows, int64(total), err
}

// GetByOrderNo 按单号查订单。
func (uc *OrderUsecase) GetByOrderNo(ctx context.Context, orderNo string) (*ent.Order, error) {
	return data.Client(ctx, uc.Data).Order.Query().Where(order.OrderNo(orderNo)).Only(ctx)
}

// ListOrders 订单列表（游标分页）。
func (uc *OrderUsecase) ListOrders(ctx context.Context, subsiteID uint64, status string, cursor uint64, limit int32, keyword string, filters ...predicate.Order) ([]*ent.Order, error) {
	q := data.Client(ctx, uc.Data).Order.Query().
		Where(order.SubsiteID(subsiteID), order.AdminDeletedAtIsNil()).
		Order(ent.Desc(order.FieldID)).
		Limit(int(limit))
	q = q.Where(filters...)
	switch status {
	case "needs_delivery":
		q = q.Where(order.StatusIn(order.StatusPaid, order.StatusFulfilling, order.StatusPartiallyDelivered))
	case "needs_refund":
		q = q.Where(order.Or(order.StatusEQ(order.StatusRefundPending), order.HasRefundsWith(refundorder.StatusIn(refundorder.StatusCreated, refundorder.StatusProcessing))))
	case "":
	default:
		q = q.Where(order.StatusEQ(order.Status(status)))
	}
	if cursor > 0 {
		q = q.Where(order.IDLT(cursor))
	}
	if keyword = strings.TrimSpace(keyword); keyword != "" {
		q = q.Where(order.Or(order.OrderNoContains(keyword), order.ContactContains(keyword), order.GuestContactContains(keyword)))
	}
	return q.All(ctx)
}

// ── 工具 ──

func hashQueryPassword(plain string) (string, error) {
	// M1a 用 bcrypt（与 admin 登录同库）； 换 argon2
	return crypto.HashPassword(plain)
}

func nilOrZero(v uint64) *uint64 {
	if v == 0 {
		return nil
	}
	return &v
}

var _ = decimal.NewFromInt // 保持 decimal 引用（rounding 接入）

// flashCouponExclusive 券×秒杀互斥判定（settings.trade.flash_coupon_exclusive；
// 读取失败/未配置默认互斥——保守口径）。
func (uc *OrderUsecase) flashCouponExclusive(ctx context.Context, flashApplied bool) bool {
	if !flashApplied {
		return false
	}
	if uc.Settings == nil {
		return true
	}
	raw, err := uc.Settings.GetJSON(ctx, "trade", "flash_coupon_exclusive")
	if err != nil || len(raw) == 0 {
		return true
	}
	var v struct {
		Exclusive *bool `json:"flash_coupon_exclusive"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Exclusive == nil {
		return true
	}
	return *v.Exclusive
}

// resolveRefCode 推广码解析（双格式：8 位随机码 promo_code 匹配 / 旧数字 user_id）。
// 与 identity.ResolvePromoCode 同口径；模块不互相依赖（ent 直查，通道 A 免疫）。
func (uc *OrderUsecase) resolveRefCode(ctx context.Context, code string) *ent.User {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return nil
	}
	client := data.Client(ctx, uc.Data)
	if u, err := client.User.Query().Where(user.PromoCode(code)).Only(ctx); err == nil {
		return u
	}
	// 旧数字 user_id 兼容（存量推广链接）
	if isDigitStr(code) {
		var id uint64
		for _, c := range code {
			id = id*10 + uint64(c-'0')
		}
		if id > 0 {
			if u, err := client.User.Get(ctx, id); err == nil {
				return u
			}
		}
	}
	return nil
}

func isDigitStr(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// validateTradeRequirements 交易设置下单校验（settings.trade）：
// - query_password（默认 true）：下单必须设置查询密码（≥4 位）——否则客户忘记
// 密码且无联系方式时订单无法找回
// - contact_required（默认 any）：none|phone|email|qq|any——游客必须留对应
// 格式联系方式作为查询标识；登录用户已有账户可追溯，不强制
//
// 读取失败走保守默认（强制密码 + any）。
func (uc *OrderUsecase) validateTradeRequirements(ctx context.Context, in CreateOrderInput) error {
	if in.SMSQuoteID != "" && in.UserID > 0 {
		return nil
	}
	// 查询密码强制（所有下单者——含登录用户：取货三重门的核心凭证）
	if uc.queryPasswordRequired(ctx) {
		if len(in.QueryPassword) < 4 {
			return fmt.Errorf("order.QUERY_PASSWORD_REQUIRED: 请设置查询密码（至少 4 位，取货时使用）")
		}
	}
	// 联系方式（仅游客；登录用户有账户可追溯；积分兑换游客在事务内 POINTS_LOGIN 拒绝，
	// 此处跳过避免拦截语义——联系方式校验只对常规游客单生效）
	if (in.UserID == 0 || uc.contactScope(ctx) == "all") && !in.UsePoints {
		mode := uc.contactRequired(ctx)
		contact := strings.TrimSpace(in.Contact)
		if contact == "" {
			contact = strings.TrimSpace(in.GuestContact)
		}
		if mode != "none" {
			if contact == "" {
				return fmt.Errorf("order.CONTACT_REQUIRED: 请填写联系方式（%s），用于订单查询与售后", contactModeLabel(mode))
			}
			if !contactMatchesMode(contact, mode) {
				return fmt.Errorf("order.CONTACT_INVALID: 联系方式格式不符（需要%s）", contactModeLabel(mode))
			}
		}
	}
	return nil
}

// queryPasswordRequired 查询密码强制开关（settings.trade.query_password；默认 true）。
func (uc *OrderUsecase) queryPasswordRequired(ctx context.Context) bool {
	if uc.Settings == nil {
		return true
	}
	raw, err := uc.Settings.GetJSON(ctx, "trade", "query_password")
	if err != nil || len(raw) == 0 {
		return true
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return true
	}
	return v
}

// contactRequired 联系方式要求（settings.trade.contact_required；默认 any）。
func (uc *OrderUsecase) contactRequired(ctx context.Context) string {
	if uc.Settings == nil {
		return "any"
	}
	raw, err := uc.Settings.GetJSON(ctx, "trade", "contact_required")
	if err != nil || len(raw) == 0 {
		return "any"
	}
	var v string
	if json.Unmarshal(raw, &v) != nil || v == "" {
		return "any"
	}
	return v
}

// contactModeLabel 联系方式要求显示名。
func contactModeLabel(mode string) string {
	switch mode {
	case "phone":
		return "手机号"
	case "email":
		return "邮箱"
	case "qq":
		return "QQ 号"
	default:
		return "邮箱或手机号等任一联系方式"
	}
}

// contactMatchesMode 联系方式格式校验（宽松口径：any=邮箱/手机/QQ 任一）。
func contactMatchesMode(contact, mode string) bool {
	isEmail := strings.Contains(contact, "@") && strings.Contains(contact, ".")
	isPhone := len(contact) >= 7 && len(contact) <= 15 && isDigitsOrPhone(contact)
	isQQ := isDigits(contact) && len(contact) >= 5 && len(contact) <= 12
	switch mode {
	case "phone":
		return isPhone
	case "email":
		return isEmail
	case "qq":
		return isQQ
	default: // any
		return isEmail || isPhone || isQQ
	}
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isDigitsOrPhone(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && r != '+' && r != '-' && r != ' ' {
			return false
		}
	}
	return true
}

// orderCostOf 订单成本合计（order_items 无成本列——按商品 factory_price 近似；
// 精确成本随采购联动， affiliate 毛利口径以事件快照为准）。
func orderCostOf(items []*ent.OrderItem) int64 {
	return 0 // 事件侧精确毛利 M4 采购成本回填后启用；当前毛利口径 = 金额（BaseScope=amount 默认）
}

// fulfillmentTypeOf 上游代发项 → upstream（procurement 订阅 order.paid 后向上游
// 采购）；本地商品 → auto（本地卡密履约）。
func fulfillmentTypeOf(isUpstream bool) orderitem.FulfillmentType {
	if isUpstream {
		return orderitem.FulfillmentTypeUpstream
	}
	return orderitem.FulfillmentTypeAuto
}

// contactScope preserves existing sites; operators can require every buyer.
func (uc *OrderUsecase) contactScope(ctx context.Context) string {
	if uc.Settings != nil {
		raw, err := uc.Settings.GetJSON(ctx, "trade", "contact_scope")
		var scope string
		if err == nil && json.Unmarshal(raw, &scope) == nil && scope == "all" {
			return "all"
		}
	}
	return "guest"
}

// errPurchaseGated 表示商品存在必需插件要求，需放弃原事务改走购买门禁事务。
var errPurchaseGated = errors.New("order: purchase requires plugin gate")

// validatePurchaseItems 拒绝同一商品规格重复成行或数量非法，避免拆行绕过插件按行的数量判定。
// 仅在涉及必需插件规则时调用；商品行数上限沿用 CreateOrder 原有校验与错误码。
func validatePurchaseItems(in CreateOrderInput) error {
	seen := map[[2]uint64]bool{}
	for _, it := range in.Items {
		k := itemKey(it.ProductID, it.SkuID)
		if it.ProductID == 0 || it.Quantity < 1 || seen[k] {
			return fmt.Errorf("order.FORM_INVALID: 商品规格重复或数量无效")
		}
		seen[k] = true
	}
	return nil
}

// ProvideOrderUsecase 在 wire 注入依赖版构造之上接入插件购买门禁。
func ProvideOrderUsecase(d *data.Data, inv port.Inventory, gen *id.Generator, memberRate memberlevelport.RateResolver, coupon couponport.CouponResolver, cat catalogport.PricingResolver, outbox events.Writer, gate auditport.RiskGate, flash couponport.FlashResolver, promos couponport.PromotionResolver, settings settingsport.SettingsReader, reseller resellerport.Pricer, points walletport.PointsDebiter, cipher *inventory.CardCipher, plugins pluginport.PurchaseGate) *OrderUsecase {
	uc := NewOrderUsecaseDep(d, inv, gen, memberRate, coupon, cat, outbox, gate, flash, promos, settings, reseller, points, cipher)
	uc.PluginGate = plugins
	return uc
}
