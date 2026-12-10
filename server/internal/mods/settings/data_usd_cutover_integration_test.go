//go:build integration

package settings

import (
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
	"github.com/NovaWorks/zcard-next/server/internal/testint"
	"github.com/google/uuid"
)

func TestUSDWalletMigrationMySQL(t *testing.T)    { testUSDWalletMigration(testint.MySQL(t)) }
func TestUSDWalletMigrationPostgres(t *testing.T) { testUSDWalletMigration(testint.PG(t)) }

func testUSDWalletMigration(h *testint.Harness) {
	t, ctx := h.T, h.T.Context()
	r := wallet.NewWalletRepoImpl(h.Data)
	if err := r.CreditInTx(ctx, wallet.Entry{UserID: 1, Direction: "in", Amount: 8000, Reference: "legacy", Type: "adjust"}); err != nil {
		t.Fatal(err)
	}
	preview := false
	params := wallet.USDMigration{Preview: &preview, Batch: uuid.NewString(), UserID: 1, CNYUnits: 8_000_000, Rate: "0.125", Source: "integration fixture"}
	result, err := r.MigrateUSD(ctx, params, 1)
	if err != nil || result.USDUnits != 1_000_000 || result.AlreadyApplied {
		t.Fatalf("unexpected migration %+v: %v", result, err)
	}
	result, err = r.MigrateUSD(ctx, params, 1)
	if err != nil || !result.AlreadyApplied {
		t.Fatalf("unexpected replay %+v: %v", result, err)
	}
	accounts := h.Data.Client.WalletAccount.Query().AllX(ctx)
	if len(accounts) != 2 {
		t.Fatalf("expected two currency accounts, got %d", len(accounts))
	}
	for _, account := range accounts {
		if account.Currency == "CNY" && account.Available != 0 || account.Currency == "USD" && account.Available != 1000 {
			t.Fatalf("%s wallet incorrect: %d", account.Currency, account.Available)
		}
	}
}
