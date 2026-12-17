package order

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/socialquote"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/socialtask"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplymapping"
	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	pluginport "github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/id"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/google/uuid"
	"time"
)

type SocialCipher interface {
	ContentHash(string) string
	SealOrderAccess(string, string, uint64) ([]byte, error)
	OpenOrderAccess([]byte, string, uint64) (string, error)
	Seal(string, uint64, uint64) ([]byte, error)
	Open([]byte, uint64, uint64) (string, error)
}

type frozenSocial struct {
	RetailQuoteID string                    `json:"retail_quote_id,omitempty"`
	ConnectionID  uint64                    `json:"connection_id"`
	Identity      string                    `json:"identity"`
	Request       supplyport.SocialPurchase `json:"request"`
	Hash          string                    `json:"hash"`
}

func schemaObject(schema supplyport.SocialSchema) map[string]any {
	raw, _ := json.Marshal(schema)
	var obj map[string]any
	_ = json.Unmarshal(raw, &obj)
	return obj
}
func socialHash(value any) string {
	b, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (uc *OrderUsecase) socialQuote(ctx context.Context, p *ent.Product, in CreateOrderInput) (*ent.SocialQuote, error) {
	c := data.Client(ctx, uc.Data)
	q, e := c.SocialQuote.Query().Where(socialquote.ID(in.SocialQuoteID), socialquote.Role("retail"), socialquote.ProductID(p.ID), socialquote.UserID(in.UserID), socialquote.SubsiteID(in.SubsiteID)).Only(ctx)
	if e != nil {
		return nil, fmt.Errorf("order.FORM_INVALID: 服务报价不存在或不属于当前买家")
	}
	if p.Status != 1 || p.DeliveryKind != supplyport.SocialDelivery || q.ConsumedBy != "" || q.ExpiresAt <= time.Now().Unix() || q.ProductRevision != p.LockVersion || q.ConnectionID != p.UpstreamSourceID || q.UpstreamProductID != p.UpstreamProductCode || q.CostCents <= 0 || q.AmountCents < q.CostCents || !money.SupplySettlementCurrency(q.Currency) {
		return nil, fmt.Errorf("order.FORM_INVALID: 服务报价已变化，请重新获取")
	}
	conn, e := c.SupplyConnection.Get(ctx, q.ConnectionID)
	if e != nil {
		return nil, e
	}
	m, e := c.SupplyMapping.Query().Where(supplymapping.ConnectionID(conn.ID), supplymapping.LocalProductID(p.ID), supplymapping.UpstreamProduct(p.UpstreamProductCode), supplymapping.UpstreamSku("")).Only(ctx)
	if e != nil {
		return nil, e
	}
	if string(conn.Status) != "active" || !supplyport.SupportsSocialRetail(conn.Driver, conn.ExchangeRate) || data.SocialConnectionIdentity(conn) != q.ConnectionIdentity || data.SocialRetailPricingRevision(conn, m) != q.PricingRevision {
		return nil, fmt.Errorf("order.FORM_INVALID: 服务货源或定价已变化，请重新获取报价")
	}
	return q, nil
}

// createSocialOrder creates a native retail order. Service units live only in the
// frozen parameters; the internal order item represents one purchase obligation.
func (uc *OrderUsecase) createSocialOrder(ctx context.Context, in CreateOrderInput) (*CreateOrderResult, error) {
	if in.SubsiteID == 0 {
		in.SubsiteID = tenancy.FromContext(ctx).SubsiteID
	}
	if in.SubsiteID != 0 || len(in.Items) != 1 || in.Items[0].Quantity != 1 || in.Items[0].SkuID != 0 || in.SMSQuoteID != "" || in.UsePoints || in.CouponCode != "" || in.QuoteOnly || in.IdempotencyKey == "" || len(in.ControlAnswers) > 0 || len(in.Items[0].ControlAnswers) > 0 {
		return nil, fmt.Errorf("order.FORM_INVALID: 服务须使用独立报价购买")
	}
	quoteIDs := in.SocialQuoteIDs
	if len(quoteIDs) == 0 {
		quoteIDs = []string{in.SocialQuoteID}
	}
	if len(in.SocialQuoteIDs) > 0 && quoteIDs[0] != in.SocialQuoteID {
		return nil, fmt.Errorf("order.FORM_INVALID: 报价列表不一致")
	}
	if len(quoteIDs) > 20 {
		return nil, fmt.Errorf("order.FORM_INVALID: 每批最多 20 单")
	}
	seenQuotes := map[string]bool{}
	for _, q := range quoteIDs {
		if q == "" || seenQuotes[q] {
			return nil, fmt.Errorf("order.FORM_INVALID: 报价无效或重复")
		}
		seenQuotes[q] = true
	}
	if in.UserID == 0 {
		email, err := orderaccess.EmailAddress(in.Contact)
		if err != nil || email != in.Contact || !orderaccess.SecureRequestKey(in.IdempotencyKey) {
			return nil, fmt.Errorf("order.FORM_INVALID: 请填写有效下单邮箱")
		}
	}
	if old, e := uc.ReplayOrder(ctx, in); e != nil || old != nil {
		return old, e
	}
	if uc.AccessCipher == nil || uc.Gen == nil {
		return nil, fmt.Errorf("order.CREATE_FAILED: 服务购买暂不可用")
	}
	admission, riskErr := data.ResolveOrderRisk(ctx, uc.Data, in.SubsiteID, in.UserID, in.ClientIP)
	if riskErr != nil {
		return nil, riskErr
	}
	in.ClientIP = admission.ClientIP
	if uc.Gate != nil && in.ClientIP != "" {
		if e := uc.Gate.Check(ctx, auditport.GateInput{RiskIP: in.ClientIP, UserID: in.UserID}); e != nil {
			return nil, e
		}
	}
	// 插件门禁会话先于商品行锁取得，事务结束后释放。
	var pluginSession pluginport.PurchaseSession
	if uc.PluginGate != nil {
		session, err := uc.PluginGate.Begin(ctx)
		if err != nil {
			return nil, err
		}
		pluginSession = session
		defer pluginSession.Release()
	}
	var out *CreateOrderResult
	e := data.Tx(ctx, uc.Data, func(ctx context.Context) error {
		if err := admission.Lock(ctx, uc.Data); err != nil {
			return err
		}
		c := data.Client(ctx, uc.Data)
		if old, e := uc.ReplayOrder(ctx, in); e != nil {
			return e
		} else if old != nil {
			out = old
			return nil
		}
		p, e := data.ProductForDelivery(ctx, c, 0, in.Items[0].ProductID)
		if e != nil {
			return e
		}
		if p.DeliveryKind != supplyport.SocialDelivery || p.ProductKind != supplyport.SocialProductKind || p.Status != 1 || p.UpstreamSourceID == 0 || p.GoodsType == "physical" {
			return fmt.Errorf("order.FORM_INVALID: 服务商品不可售")
		}
		hidden, e := data.HiddenCategoryIDs(ctx, c, 0)
		if e != nil {
			return e
		}
		if data.CategoryHidden(hidden, p.CategoryID) {
			return fmt.Errorf("order.FORM_INVALID: 服务商品不可售")
		}
		if e := c.Product.UpdateOneID(p.ID).AddLockVersion(0).Exec(ctx); e != nil {
			return e
		}
		p, e = c.Product.Get(ctx, p.ID)
		if e != nil {
			return e
		}
		currency, e := data.BaseCurrency(ctx, uc.Data)
		if e != nil {
			return e
		}
		if !money.SupplySettlementCurrency(currency) {
			return fmt.Errorf("order.FORM_INVALID: 服务购买仅支持 CNY 或 USD")
		}
		// 插件门禁：只有可靠读到“无必需要求”才保持原流程；要求存在但门禁不可用时拒绝。
		// 已持有商品排他锁（上方 AddLockVersion），锁定读可看到等锁期间提交的首条规则。
		required, e := data.HasPurchaseRequirementsLocked(ctx, uc.Data, 0, []uint64{p.ID})
		if e != nil {
			return e
		}
		if required {
			if pluginSession == nil {
				return fmt.Errorf("PLUGIN_UNAVAILABLE")
			}
			var level uint64
			if uc.MemberRate != nil {
				_, level, e = uc.MemberRate.EffectiveRate(ctx, in.UserID)
				if e != nil {
					return e
				}
			}
			if _, e := pluginSession.Check(ctx, pluginport.PurchaseInput{SubsiteID: 0, UserID: in.UserID, LevelID: level, Channel: "storefront", Items: []pluginport.PurchaseItem{{ProductID: p.ID, Quantity: int32(len(quoteIDs))}}}); e != nil {
				return e
			}
		}
		quotes := make([]*ent.SocialQuote, 0, len(quoteIDs))
		var amount, cost, amountUnits, costUnits int64
		preciseOrder := false
		expires := time.Now().Add(time.Duration(uc.ttlMinutes(ctx)) * time.Minute)
		for _, quoteID := range quoteIDs {
			one := in
			one.SocialQuoteID = quoteID
			q, err := uc.socialQuote(ctx, p, one)
			if err != nil {
				return err
			}
			if q.Currency != currency {
				return fmt.Errorf("order.FORM_INVALID: 报价币种已变化，请重新报价")
			}
			if !money.ValidCents(amount+q.AmountCents) || !money.ValidCents(cost+q.CostCents) {
				return fmt.Errorf("order.FORM_INVALID: 订单金额超限")
			}
			if len(quotes) == 0 {
				preciseOrder = q.AmountUnits > 0
			} else if preciseOrder != (q.AmountUnits > 0) {
				return fmt.Errorf("order.FORM_INVALID: 不能混用不同精度的服务报价")
			}
			amountUnits += money.ResolveUnits(q.AmountUnits, q.AmountCents)
			costUnits += money.ResolveUnits(q.CostUnits, q.CostCents)
			if !money.ValidUnits(amountUnits) || !money.ValidUnits(costUnits) {
				return fmt.Errorf("order.FORM_INVALID: 精确订单金额超限")
			}
			amount = money.CeilCents(amountUnits)
			cost = money.CeilCents(costUnits)
			if deadline := time.Unix(q.ExpiresAt, 0); deadline.Before(expires) {
				expires = deadline
			}
			quotes = append(quotes, q)
		}
		snow, e := uc.Gen.Next()
		if e != nil {
			return e
		}
		no := id.FormatNo("S", snow)
		if !preciseOrder {
			amountUnits, costUnits = 0, 0
		}
		if preciseOrder && in.UserID == 0 && amountUnits%money.UnitsPerCent != 0 {
			return fmt.Errorf("order.FORM_INVALID: 此金额需要五位精度余额付款，请先登录充值")
		}
		if e := admission.Check(ctx, uc.Data); e != nil {
			return e
		}
		create := c.Order.Create().SetOrderNo(no).SetUserID(in.UserID).SetSubsiteID(0).SetStatus("pending_payment").SetTotalAmount(amount).SetCost(cost).SetTotalUnits(amountUnits).SetCostUnits(costUnits).SetBaseCurrency(currency).SetContact(in.Contact).SetGuestContact(in.GuestContact).SetClientIP(in.ClientIP).SetRiskIP(auditport.NormalizeIP(in.ClientIP)).SetExpiredAt(expires).SetRequestHash(orderRequestHash(in)).SetIdempotencyKey(orderIdemHash(in)).SetProfitEligible(false)
		var accessToken string
		if in.UserID == 0 {
			accessToken, e = orderaccess.NewToken()
			if e != nil {
				return e
			}
			secret, err := uc.AccessCipher.SealOrderAccess(accessToken, no, 0)
			if err != nil {
				return err
			}
			create.SetOrderAccessTokenHash(orderaccess.TokenHash(0, no, accessToken)).SetOrderAccessTokenSecret(secret)
		}
		o, e := create.Save(ctx)
		if e != nil {
			return e
		}
		for index, q := range quotes {
			raw, e := uc.AccessCipher.Open(q.ParamsCipher, q.ProductID, q.SubsiteID)
			if e != nil {
				return e
			}
			var params supplyport.SocialParameters
			if json.Unmarshal([]byte(raw), &params) != nil {
				return fmt.Errorf("order.FORM_INVALID: 报价参数无法读取")
			}
			var schema supplyport.SocialSchema
			if json.Unmarshal([]byte(q.SchemaJSON), &schema) != nil {
				return fmt.Errorf("order.FORM_INVALID: 报价定义无法读取")
			}
			if _, _, e := supplyport.ValidateSocialParameters(schema, params); e != nil {
				return e
			}
			source, e := data.CaptureUpstreamSource(ctx, c, q.ConnectionID, q.UpstreamProductID, "", "order")
			if e != nil {
				return e
			}
			it, e := c.OrderItem.Create().SetUpstreamSourceSnapshot(source).SetOrderID(o.ID).SetSubsiteID(0).SetProductID(p.ID).SetProductName(p.Name).SetDeliveryKind(supplyport.SocialDelivery).SetSocialSchema(schemaObject(schema)).SetQuantity(1).SetUnitPrice(q.AmountCents).SetAmount(q.AmountCents).SetAmountUnits(q.AmountUnits).SetCost(q.CostCents).SetCostUnits(q.CostUnits).SetPaidAmount(q.AmountCents).SetPaidUnits(q.AmountUnits).SetGoodsType("virtual").SetFulfillmentType("upstream").SetFulfillmentStatus("pending").Save(ctx)
			if e != nil {
				return e
			}
			request := supplyport.SocialPurchase{QuoteID: q.SupplyQuoteID, ProductID: q.UpstreamProductID, SchemaRevision: q.SchemaRevision, Parameters: params, DownstreamOrderNo: "social_" + uuid.NewString(), RequiredCapability: supplyport.SocialCapability, MaxSupplyAmountCents: supplyport.Integer(q.CostCents), MaxSupplyAmountUnits: supplyport.Integer(q.CostUnits), Currency: q.Currency}
			frozen := frozenSocial{RetailQuoteID: q.ID, ConnectionID: q.ConnectionID, Identity: q.ConnectionIdentity, Request: request, Hash: socialHash(request)}
			b, _ := json.Marshal(frozen)
			sealed, e := uc.AccessCipher.Seal(string(b), it.ID, o.SubsiteID)
			if e != nil {
				return e
			}
			if e = c.OrderItem.UpdateOneID(it.ID).SetSocialPurchaseSnapshot(base64.RawStdEncoding.EncodeToString(sealed)).Exec(ctx); e != nil {
				return e
			}
			n, e := c.SocialQuote.Update().Where(socialquote.ID(q.ID), socialquote.ConsumedBy(""), socialquote.ExpiresAtGT(time.Now().Unix())).SetConsumedBy(no).Save(ctx)
			if e != nil {
				return e
			}
			if n != 1 {
				return fmt.Errorf("order.FORM_INVALID: 报价已使用")
			}
			if e = c.OrderAmountLine.Create().SetOrderID(o.ID).SetItemID(it.ID).SetType("base_price").SetAmount(q.AmountCents).SetAmountUnits(q.AmountUnits).SetSourceType("social_quote").SetSeq(int32(index + 1)).Exec(ctx); e != nil {
				return e
			}
		}
		if e = c.OrderStatusEvent.Create().SetOrderID(o.ID).SetFromStatus("").SetToStatus("pending_payment").SetEvent("created").SetOperator("system").Exec(ctx); e != nil {
			return e
		}
		if e = uc.publishCreated(ctx, o); e != nil {
			return e
		}
		out = &CreateOrderResult{OrderNo: no, TotalCents: amount, ExpiresAt: expires, OrderAccessToken: accessToken}
		return nil
	})
	if e != nil && ent.IsConstraintError(e) {
		if replay, replayErr := uc.ReplayOrder(ctx, in); replayErr != nil || replay != nil {
			return replay, replayErr
		}
	}
	return out, e
}
func (uc *OrderUsecase) readFrozenSocial(it *ent.OrderItem) (frozenSocial, error) {
	var f frozenSocial
	if uc.AccessCipher == nil {
		return f, fmt.Errorf("social cipher unavailable")
	}
	sealed, e := base64.RawStdEncoding.DecodeString(it.SocialPurchaseSnapshot)
	if e != nil {
		return f, e
	}
	raw, e := uc.AccessCipher.Open(sealed, it.ID, it.SubsiteID)
	if e != nil {
		return f, e
	}
	if json.Unmarshal([]byte(raw), &f) != nil || f.Hash != socialHash(f.Request) || f.Request.DownstreamOrderNo == "" {
		return f, fmt.Errorf("invalid social purchase snapshot")
	}
	return f, nil
}

// socialOrderAnswers reads the original encrypted purchase, including completed
// and unpaid orders. Only buyer-entered fields are returned, never supplier IDs,
// quote IDs, account credentials or wholesale prices.
func (uc *OrderUsecase) socialOrderAnswers(it *ent.OrderItem) ([]map[string]string, error) {
	if it.DeliveryKind != supplyport.SocialDelivery || it.SocialPurchaseSnapshot == "" {
		return nil, nil
	}
	frozen, err := uc.readFrozenSocial(it)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(it.SocialSchema)
	if err != nil {
		return nil, err
	}
	var schema supplyport.SocialSchema
	if json.Unmarshal(raw, &schema) != nil || schema.Version != 1 {
		return nil, fmt.Errorf("invalid saved social schema")
	}
	answers := make([]map[string]string, 0, len(schema.Fields))
	for _, field := range schema.Fields {
		value, exists := frozen.Request.Parameters[field.Key]
		if !exists {
			continue
		}
		label := field.Label
		if label == "" {
			label = map[string]string{"link": "目标链接", "quantity": "服务数量", "comments": "评论内容", "username": "用户名"}[field.Key]
			if label == "" {
				label = field.Key
			}
		}
		answers = append(answers, map[string]string{"id": field.Key, "name": label, "type": field.Type, "value": value})
	}
	return answers, nil
}

func (uc *OrderUsecase) validateSocialPayment(ctx context.Context, oid uint64) error {
	c := data.Client(ctx, uc.Data)
	items, e := c.OrderItem.Query().Where(orderitem.OrderID(oid), orderitem.DeliveryKind(supplyport.SocialDelivery)).All(ctx)
	if e != nil {
		return e
	}
	for _, it := range items {
		o, e := c.Order.Get(ctx, oid)
		if e != nil {
			return e
		}
		f, e := uc.readFrozenSocial(it)
		if e != nil {
			return e
		}
		query := c.SocialQuote.Query().Where(socialquote.Role("retail"), socialquote.ConsumedBy(o.OrderNo), socialquote.UserID(o.UserID), socialquote.ProductID(it.ProductID))
		if f.RetailQuoteID != "" {
			query = query.Where(socialquote.ID(f.RetailQuoteID))
		}
		q, e := query.Only(ctx)
		if e != nil || q.ExpiresAt <= time.Now().Unix() {
			return fmt.Errorf("服务报价已过期，请重新下单")
		}
		conn, e := c.SupplyConnection.Get(ctx, f.ConnectionID)
		if e != nil {
			return e
		}
		if data.SocialConnectionIdentity(conn) != f.Identity || string(conn.Status) != "active" {
			return fmt.Errorf("服务货源账号已变化，请重新下单")
		}
		p, e := c.Product.Get(ctx, it.ProductID)
		if e != nil {
			return e
		}
		m, e := c.SupplyMapping.Query().Where(supplymapping.ConnectionID(conn.ID), supplymapping.LocalProductID(p.ID), supplymapping.UpstreamProduct(f.Request.ProductID), supplymapping.UpstreamSku("")).Only(ctx)
		if e != nil {
			return e
		}
		if p.LockVersion != q.ProductRevision || p.Status != 1 || p.UpstreamSourceID != conn.ID || p.UpstreamProductCode != f.Request.ProductID || data.SocialRetailPricingRevision(conn, m) != q.PricingRevision || q.AmountUnits != it.AmountUnits || q.AmountUnits != it.PaidUnits || q.CostUnits != int64(f.Request.MaxSupplyAmountUnits) || q.AmountCents != it.Amount || q.CostCents != int64(f.Request.MaxSupplyAmountCents) || q.SupplyQuoteID != f.Request.QuoteID || q.Currency != o.BaseCurrency || f.Request.Currency != q.Currency {
			return fmt.Errorf("服务商品或定价已变化，请重新下单")
		}
		if q.Currency == "USD" && conn.Driver == "zcard" {
			gateway, ok := uc.StockGate.(supplyport.SocialClientGateway)
			if !ok {
				return fmt.Errorf("USD 服务供货连接不可用")
			}
			client, err := gateway.OpenSocial(ctx, conn.ID)
			if err != nil {
				return err
			}
			quoteContext := supplyport.WithSettlementPrecision(ctx, money.UnitPrecision)
			current, err := client.QuoteSocial(quoteContext, f.Request.ProductID, f.Request.Parameters, f.Request.SchemaRevision)
			if err != nil {
				return err
			}
			if current == nil || current.Currency != q.Currency || current.AmountCents != f.Request.MaxSupplyAmountCents || current.AmountUnits != f.Request.MaxSupplyAmountUnits {
				return fmt.Errorf("USD 服务供货报价已变化，请重新下单")
			}
		}

	}
	return nil
}
func (uc *OrderUsecase) createSocialTasks(ctx context.Context, o *ent.Order) error {
	c := data.Client(ctx, uc.Data)
	items, e := c.OrderItem.Query().Where(orderitem.OrderID(o.ID), orderitem.DeliveryKind(supplyport.SocialDelivery)).All(ctx)
	if e != nil {
		return e
	}
	for _, it := range items {
		exists, e := c.SocialTask.Query().Where(socialtask.Role("retail"), socialtask.OrderItemID(it.ID)).Exist(ctx)
		if e != nil {
			return e
		}
		if exists {
			continue
		}
		if !money.SupplySettlementCurrency(o.BaseCurrency) || o.TotalAmount <= 0 || len(items) > 20 {
			return fmt.Errorf("invalid social retail order")
		}
		f, e := uc.readFrozenSocial(it)
		if e != nil {
			return e
		}
		conn, e := c.SupplyConnection.Get(ctx, f.ConnectionID)
		if e != nil {
			return e
		}
		if data.SocialConnectionIdentity(conn) != f.Identity {
			return fmt.Errorf("social account changed")
		}
		b, _ := json.Marshal(f.Request)
		sealed, e := uc.AccessCipher.Seal(string(b), it.ID, o.SubsiteID)
		if e != nil {
			return e
		}
		e = c.SocialTask.Create().SetID(uuid.NewString()).SetRole("retail").SetCurrency(o.BaseCurrency).SetSubsiteID(o.SubsiteID).SetOrderID(o.ID).SetOrderItemID(it.ID).SetProductID(it.ProductID).SetUserID(o.UserID).SetConnectionID(f.ConnectionID).SetConnectionIdentity(f.Identity).SetQuoteID(f.Request.QuoteID).SetSchemaRevision(f.Request.SchemaRevision).SetRequestNo(f.Request.DownstreamOrderNo).SetRequestHash(f.Hash).SetRequestCipher(sealed).SetUpstreamProductID(f.Request.ProductID).SetRetailPaidAmount(it.PaidAmount).SetRetailPaidUnits(it.PaidUnits).SetCostCents(int64(f.Request.MaxSupplyAmountCents)).SetCostUnits(int64(f.Request.MaxSupplyAmountUnits)).Exec(ctx)
		if e != nil {
			return e
		}
	}
	return nil
}
