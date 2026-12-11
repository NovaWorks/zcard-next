package order

import (
	"context"
	"encoding/json"
	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/order"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplymapping"
	"github.com/NovaWorks/zcard-next/server/internal/mods/captcha"
	"github.com/NovaWorks/zcard-next/server/internal/mods/identity"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/orderaccess"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"
	"time"
)

type StoreSocialProductService struct {
	storefrontv1.UnimplementedStoreSocialProductServiceServer
	uc      *OrderUsecase
	captcha *captcha.Service
}

func NewStoreSocialProductService(uc *OrderUsecase, cap *captcha.Service) *StoreSocialProductService {
	return &StoreSocialProductService{uc: uc, captcha: cap}
}
func socialBuyer(ctx context.Context) (uint64, error) {
	if tr, ok := transport.FromServerContext(ctx); ok {
		tr.ReplyHeader().Set("Cache-Control", "no-store, private")
	}
	claims := identity.ClaimsFromContext(ctx)
	if claims != nil && (claims.Subject == 0 || claims.Realm != authn.RealmUser) {
		return 0, errors.Unauthorized("social.LOGIN_REQUIRED", "登录状态无效，请重新打开页面")
	}
	if tenancy.FromContext(ctx).SubsiteID != 0 {
		return 0, errors.BadRequest("social.MAIN_SITE_ONLY", "服务目前仅支持主站")
	}
	if claims == nil {
		return 0, nil
	}
	return claims.Subject, nil
}
func (s *StoreSocialProductService) product(ctx context.Context, id uint64, pageSlug ...string) (*ent.Product, supplyport.SocialClient, error) {
	if _, e := socialBuyer(ctx); e != nil {
		return nil, nil, e
	}
	currency, e := data.BaseCurrency(ctx, s.uc.Data)
	if e != nil {
		return nil, nil, e
	}
	if !money.SupplySettlementCurrency(currency) {
		return nil, nil, errors.BadRequest("social.CURRENCY_UNSUPPORTED", "服务购买仅支持 CNY 或 USD")
	}
	c := data.Client(ctx, s.uc.Data)
	p, e := data.ProductForDelivery(ctx, c, 0, id)
	if e != nil || p.DeliveryKind != supplyport.SocialDelivery || p.ProductKind != supplyport.SocialProductKind || p.Status != 1 || p.UpstreamSourceID == 0 {
		return nil, nil, errors.NotFound("social.PRODUCT_UNAVAILABLE", "服务商品不可售")
	}
	hidden, e := data.HiddenCategoryIDs(ctx, c, 0)
	if e != nil {
		return nil, nil, e
	}
	if data.CategoryHidden(hidden, p.CategoryID) {
		return nil, nil, errors.NotFound("social.PRODUCT_UNAVAILABLE", "服务商品不可售")
	}
	if len(pageSlug) > 0 && pageSlug[0] != "" {
		pageConn, pageCfg, err := data.FindSocialPage(ctx, c, pageSlug[0])
		if err != nil {
			return nil, nil, err
		}
		if pageCfg.Kind == "sms" || pageConn == nil || pageConn.ID != p.UpstreamSourceID {
			return nil, nil, errors.NotFound("social.PRODUCT_UNAVAILABLE", "服务不属于当前页面或页面已关闭")
		}
		allowed, scoped, err := data.SocialPageCategories(ctx, c, pageCfg)
		if err != nil {
			return nil, nil, err
		}
		if scoped {
			found := false
			for _, id := range allowed {
				if id == p.CategoryID {
					found = true
					break
				}
			}
			if !found {
				return nil, nil, errors.NotFound("social.PRODUCT_UNAVAILABLE", "服务未在当前页面开放")
			}
		}
	}
	conn, e := c.SupplyConnection.Get(ctx, p.UpstreamSourceID)
	if e != nil || string(conn.Status) != "active" || !supplyport.SupportsSocialRetail(conn.Driver, conn.ExchangeRate) {
		return nil, nil, errors.BadRequest("social.CONNECTION_UNAVAILABLE", "服务货源暂不可购")
	}
	gw, ok := s.uc.StockGate.(supplyport.SocialClientGateway)
	if !ok {
		return nil, nil, errors.ServiceUnavailable("social.UNAVAILABLE", "服务暂不可用")
	}
	client, e := gw.OpenSocial(ctx, p.UpstreamSourceID)
	return p, client, e
}
func (s *StoreSocialProductService) Schema(ctx context.Context, req *storefrontv1.SocialProductRequest) (*structpb.Struct, error) {
	p, client, e := s.product(ctx, req.ProductId, req.PageSlug)
	if e != nil {
		return nil, e
	}
	schema, e := client.SocialSchema(ctx, p.UpstreamProductCode)
	if e != nil {
		return nil, e
	}
	b, e := json.Marshal(schema)
	if e != nil {
		return nil, e
	}
	var obj map[string]any
	if json.Unmarshal(b, &obj) != nil {
		return nil, errors.InternalServer("social.INVALID_SCHEMA", "服务定义无法读取")
	}
	return structpb.NewStruct(obj)
}
func (s *StoreSocialProductService) Quote(ctx context.Context, req *storefrontv1.SocialRetailQuoteRequest) (*storefrontv1.SocialRetailQuoteReply, error) {
	uid, e := socialBuyer(ctx)
	if e != nil {
		return nil, e
	}
	if e := s.uc.requireGuestCheckout(ctx, uid); e != nil {
		return nil, e
	}
	p, client, e := s.product(ctx, req.ProductId, req.PageSlug)
	if e != nil {
		return nil, e
	}
	if s.uc.AccessCipher == nil {
		return nil, errors.ServiceUnavailable("social.UNAVAILABLE", "服务暂不可用")
	}
	c := data.Client(ctx, s.uc.Data)
	conn, e := c.SupplyConnection.Get(ctx, p.UpstreamSourceID)
	if e != nil {
		return nil, e
	}
	currency, e := data.BaseCurrency(ctx, s.uc.Data)
	if e != nil {
		return nil, e
	}
	identity := data.SocialConnectionIdentity(conn)
	schema, e := client.SocialSchema(ctx, p.UpstreamProductCode)
	if e != nil {
		return nil, e
	}
	if schema == nil || schema.Version != 1 || schema.Revision == "" || !schema.Purchasable {
		return nil, errors.BadRequest("social.NOT_PURCHASABLE", "此服务暂不支持购买")
	}
	if req.SchemaRevision != schema.Revision {
		return nil, errors.Conflict("social.SCHEMA_CHANGED", "服务规则已更新，请刷新后填写")
	}
	params, quantity, e := supplyport.ValidateSocialParameters(*schema, supplyport.SocialParameters(req.Parameters))
	if e != nil {
		return nil, errors.BadRequest("social.INVALID_PARAMETERS", e.Error())
	}
	if req.SettlementPrecision != 0 && req.SettlementPrecision != 5 {
		return nil, errors.BadRequest("social.INVALID_PRECISION", "结算精度不支持")
	}
	precision := int(req.SettlementPrecision)
	if currency == "USD" {
		precision = money.UnitPrecision
	}
	ctx = supplyport.WithSettlementPrecision(ctx, precision)
	quote, e := client.QuoteSocial(ctx, p.UpstreamProductCode, params, schema.Revision)
	if e != nil {
		return nil, e
	}
	if quote == nil || quote.QuoteID == "" || quote.ProductID != p.UpstreamProductCode || quote.SchemaRevision != schema.Revision || quote.Currency != currency || quote.AmountCents <= 0 || !money.ValidCents(int64(quote.AmountCents)) || quote.ExpiresAt <= supplyport.Integer(time.Now().Unix()) || socialHash(quote.Parameters) != socialHash(params) {
		return nil, errors.BadRequest("social.INVALID_QUOTE", "供货报价无效，请稍后重试")
	}
	pricer, ok := s.uc.StockGate.(interface {
		PriceSocialRetail(context.Context, uint64, uint64, *supplyport.SocialQuote) (int64, string, string, error)
	})
	if !ok {
		return nil, errors.ServiceUnavailable("social.PRICING_UNAVAILABLE", "服务定价尚未配置")
	}
	if precision == money.UnitPrecision && quote.AmountUnits <= 0 {
		return nil, errors.BadRequest("social.PRECISION_UNSUPPORTED", "供货端尚未支持五位精度实际结算，请先升级供货端")
	}
	amount, calculatedAmount, pricingRevision, e := pricer.PriceSocialRetail(ctx, p.UpstreamSourceID, p.ID, quote)
	if e != nil {
		return nil, e
	}
	if amount < int64(quote.AmountCents) || !money.ValidCents(amount) {
		return nil, errors.BadRequest("social.INVALID_PRICE", "服务总价无效")
	}
	amountUnits := int64(0)
	if quote.AmountUnits > 0 {
		amountUnits, e = money.DecimalUnits(calculatedAmount)
		if e != nil || amountUnits <= 0 {
			return nil, errors.BadRequest("social.INVALID_PRICE", "精确报价无效")
		}
	}
	raw, _ := json.Marshal(params)
	sealed, e := s.uc.AccessCipher.Seal(string(raw), p.ID, p.SubsiteID)
	if e != nil {
		return nil, e
	}
	schemaJSON, _ := json.Marshal(schema)
	id := uuid.NewString()
	expires := int64(quote.ExpiresAt)
	if cap := time.Now().Add(5 * time.Minute).Unix(); expires > cap {
		expires = cap
	}
	e = data.Tx(ctx, s.uc.Data, func(ctx context.Context) error {
		c := data.Client(ctx, s.uc.Data)
		if e := c.Product.UpdateOneID(p.ID).AddLockVersion(0).Exec(ctx); e != nil {
			return e
		}
		current, e := c.Product.Get(ctx, p.ID)
		if e != nil {
			return e
		}
		currentConn, e := c.SupplyConnection.Get(ctx, conn.ID)
		if e != nil {
			return e
		}
		m, e := c.SupplyMapping.Query().Where(supplymapping.ConnectionID(conn.ID), supplymapping.LocalProductID(p.ID), supplymapping.UpstreamProduct(p.UpstreamProductCode), supplymapping.UpstreamSku("")).Only(ctx)
		if e != nil {
			return e
		}
		if current.LockVersion != p.LockVersion || current.Status != 1 || current.UpstreamSourceID != conn.ID || current.UpstreamProductCode != p.UpstreamProductCode || identity != data.SocialConnectionIdentity(currentConn) || pricingRevision != data.SocialRetailPricingRevision(currentConn, m) {
			return errors.Conflict("social.QUOTE_CHANGED", "服务或定价已变化，请重新报价")
		}
		return c.SocialQuote.Create().SetID(id).SetRole("retail").SetUserID(uid).SetSubsiteID(0).SetProductID(p.ID).SetConnectionID(conn.ID).SetConnectionIdentity(identity).SetProductRevision(p.LockVersion).SetSchemaRevision(schema.Revision).SetPricingRevision(pricingRevision).SetUpstreamProductID(p.UpstreamProductCode).SetParamsCipher(sealed).SetSchemaJSON(string(schemaJSON)).SetSupplyQuoteID(quote.QuoteID).SetCurrency(currency).SetAmountCents(amount).SetCostCents(int64(quote.AmountCents)).SetAmountUnits(amountUnits).SetCostUnits(int64(quote.AmountUnits)).SetExpiresAt(expires).Exec(ctx)
	})
	if e != nil {
		return nil, e
	}
	return &storefrontv1.SocialRetailQuoteReply{QuoteId: id, AmountCents: amount, CalculatedAmount: calculatedAmount, PayableAmount: money.FormatUnits(money.ResolveUnits(amountUnits, amount)), Currency: currency, ExpiresAt: expires, Quantity: quantity}, nil
}
func (s *StoreSocialProductService) Buy(ctx context.Context, req *storefrontv1.SocialRetailBuyRequest) (*storefrontv1.CreateOrderReply, error) {
	uid, e := socialBuyer(ctx)
	if e != nil {
		return nil, e
	}
	if _, e := uuid.Parse(req.RequestId); e != nil {
		return nil, errors.BadRequest("social.REQUEST_ID", "购买请求标识无效")
	}
	input := CreateOrderInput{SocialQuoteID: req.QuoteId, SocialQuoteIDs: req.QuoteIds, UserID: uid, SubsiteID: 0, ClientIP: orderClientIP(ctx), IdempotencyKey: "social_" + req.RequestId, Items: []OrderItemInput{{ProductID: req.ProductId, Quantity: 1}}}
	if len(req.QuoteIds) > 0 {
		if req.QuoteId != "" || len(req.QuoteIds) > 20 {
			return nil, errors.BadRequest("social.INVALID_QUOTES", "每次最多购买 20 条链接，请重新报价")
		}
		input.SocialQuoteID = req.QuoteIds[0]
	}
	if input.SocialQuoteID == "" {
		return nil, errors.BadRequest("social.INVALID_QUOTES", "请先获取服务报价")
	}
	for _, quoteID := range req.QuoteIds {
		if quoteID == "" || len(quoteID) > 64 {
			return nil, errors.BadRequest("social.INVALID_QUOTES", "服务报价无效")
		}
	}
	if uid == 0 {
		email, err := orderaccess.EmailAddress(req.GuestContact)
		if err != nil || !orderaccess.SecureRequestKey(req.RequestId) {
			return nil, errors.BadRequest("social.GUEST_CONTACT", "请填写有效邮箱以便查询订单")
		}
		input.Contact = email
		input.GuestContact = email
		input.IdempotencyKey = req.RequestId
	}
	previous, err := s.uc.ReplayOrder(ctx, input)
	if err != nil {
		return nil, mapOrderErr(err)
	}
	if previous != nil {
		o, err := data.Client(ctx, s.uc.Data).Order.Query().Where(order.OrderNo(previous.OrderNo)).Only(ctx)
		if err != nil {
			return nil, err
		}
		return &storefrontv1.CreateOrderReply{OrderNo: previous.OrderNo, TotalCents: previous.TotalCents, TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)), ExpiresAt: previous.ExpiresAt.Unix(), OrderAccessToken: previous.OrderAccessToken}, nil
	}
	if err := s.uc.requireGuestCheckout(ctx, uid); err != nil {
		return nil, err
	}
	if uid == 0 && s.captcha != nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneOrder, req.CaptchaId, req.CaptchaCode); err != nil {
			return nil, err
		}
	}
	if req.PageSlug != "" {
		if _, _, err := s.product(ctx, req.ProductId, req.PageSlug); err != nil {
			return nil, err
		}
	}
	result, e := s.uc.CreateOrder(ctx, input)
	if e != nil {
		return nil, mapOrderErr(e)
	}
	o, err := data.Client(ctx, s.uc.Data).Order.Query().Where(order.OrderNo(result.OrderNo)).Only(ctx)
	if err != nil {
		return nil, err
	}
	return &storefrontv1.CreateOrderReply{OrderNo: result.OrderNo, TotalCents: result.TotalCents, TotalAmount: money.FormatUnits(money.ResolveUnits(o.TotalUnits, o.TotalAmount)), ExpiresAt: result.ExpiresAt.Unix(), OrderAccessToken: result.OrderAccessToken}, nil
}
