package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/affiliatecommission"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/card"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/currency"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplieraccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/walletaccount"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/withdrawal"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/money"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/shopspring/decimal"
)

type usdCutoverRequest struct {
	Rate            string            `json:"usd_per_cny"`
	Source          string            `json:"rate_source"`
	Preview         *bool             `json:"preview"`
	ConnectionRates map[string]string `json:"connection_rates"`
}

type usdCutoverResult struct {
	BaseCurrency       string                 `json:"base_currency"`
	Blockers           []string               `json:"blockers"`
	Products           int                    `json:"products"`
	Applied            bool                   `json:"applied"`
	Connections        []usdCutoverConnection `json:"connections"`
	Balances           []usdCutoverBalance    `json:"balances"`
	CommissionCounts   map[string]int         `json:"commission_counts,omitempty"`
	CanMigrateBalances bool                   `json:"can_migrate_balances"`
}

type usdCutoverConnection struct {
	ID   uint64 `json:"id,string"`
	Name string `json:"name"`
}

type usdCutoverBalance struct {
	ID       uint64 `json:"id,string"`
	Kind     string `json:"kind"`
	CNYUnits int64  `json:"cny_units,string"`
	USDUnits int64  `json:"usd_units,string"`
}

func (s *AdminCurrencyService) RegisterUSDCutover(srv *khttp.Server, checkoutBlocker func(context.Context) (string, error)) {
	s.usdCheckoutBlocker = checkoutBlocker
	srv.Route("/api/v1/admin/currencies").POST("/usd-cutover", func(c khttp.Context) error {
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminCurrencyService/ApplyUSDCutover")
		return currencyAdminResponse(c, func(ctx context.Context) (any, error) {
			claims := authn.ClaimsFromContext(ctx)
			t, err := tenancy.Require(ctx)
			if claims == nil || claims.Subject == 0 || claims.Realm != authn.RealmAdmin || err != nil || t.SubsiteID != tenancy.MainSubsiteID {
				return nil, kerrors.Forbidden("settings.MAIN_ADMIN_REQUIRED", "仅主站管理员可切换结算币种")
			}
			var input usdCutoverRequest
			if err := c.Bind(&input); err != nil {
				return nil, kerrors.BadRequest("settings.USD_CUTOVER_INVALID", "切换参数无效")
			}
			return s.cutoverUSD(ctx, input, claims.Subject)
		})
	})
}

func (s *AdminCurrencyService) cutoverUSD(ctx context.Context, input usdCutoverRequest, actor uint64) (out usdCutoverResult, err error) {
	input.Source = strings.TrimSpace(input.Source)
	if _, _, e := money.USDOpeningUnits(100000, input.Rate); e != nil || input.Source == "" || len(input.Source) > 120 {
		return out, kerrors.BadRequest("settings.USD_CUTOVER_INVALID", "需要已核对的美元每人民币汇率和来源")
	}
	rate, _ := decimal.NewFromString(input.Rate)
	err = data.Tx(ctx, s.data, func(ctx context.Context) error {
		base, err := data.LockCurrencyConfiguration(ctx, s.data)
		if err != nil {
			return err
		}
		out.BaseCurrency = base
		out.Blockers = []string{}
		out.Connections = []usdCutoverConnection{}
		out.Balances = []usdCutoverBalance{}
		if base == "USD" {
			out.Applied = true
			return nil
		}
		if base != "CNY" {
			return kerrors.Conflict("settings.USD_CUTOVER_CURRENCY", "当前仅支持 CNY 迁移到 USD")
		}
		repo := NewRepoImpl(s.data)
		c := data.Client(ctx, s.data)
		usd, err := c.Currency.Query().Where(currency.Code("USD"), currency.Enabled(true)).Only(ctx)
		if err != nil {
			return kerrors.BadRequest("settings.USD_CUTOVER_RATE", "请先启用 USD 并保存审批汇率")
		}
		if !decimal.NewFromFloat(usd.Rate).Round(8).Equal(rate) {
			return kerrors.Conflict("settings.USD_CUTOVER_RATE", "审批汇率须与已保存的 USD 汇率一致")
		}
		config, err := repo.monetarySettingBlockers(ctx, nil)
		if err != nil {
			return err
		}
		for _, item := range config {
			out.Blockers = append(out.Blockers, item.groupLabel+"："+item.label)
		}
		business, err := currencyBusinessBlockers(ctx, c, false)
		if err != nil {
			return err
		}
		for _, item := range business {
			switch item {
			case "订单", "支付记录", "钱包账户", "钱包流水", "充值单", "提现单", "退款单", "供货订单", "供货流水", "供货账户", "商品", "货源连接", "供货定价":
				// Historical documents keep their recorded currency. The checks
				// below handle live obligations and product prices.
			case "佣金":
				var statusCounts []struct {
					Status string `json:"status"`
					Count  int    `json:"count"`
				}
				commissionRows := c.AffiliateCommission.Query().Where(affiliatecommission.CurrencyIn("", "CNY"))
				if err := commissionRows.Clone().GroupBy(affiliatecommission.FieldStatus).
					Aggregate(ent.Count()).Scan(ctx, &statusCounts); err != nil {
					return err
				}
				counts := make(map[string]int, len(statusCounts))
				for _, row := range statusCounts {
					counts[row.Status] = row.Count
				}
				out.CommissionCounts = counts
				// Negative available rows are already collected debts, with no payout remaining.
				payable, err := commissionRows.Where(affiliatecommission.StatusEQ(affiliatecommission.StatusAvailable), affiliatecommission.AmountGT(0)).Count(ctx)
				if err != nil {
					return err
				}
				counts["available"] = payable
				if pending := counts["pending_confirm"]; pending > 0 || payable > 0 {
					out.Blockers = append(out.Blockers, fmt.Sprintf("旧佣金须按 CNY 结清（待确认 %d 笔、可提现 %d 笔）", pending, payable))
				}
			default:
				out.Blockers = append(out.Blockers, item)
			}
		}
		walletBalances := c.WalletAccount.Query().Where(walletaccount.Currency("CNY"),
			walletaccount.Or(walletaccount.AvailableNEQ(0), walletaccount.AvailableRemainderNEQ(0)))
		available, err := walletBalances.Clone().Exist(ctx)
		if err != nil {
			return err
		}
		withdrawing, err := c.Withdrawal.Query().Where(withdrawal.StatusIn(withdrawal.StatusPending, withdrawal.StatusApproved)).Exist(ctx)
		if err != nil {
			return err
		}
		if withdrawing {
			out.Blockers = append(out.Blockers, "旧提现单仍有待处理款")
		}
		products, err := c.Product.Query().All(ctx)
		if err != nil {
			return err
		}
		out.Products = len(products)
		sources, err := c.ProductDeliverySource.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if sources {
			out.Blockers = append(out.Blockers, "商品发货来源配置须逐渠道完成美元定价")
		}
		unmigrated, err := c.SupplierAccount.Query().Where(supplieraccount.BalanceCacheNEQ(0)).Exist(ctx)
		if err != nil {
			return err
		}
		connections, err := c.SupplyConnection.Query().All(ctx)
		if err != nil {
			return err
		}
		ratesByID := make(map[uint64]float64, len(connections))
		max := decimal.RequireFromString("999999999999.99999999")
		for _, row := range connections {
			out.Connections = append(out.Connections, usdCutoverConnection{ID: row.ID, Name: row.Name})
			code := strconv.FormatUint(row.ID, 10)
			rate, e := decimal.NewFromString(input.ConnectionRates[code])
			if e != nil || !rate.IsPositive() || rate.Exponent() < -8 || rate.GreaterThan(max) {
				out.Blockers = append(out.Blockers, "货源 #"+code+" 需要确认原生计价到 USD 的汇率")
				continue
			}
			ratesByID[row.ID], _ = rate.Float64()
		}
		rates, issues, err := planCurrencyRates(ctx, c, "USD")
		if err != nil {
			return err
		}
		out.Blockers = append(out.Blockers, issues...)
		if s.usdCheckoutBlocker != nil {
			blocker, err := s.usdCheckoutBlocker(ctx)
			if err != nil {
				return err
			}
			if blocker != "" {
				out.Blockers = append(out.Blockers, blocker)
			}
		}
		convert := func(cents int64) (int64, error) {
			result := decimal.NewFromInt(cents).Mul(rate).Round(0).IntPart()
			if cents != 0 && result <= 0 || !money.ValidCents(result) {
				return 0, fmt.Errorf("USD 换算后的金额超出范围或低于一美分，请核对价格")
			}
			return result, nil
		}

		for _, row := range products {
			for _, amount := range []int64{row.Price, row.FactoryPrice, row.ShippingFee, row.DraftPremium} {
				if _, e := convert(amount); e != nil {
					out.Blockers = append(out.Blockers, fmt.Sprintf("商品 #%d 的 USD 金额需人工核对", row.ID))
					break
				}
			}
		}
		preview := input.Preview == nil || *input.Preview
		if preview {
			rows, err := walletBalances.Order(walletaccount.ByUserID()).Limit(30).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				units, e := money.BalanceUnits(row.Available, row.AvailableRemainder)
				if e == nil {
					e = out.addBalance("wallet", row.UserID, units, input.Rate)
				}
				if e != nil {
					out.Blockers = append(out.Blockers, fmt.Sprintf("会员 #%d 的旧余额须人工核对", row.UserID))
				}
			}
			if unmigrated {
				out.Blockers = append(out.Blockers, "旧供应账户余额须先按原资金来源核对")
			}
		}
		out.CanMigrateBalances = len(out.Blockers) == 0
		if available {
			out.Blockers = append(out.Blockers, "旧钱包仍有可用余额")
		}
		if unmigrated {
			out.Blockers = append(out.Blockers, "旧供应账户仍有可用余额")
		}
		if preview {
			return nil
		}
		if len(out.Blockers) > 0 {
			return kerrors.Conflict("settings.USD_CUTOVER_BLOCKED", strings.Join(out.Blockers, "、"))
		}
		skus, err := c.ProductSku.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range products {
			price, e := convert(row.Price)
			if e != nil {
				return e
			}
			cost, e := convert(row.FactoryPrice)
			if e != nil {
				return e
			}
			shipping, e := convert(row.ShippingFee)
			if e != nil {
				return e
			}
			premium, e := convert(row.DraftPremium)
			if e != nil {
				return e
			}
			for key, amount := range row.MemberPrice {
				row.MemberPrice[key], e = convert(amount)
				if e != nil {
					return e
				}
			}
			if e = c.Product.UpdateOneID(row.ID).SetPrice(price).SetFactoryPrice(cost).SetShippingFee(shipping).SetDraftPremium(premium).SetMemberPrice(row.MemberPrice).AddLockVersion(1).Exec(ctx); e != nil {
				return e
			}
		}
		for _, row := range skus {
			update := c.ProductSku.UpdateOneID(row.ID)
			if row.Price > 0 {
				price, e := convert(row.Price)
				if e != nil {
					return e
				}
				update.SetPrice(price)
			}
			if row.Cost > 0 {
				cost, e := convert(row.Cost)
				if e != nil {
					return e
				}
				update.SetCost(cost)
			}
			if row.Price > 0 || row.Cost > 0 {
				if e := update.Exec(ctx); e != nil {
					return e
				}
			}
		}
		cards, err := c.Card.Query().Where(card.Or(card.DraftPremiumGT(0), card.DraftCostGT(0), card.PriceGT(0))).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range cards {
			premium, e := convert(row.DraftPremium)
			if e != nil {
				return e
			}
			cost, e := convert(row.DraftCost)
			if e != nil {
				return e
			}
			update := c.Card.UpdateOneID(row.ID).SetDraftPremium(premium).SetDraftCost(cost)
			if row.Price > 0 {
				price, e := convert(row.Price)
				if e != nil {
					return e
				}
				update.SetPrice(price)
			}
			if e := update.Exec(ctx); e != nil {
				return e
			}
		}
		for _, row := range connections {
			markup, e := convert(row.PriceMarkupAmount)
			if e != nil {
				return e
			}
			if e := c.SupplyConnection.UpdateOneID(row.ID).SetExchangeRate(ratesByID[row.ID]).SetPriceMarkupAmount(markup).Exec(ctx); e != nil {
				return e
			}
		}
		supplierPrices, err := c.SupplierProductPrice.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range supplierPrices {
			if row.Scope != "product" || row.Price == 0 {
				continue
			}
			price, e := convert(row.Price)
			if e != nil {
				return e
			}
			if e = c.SupplierProductPrice.UpdateOneID(row.ID).SetPrice(price).Exec(ctx); e != nil {
				return e
			}
		}
		mappings, err := c.SupplyMapping.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range mappings {
			if len(row.PricingOverride) == 0 {
				continue
			}
			pricing := row.PricingOverride
			convertKey := func(in map[string]any, key string) error {
				val, ok := in[key]
				if !ok {
					return nil
				}
				amount, e := strconv.ParseInt(fmt.Sprint(val), 10, 64)
				if e != nil {
					return fmt.Errorf("货源映射 #%d 的金额 %s 需人工核对", row.ID, key)
				}
				in[key], e = convert(amount)
				return e
			}
			for _, key := range []string{"price", "last_synced_price"} {
				if e := convertKey(pricing, key); e != nil {
					return e
				}
			}
			if rule, ok := pricing["rule"].(map[string]any); ok {
				if e := convertKey(rule, "amount"); e != nil {
					return e
				}
			}
			if prices, ok := pricing["sku_prices"].(map[string]any); ok {
				for key := range prices {
					if e := convertKey(prices, key); e != nil {
						return e
					}
				}
			}
			if e := c.SupplyMapping.UpdateOneID(row.ID).SetPricingOverride(pricing).Exec(ctx); e != nil {
				return e
			}
		}
		for _, change := range rates {
			if e := c.Currency.UpdateOneID(change.id).SetRate(change.rate).Exec(ctx); e != nil {
				return e
			}
		}
		// Preserve the currency of completed legacy rows before the base changes.
		if err := c.AffiliateCommission.Update().Where(affiliatecommission.Currency("")).SetCurrency(base).Exec(ctx); err != nil {
			return err
		}
		if err := c.Withdrawal.Update().Where(withdrawal.Currency("")).SetCurrency(base).Exec(ctx); err != nil {
			return err
		}
		if err := repo.Put(ctx, "i18n", "base_currency", json.RawMessage(`"USD"`)); err != nil {
			return err
		}
		if err := repo.Put(ctx, "i18n", "display_currency", json.RawMessage(`"USD"`)); err != nil {
			return err
		}
		if err := c.AuditLog.Create().SetOperatorType("admin").SetOperatorID(actor).SetPermissionPoint("settings:currency_write").
			SetAction("POST").SetRoute("/api/v1/admin/currencies/usd-cutover").
			SetBefore(map[string]any{"base_currency": "CNY"}).
			SetAfter(map[string]any{"base_currency": "USD", "usd_per_cny": rate.String(), "rate_source": input.Source, "product_count": out.Products, "connection_rates": input.ConnectionRates}).Exec(ctx); err != nil {
			return err
		}
		out.Applied = true
		out.BaseCurrency = "USD"
		return nil
	})
	return
}

func (r *usdCutoverResult) addBalance(kind string, id uint64, units int64, rate string) error {
	usd, _, err := money.USDOpeningUnits(units, rate)
	if err != nil {
		return err
	}
	r.Balances = append(r.Balances, usdCutoverBalance{ID: id, Kind: kind, CNYUnits: units, USDUnits: usd})
	return nil
}
