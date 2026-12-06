//go:build integration

package wallet

import (
	"github.com/NovaWorks/zcard-next/server/internal/testint"
	"testing"
)

func TestFiveDecimalWalletMySQL(t *testing.T) {
	h := testint.MySQL(t)
	exerciseFiveDecimalWallet(t, h.Data)
}
func TestFiveDecimalWalletPostgres(t *testing.T) {
	h := testint.PG(t)
	exerciseFiveDecimalWallet(t, h.Data)
}
func TestFiveDecimalConcurrentMySQL(t *testing.T) {
	h := testint.MySQL(t)
	exerciseConcurrentPreciseWallet(t, h.Data)
}
func TestFiveDecimalConcurrentPostgres(t *testing.T) {
	h := testint.PG(t)
	exerciseConcurrentPreciseWallet(t, h.Data)
}
