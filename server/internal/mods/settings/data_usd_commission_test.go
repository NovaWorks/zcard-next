package settings

import (
	"context"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/affiliatecommission"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/withdrawal"
	"github.com/NovaWorks/zcard-next/server/internal/mods/affiliate"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
)

func TestUSDCutoverChecksCheckoutBeforeApplying(t *testing.T) {
	ctx := t.Context()
	d, _, service := i18nTestData(t)
	d.Client.Currency.Create().SetCode("USD").SetSymbol("$").SetRate(0.125).ExecX(ctx)
	msg := "切换 USD 后没有可用的在线购买渠道"
	service.usdCheckoutBlocker = func(context.Context) (string, error) { return msg, nil }
	preview := true
	input := usdCutoverRequest{Rate: "0.125", Source: "test fixture", Preview: &preview}
	plan, err := service.cutoverUSD(ctx, input, 1)
	if err != nil || len(plan.Blockers) != 1 || plan.Blockers[0] != msg {
		t.Fatalf("expected checkout blocker, got %+v: %v", plan, err)
	}
	preview = false
	if _, err = service.cutoverUSD(ctx, input, 1); err == nil || baseCurrencyCode(ctx, d) != "CNY" {
		t.Fatalf("currency switched despite checkout blocker: %v", err)
	}
}

func TestUSDCutoverAllowsSettledCommissionHistory(t *testing.T) {
	ctx := t.Context()
	d, _, service := i18nTestData(t)
	if err := d.Client.Currency.Create().SetCode("USD").SetSymbol("$").SetEnabled(true).SetRate(0.125).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	row := d.Client.AffiliateCommission.Create().SetOrderID(1).SetReferrerID(2).SetBuyerID(3).
		SetTier(1).SetRate(500).SetBaseAmount(4000).SetAmount(200).SetStatus(affiliatecommission.StatusAvailable).SaveX(ctx)
	preview := true
	input := usdCutoverRequest{Rate: "0.125", Source: "test fixture", Preview: &preview}
	plan, err := service.cutoverUSD(ctx, input, 1)
	if err != nil || len(plan.Blockers) != 1 || !strings.Contains(plan.Blockers[0], "可提现 1 笔") {
		t.Fatalf("pending payout must block the switch: %+v, %v", plan, err)
	}
	commissionRepo := affiliate.NewCommissionRepo(d)
	walletRepo := wallet.NewWalletRepoImpl(d)
	walletRepo.SetCommissionConsumer(commissionRepo)
	claim, err := walletRepo.CreateWithdrawal(ctx, 2, 200, 0, map[string]any{"type": "alipay"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = walletRepo.ReviewWithdrawal(ctx, claim.ID, true, "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = walletRepo.PayWithdrawal(ctx, claim.ID, "test receipt"); err != nil {
		t.Fatal(err)
	}
	plan, err = service.cutoverUSD(ctx, input, 1)
	if err != nil || len(plan.Blockers) != 0 || plan.CommissionCounts["withdrawn"] != 1 {
		t.Fatalf("settled commission must permit cutover: %+v, %v", plan, err)
	}
	preview = false
	plan, err = service.cutoverUSD(ctx, input, 1)
	if err != nil || !plan.Applied || plan.BaseCurrency != "USD" {
		t.Fatalf("cutover failed: %+v, %v", plan, err)
	}
	old := d.Client.AffiliateCommission.GetX(ctx, row.ID)
	if old.Currency != "CNY" || old.Amount != 200 || old.Status != affiliatecommission.StatusWithdrawn {
		t.Fatalf("historical commission changed: %+v", old)
	}
	if w := d.Client.Withdrawal.GetX(ctx, claim.ID); w.Currency != "CNY" || w.Status != withdrawal.StatusPaid || w.Amount != 200 {
		t.Fatalf("historical payout changed: %+v", w)
	}
	stats, err := commissionRepo.StatsByUser(ctx, 2)
	if err != nil || stats.TotalCents != 0 || stats.WithdrawnCents != 0 {
		t.Fatalf("old CNY amount was included in USD totals: %+v, %v", stats, err)
	}
}
