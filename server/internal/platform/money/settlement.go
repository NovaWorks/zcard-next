package money

// SupplySettlementCurrency reports currencies supported by the card and social
// purchase contracts. SMS and legacy protocols retain their own rules.
func SupplySettlementCurrency(code string) bool {
	return code == "CNY" || code == "USD"
}
