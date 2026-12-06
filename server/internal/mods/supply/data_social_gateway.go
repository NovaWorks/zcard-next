package supply

import (
	"context"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/shopspring/decimal"
)

// PriceSocialRetail prices the complete authenticated wholesale quote. The
// product's zero display price is never a unit-price baseline for a service.
func (g *Gateway) PriceSocialRetail(ctx context.Context, connectionID, productID uint64, quote *supplyport.SocialQuote) (int64, string, string, error) {
	cost := int64(quote.AmountCents)
	conn, err := g.gate(ctx, connectionID)
	if err != nil {
		return 0, "", "", err
	}
	if !supplyport.SupportsSocialRetail(conn.Driver, conn.ExchangeRate) || string(conn.Status) != "active" || cost <= 0 {
		return 0, "", "", fmt.Errorf("社交服务货源或报价无效")
	}
	p, err := g.repo.entClient(ctx).Product.Get(ctx, productID)
	if err != nil || p.UpstreamSourceID != connectionID || p.DeliveryKind != supplyport.SocialDelivery {
		return 0, "", "", fmt.Errorf("社交服务商品映射已变化")
	}
	m, err := g.repo.GetMapping(ctx, connectionID, p.UpstreamProductCode, "")
	if err != nil || m.LocalProductID != productID {
		return 0, "", "", fmt.Errorf("社交服务映射不存在")
	}
	rule, err := readProductRule(m.PricingOverride)
	if err != nil {
		return 0, "", "", err
	}
	if rule == nil || rule.Mode == PriceModePending {
		return 0, "", "", fmt.Errorf("社交服务尚未配置定价规则")
	}
	if _, fixed := m.PricingOverride["price"]; fixed {
		return 0, "", "", fmt.Errorf("动态服务不能使用固定单件售价覆盖")
	}
	pricing := *conn
	if conn.Driver == "csn19" {
		pricing.ExchangeRate = 1
	}
	amount := rule.price(&pricing, cost)
	if quote.AmountUnits > 0 {
		if !money.ValidUnits(int64(quote.AmountUnits)) || money.CeilCents(int64(quote.AmountUnits)) != cost {
			return 0, "", "", fmt.Errorf("服务精确供货报价异常")
		}
		exact := preciseSocialRetail(&pricing, rule, int64(quote.AmountUnits))
		units, err := money.DecimalUnits(exact)
		if err != nil || units <= 0 || units < int64(quote.AmountUnits) {
			return 0, "", "", fmt.Errorf("服务精确总价无效或低于供货报价")
		}
		return money.CeilCents(units), money.FormatUnits(units), data.SocialRetailPricingRevision(conn, m), nil
	}

	if amount <= 0 || amount < cost {
		return 0, "", "", fmt.Errorf("社交服务总价无效或低于供货报价")
	}
	return amount, calculatedSocialRetail(&pricing, rule, quote), data.SocialRetailPricingRevision(conn, m), nil
}

// Keep the decimal calculation alongside the amount the order will collect.
// Intentional whole/tenth rounding and legacy suppliers have no decimal breakdown.
func calculatedSocialRetail(conn *ent.SupplyConnection, rule *productPricingRule, quote *supplyport.SocialQuote) string {
	if quote.CalculatedAmount == "" || len(quote.CalculatedAmount) > 96 || (conn.PriceRoundingMode != "" && conn.PriceRoundingMode != RoundingNone) {
		return ""
	}
	upstream, err := decimal.NewFromString(quote.CalculatedAmount)
	if err != nil || !upstream.IsPositive() || upstream.Exponent() < -60 || upstream.Exponent() > 8 {
		return ""
	}
	if upstream.Shift(2).Sub(decimal.NewFromInt(int64(quote.AmountCents))).Abs().GreaterThanOrEqual(decimal.NewFromInt(1)) {
		return ""
	}
	percent, fixed := float64(0), int64(0)
	switch rule.Mode {
	case PriceModeChannel:
		percent, fixed = conn.PriceMarkupPercent, conn.PriceMarkupAmount
	case PriceModePercent:
		percent = rule.Percent
	case PriceModeFixed:
		fixed = rule.Amount
	}
	amount := upstream.Mul(decimal.NewFromFloat(conn.ExchangeRate)).
		Mul(decimal.NewFromInt(1).Add(decimal.NewFromFloat(percent).Shift(-2))).
		Add(decimal.NewFromInt(fixed).Shift(-2))
	if !amount.IsPositive() || amount.Shift(2).GreaterThan(decimal.NewFromInt(money.MaxCents)) {
		return ""
	}
	return amount.Round(30).String()
}

// OpenSocial uses only the supplier ZCard protocol in the open-source edition.
func (g *Gateway) OpenSocial(ctx context.Context, connectionID uint64) (supplyport.SocialClient, error) {
	conn, err := g.gate(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	if !supplyport.SupportsSocialRetail(conn.Driver, conn.ExchangeRate) {
		return nil, fmt.Errorf("服务货源类型或汇率配置不支持")
	}
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	client, ok := a.(supplyport.SocialClient)
	if !ok {
		return nil, fmt.Errorf("货源不支持社交服务协议")
	}
	return client, nil
}

func (g *Gateway) OpenSocialProvider(ctx context.Context, connectionID uint64) (supplyport.SocialProvider, error) {
	_, err := g.gate(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	a, err := g.adapterFor(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	provider, ok := a.(supplyport.SocialProvider)
	if !ok {
		return nil, fmt.Errorf("货源不支持社交服务采购")
	}
	return provider, nil
}

// The settlement path never feeds rounded cents back into percentage pricing.
func preciseSocialRetail(conn *ent.SupplyConnection, rule *productPricingRule, cost int64) string {
	percent, fixed := float64(0), int64(0)
	switch rule.Mode {
	case PriceModeChannel:
		percent, fixed = conn.PriceMarkupPercent, conn.PriceMarkupAmount
	case PriceModePercent:
		percent = rule.Percent
	case PriceModeFixed:
		fixed = rule.Amount
	}
	amount := decimal.NewFromInt(cost).Shift(-money.UnitPrecision).Mul(decimal.NewFromFloat(conn.ExchangeRate)).Mul(decimal.NewFromInt(1).Add(decimal.NewFromFloat(percent).Shift(-2))).Add(decimal.NewFromInt(fixed).Shift(-2))
	switch string(conn.PriceRoundingMode) {
	case RoundingCeilInt:
		amount = amount.Ceil()
	case RoundingCeilTenth:
		amount = amount.Shift(1).Ceil().Shift(-1)
	}
	return amount.Round(money.UnitPrecision).StringFixed(money.UnitPrecision)
}
