package order

import (
	"context"
	"encoding/json"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"strconv"
	"strings"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/category"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/predicate"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/product"
	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
	"google.golang.org/protobuf/types/known/structpb"
)

// Page reads only the local catalog. Public browsing cannot create provider
// quotes, expose source credentials, or broaden category visibility.
func (s *StoreSocialProductService) Page(ctx context.Context, req *storefrontv1.SocialPageRequest) (*storefrontv1.SocialPageReply, error) {
	if tr, ok := transport.FromServerContext(ctx); ok {
		tr.ReplyHeader().Set("Cache-Control", "no-store")
	}
	if tenancy.FromContext(ctx).SubsiteID != 0 {
		return nil, errors.NotFound("social.PAGE_NOT_FOUND", "服务页面不存在")
	}
	currency, e := data.BaseCurrency(ctx, s.uc.Data)
	if e != nil {
		return nil, e
	}
	if !money.SupplySettlementCurrency(currency) {
		return nil, errors.BadRequest("social.CURRENCY_UNSUPPORTED", "服务购买仅支持 CNY 或 USD")
	}
	c := data.Client(ctx, s.uc.Data)
	conn, cfg, err := data.FindSocialPage(ctx, c, req.Slug)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, errors.NotFound("social.PAGE_NOT_FOUND", "服务页面不存在")
	}
	if cfg.Kind == "sms" {
		if currency != "CNY" {
			return nil, errors.BadRequest("sms.CURRENCY_UNSUPPORTED", "短信购买仅支持 CNY")
		}
		return s.smsPage(ctx, conn, cfg)
	}
	if !supplyport.SupportsSocialRetail(conn.Driver, conn.ExchangeRate) {
		return nil, errors.NotFound("social.PAGE_NOT_FOUND", "服务页面不存在")
	}
	hidden, err := data.HiddenCategoryIDs(ctx, c, 0)
	if err != nil {
		return nil, err
	}
	base := []predicate.Product{product.SubsiteID(0), product.Status(1), product.ProductKind(supplyport.SocialProductKind), product.DeliveryKind(supplyport.SocialDelivery), product.UpstreamSourceID(conn.ID), data.VisibleProductCategory(hidden)}
	allowed, scoped, err := data.SocialPageCategories(ctx, c, cfg)
	if err != nil {
		return nil, err
	}
	if scoped {
		base = append(base, product.CategoryIDIn(allowed...))
	}
	// Categories are derived from this connection's visible products, not from
	// the requested page of search results.
	grouped, err := c.Product.Query().Where(base...).Select(product.FieldCategoryID).Unique(true).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uint64, 0, len(grouped))
	for _, value := range grouped {
		if value.CategoryID > 0 {
			ids = append(ids, value.CategoryID)
		}
	}
	cats := []*ent.Category{}
	if len(ids) > 0 {
		cats, err = c.Category.Query().Where(category.SubsiteID(0), category.IDIn(ids...)).Order(ent.Asc(category.FieldSort), ent.Asc(category.FieldID)).All(ctx)
		if err != nil {
			return nil, err
		}
	}
	filters := append([]predicate.Product{}, base...)
	keyword := strings.TrimSpace(req.Keyword)
	if len([]rune(keyword)) > 100 {
		return nil, errors.BadRequest("social.INVALID_SEARCH", "搜索内容过长")
	}
	if keyword != "" {
		if id, e := strconv.ParseUint(strings.TrimPrefix(strings.ToUpper(keyword), "S"), 10, 64); e == nil && id > 0 {
			filters = append(filters, product.ID(id))
		} else {
			filters = append(filters, product.NameContainsFold(keyword))
		}
	}
	if req.CategoryId > 0 {
		descendants, e := data.CategoryDescendants(ctx, c, []uint64{req.CategoryId})
		if e != nil {
			return nil, e
		}
		filters = append(filters, product.CategoryIDIn(descendants...))
	}
	platforms := map[string][]string{"telegram": {"telegram", "电报"}, "tiktok": {"tiktok", "抖音"}, "twitter": {"twitter", "推特", "x-twitter"}, "facebook": {"facebook", "脸书"}, "instagram": {"instagram", "ins "}, "youtube": {"youtube", "油管"}, "whatsapp": {"whatsapp"}, "threads": {"threads"}, "shopee": {"shopee", "虾皮"}}
	if req.Platform != "" && req.Platform != "all" {
		names, ok := platforms[req.Platform]
		if !ok {
			return nil, errors.BadRequest("social.INVALID_PLATFORM", "不支持的平台")
		}
		var matches []predicate.Product
		for _, name := range names {
			matches = append(matches, product.NameContainsFold(name))
		}
		for _, cat := range cats {
			for _, name := range names {
				if strings.Contains(strings.ToLower(cat.Name), name) {
					matches = append(matches, product.CategoryID(cat.ID))
					break
				}
			}
		}
		filters = append(filters, product.Or(matches...))
	}
	page, size := req.Page, req.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 100
	}
	if size > 200 {
		size = 200
	}
	if page > 100000 {
		return nil, errors.BadRequest("social.INVALID_PAGE", "页码超出范围")
	}
	total, err := c.Product.Query().Where(filters...).Count(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.Product.Query().Where(filters...).Order(ent.Asc(product.FieldSort), ent.Asc(product.FieldID)).Offset(int(page-1) * int(size)).Limit(int(size)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := &storefrontv1.SocialPageReply{Kind: "social", Slug: cfg.Slug, Title: cfg.Title, PageKey: socialHash([]any{conn.ID, data.SocialConnectionIdentity(conn), cfg.CategoryIDs}), Total: int64(total), Page: page, PageSize: size, Items: []*storefrontv1.Product{}, Categories: []*storefrontv1.CategoryItem{}}
	for _, cat := range cats {
		out.Categories = append(out.Categories, &storefrontv1.CategoryItem{Id: cat.ID, Name: cat.Name, Icon: cat.Icon, ParentId: cat.ParentID})
	}
	display := map[uint64]catalogport.SocialDisplayPrice{}
	if reader, ok := s.uc.StockGate.(catalogport.SocialDisplayPriceReader); ok {
		products := make([]catalogport.Product, 0, len(rows))
		for _, p := range rows {
			products = append(products, catalogport.Product{ID: p.ID, DeliveryKind: p.DeliveryKind, UpstreamSourceID: p.UpstreamSourceID, UpstreamProductCode: p.UpstreamProductCode, SocialSchema: p.SocialSchema})
		}
		display = reader.DisplaySocialPrices(ctx, products)
	}
	for _, p := range rows {
		var schema map[string]any
		raw, _ := json.Marshal(p.SocialSchema)
		if json.Unmarshal(raw, &schema) != nil || schema == nil {
			continue
		}
		if billing, ok := schema["billing"].(map[string]any); ok {
			delete(billing, "rate")
			billing["mode"] = "quoted_total"
			billing["currency"] = currency
		}
		delete(schema, "display_price")
		if price, ok := display[p.ID]; ok {
			schema["display_price"] = map[string]any{"amount_cents": price.AmountCents, "quantity": price.Quantity, "currency": price.Currency}
		}
		public, _ := structpb.NewStruct(schema)
		out.Items = append(out.Items, &storefrontv1.Product{Id: p.ID, Name: p.Name, Description: p.Description, CategoryId: p.CategoryID, ProductKind: p.ProductKind, DeliveryKind: p.DeliveryKind, SocialSchema: public})
	}
	return out, nil
}

// SMS pages expose the local channel identity, never provider credentials or IDs.
func (s *StoreSocialProductService) smsPage(ctx context.Context, conn *ent.SupplyConnection, cfg data.SocialPageConfig) (*storefrontv1.SocialPageReply, error) {
	c := data.Client(ctx, s.uc.Data)
	hidden, e := data.HiddenCategoryIDs(ctx, c, 0)
	if e != nil {
		return nil, e
	}
	rows, e := c.Product.Query().Where(product.SubsiteID(0), product.Status(1), product.ProductKind("sms_channel"), product.DeliveryKind("sms_activation"), product.UpstreamSourceID(conn.ID), data.VisibleProductCategory(hidden)).Order(ent.Asc(product.FieldSort), ent.Asc(product.FieldID)).All(ctx)
	if e != nil {
		return nil, e
	}
	out := &storefrontv1.SocialPageReply{Kind: "sms", Slug: cfg.Slug, Title: cfg.Title, PageKey: socialHash([]any{conn.ID, data.SMSConnectionIdentity(conn)}), Items: []*storefrontv1.Product{}}
	for _, p := range rows {
		out.Items = append(out.Items, &storefrontv1.Product{Id: p.ID, Name: p.Name, Description: p.Description, ProductKind: p.ProductKind, DeliveryKind: p.DeliveryKind})
	}
	out.Total = int64(len(out.Items))
	return out, nil
}
