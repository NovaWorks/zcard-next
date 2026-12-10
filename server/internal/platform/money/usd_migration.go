package money

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// USDOpeningUnits converts a positive CNY ledger balance with an explicitly
// approved USD-per-CNY rate. The signed difference is measured in USD units.
func USDOpeningUnits(cnyUnits int64, rate string) (usdUnits int64, roundingUnits string, err error) {
	if cnyUnits <= 0 || !ValidUnits(cnyUnits) || len(rate) == 0 || len(rate) > 32 {
		return 0, "", fmt.Errorf("invalid CNY available balance or migration rate")
	}
	fx, err := decimal.NewFromString(rate)
	if err != nil || !fx.IsPositive() || fx.Exponent() < -16 || fx.Exponent() > 0 || fx.GreaterThan(decimal.NewFromInt(1)) {
		return 0, "", fmt.Errorf("invalid USD per CNY conversion rate")
	}
	exact := decimal.NewFromInt(cnyUnits).Mul(fx)
	rounded := exact.Round(0)
	if !rounded.IsPositive() || rounded.GreaterThan(decimal.NewFromInt(MaxUnits)) {
		return 0, "", fmt.Errorf("USD opening balance is outside the ledger precision")
	}
	return rounded.IntPart(), rounded.Sub(exact).String(), nil
}
