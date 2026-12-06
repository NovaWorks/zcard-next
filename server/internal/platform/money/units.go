package money

import (
	"fmt"
	"github.com/shopspring/decimal"
	"math"
)

// Units are 1/100000 of a major currency unit. Existing Cents fields keep their units.
const UnitPrecision = 5
const UnitsPerCent int64 = 1000
const MaxUnits int64 = MaxCents * UnitsPerCent

func ValidUnits(v int64) bool      { return v >= 0 && v <= MaxUnits }
func UnitsFromCents(v int64) int64 { return v * UnitsPerCent }
func ResolveUnits(units, cents int64) int64 {
	if units > 0 {
		return units
	}
	return UnitsFromCents(cents)
}
func CeilCents(units int64) int64 { return (units + UnitsPerCent - 1) / UnitsPerCent }
func DecimalUnits(value string) (int64, error) {
	if len(value) == 0 || len(value) > 96 {
		return 0, fmt.Errorf("invalid precise amount")
	}
	d, err := decimal.NewFromString(value)
	if err != nil || d.IsNegative() || d.Exponent() < -60 || d.Exponent() > 13 {
		return 0, fmt.Errorf("invalid precise amount")
	}
	d = d.Shift(UnitPrecision).Round(0)
	if d.GreaterThan(decimal.NewFromInt(MaxUnits)) {
		return 0, fmt.Errorf("precise amount exceeds limit")
	}
	return d.IntPart(), nil
}
func FormatUnits(value int64) string {
	return decimal.NewFromInt(value).Shift(-UnitPrecision).StringFixed(UnitPrecision)
}

// BalanceUnits uses the int64 storage limit; the per-payment MaxUnits is not a balance cap.
func BalanceUnits(cents, remainder int64) (int64, error) {
	if cents < 0 || remainder < 0 || remainder >= UnitsPerCent || cents > (math.MaxInt64-remainder)/UnitsPerCent {
		return 0, fmt.Errorf("invalid precise balance")
	}
	return cents*UnitsPerCent + remainder, nil
}
