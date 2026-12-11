package payment

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/orderitem"
	orderport "github.com/NovaWorks/zcard-next/server/internal/mods/order/port"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func (r *PaymentRepoImpl) SetUpstreamStockGate(gate orderport.UpstreamStockGate) {
	r.upstreamStockGate = gate
}

func (r *PaymentRepoImpl) verifySupplyBeforePayment(ctx context.Context, order *ent.Order) error {
	if r.upstreamStockGate == nil {
		return nil
	}
	items, err := data.Client(ctx, r.data).OrderItem.Query().Where(orderitem.OrderID(order.ID),
		orderitem.FulfillmentTypeEQ(orderitem.FulfillmentTypeUpstream), orderitem.DeliveryKindEQ("card")).All(ctx)
	if err != nil || len(items) == 0 {
		return err
	}
	pending := make([]orderport.UpstreamStockItem, 0, len(items))
	for _, it := range items {
		if len(it.UpstreamCardCipher) > 0 {
			gateway, ok := r.upstreamStockGate.(supplyport.CardPurchaseGateway)
			if !ok || r.cardPurchaseCipher == nil {
				return kerrors.Conflict("payment.SUPPLY_QUOTE_UNAVAILABLE", "无法核对货源报价，请重新下单")
			}
			raw, err := r.cardPurchaseCipher.Open(it.UpstreamCardCipher, it.ID, it.SubsiteID)
			var frozen struct {
				Request supplyport.CardPurchaseRequest
				Quote   supplyport.CardPurchaseQuote
			}
			if err != nil || json.Unmarshal([]byte(raw), &frozen) != nil || frozen.Quote.ExpiresAt <= time.Now().Unix() {
				return kerrors.Conflict("payment.SUPPLY_QUOTE_EXPIRED", "货源报价已失效，请重新下单")
			}
			current, err := gateway.QuoteCard(ctx, frozen.Request)
			if err != nil || current == nil || current.ConfigurationHash != frozen.Quote.ConfigurationHash ||
				current.ProviderAmountCents != frozen.Quote.ProviderAmountCents || current.ProviderCurrency != frozen.Quote.ProviderCurrency || current.AmountCents != frozen.Quote.AmountCents {
				return kerrors.Conflict("payment.SUPPLY_QUOTE_CHANGED", "供货权限或报价已变化，请重新下单")
			}
			continue
		}
		pending = append(pending, orderport.UpstreamStockItem{ProductID: it.ProductID, SkuID: it.SkuID, Quantity: it.Quantity})
	}
	if len(pending) > 0 {
		check := r.upstreamStockGate.CheckItems
		if gate, ok := r.upstreamStockGate.(interface {
			CheckPurchasableItems(context.Context, uint64, []orderport.UpstreamStockItem) error
		}); ok {
			check = gate.CheckPurchasableItems
		}
		if err := check(ctx, order.SubsiteID, pending); err != nil {
			if errors.Is(err, supplyport.ErrUpstreamCurrency) {
				return kerrors.Conflict("payment.SUPPLY_CURRENCY_UNAVAILABLE", "暂无法确认供货 Key 按 USD 结算，请联系商家核对货源币种")
			}
			return kerrors.Conflict("payment.SUPPLY_UNAVAILABLE", "供货权限、价格或库存已变化，请重新确认后下单")
		}
	}
	return nil
}
