package order

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/wallettransaction"
	"github.com/NovaWorks/zcard-next/server/internal/mods/memberlevel"
	"github.com/NovaWorks/zcard-next/server/internal/mods/wallet"
)

// p2IsolateDialect 让 p2Fixture 在 MySQL/PostgreSQL 上使用本用例独有的库或 schema（SQLite 本来就每例一库）。
func p2IsolateDialect(t *testing.T, driver string) {
	t.Helper()
	if driver == "sqlite" {
		return
	}
	key := "ZCARD_P2_" + strings.ToUpper(driver) + "_DSN"
	base := os.Getenv(key)
	if base == "" {
		t.Skip("isolated P2 database not configured")
	}
	t.Setenv(key, isolatedPluginDSN(t, driver, base))
}

// 无插件要求的下单仍走原事务（驱动默认隔离），有要求的才进入可重复读购买事务。
// 可观察差异：会员解析暂停期间另一事务提交“累计充值清零”。PostgreSQL 读已提交会读到新值
// （与 v1.2.144 相同，按原价成交）；可重复读购买事务仍按快照内的自动等级计价。
// MySQL 的驱动默认隔离本来就是可重复读，两条路径都应按快照计价（同样与 v1.2.144 相同）。
func TestUnrestrictedPurchaseKeepsBaselineTransaction(t *testing.T) {
	for _, driver := range []string{"mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			p2IsolateDialect(t, driver)
			e := p2Fixture(t, driver)
			ordinary := e.d.Client.Product.Create().SetName("dual ordinary").SetSlug("dual-ordinary").SetPrice(1000).SetStatus(1).SaveX(e.ctx)
			unrestricted := int64(850)
			if driver == "postgres" {
				unrestricted = 1000
			}
			for _, tc := range []struct {
				name    string
				product uint64
				want    int64
			}{{"unrestricted", ordinary.ID, unrestricted}, {"restricted", e.product.ID, 850}} {
				t.Run(tc.name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
					defer cancel()
					e.d.Client.WalletTransaction.Update().Where(wallettransaction.UserID(e.automatic.ID)).SetAmount(500).ExecX(ctx)
					uc := *e.uc
					uc.Inv = fakeInventory{}
					r := &pausedRecharge{inner: wallet.NewWalletRepoImpl(e.d), reached: make(chan struct{}), resume: make(chan struct{})}
					uc.MemberRate = memberlevel.NewMemberLevelRepoImpl(e.d, r)
					in := e.input(e.automatic.ID)
					in.Items = []OrderItemInput{{ProductID: tc.product, Quantity: 1}}
					type outcome struct {
						out *CreateOrderResult
						err error
					}
					done := make(chan outcome, 1)
					go func() { o, err := uc.CreateOrder(ctx, in); done <- outcome{o, err} }()
					p2Wait(t, r.reached)
					if err := data.Tx(ctx, e.d, func(txCtx context.Context) error {
						_, err := data.Client(txCtx, e.d).WalletTransaction.Update().Where(wallettransaction.UserID(e.automatic.ID)).SetAmount(0).Save(txCtx)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					close(r.resume)
					got := <-done
					if got.err != nil || got.out.TotalCents != tc.want {
						t.Fatalf("transaction path changed: %+v %v want=%d", got.out, got.err, tc.want)
					}
				})
			}
			e.d.Client.WalletTransaction.Update().Where(wallettransaction.UserID(e.automatic.ID)).SetAmount(500).ExecX(e.ctx)
		})
	}
}

// 首条必需规则的写入事务已持有商品排他锁时，原下单事务的第一条语句（商品共享锁）必须等待；
// 规则提交后下单读到要求并转入门禁，被拦下且不改业务数据。另一方向（下单先拿锁、规则写入等待）
// 由 TestP2PurchaseFlow/first-rule-race 覆盖。
func TestFirstRuleCommittedWhilePurchaseWaits(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			p2IsolateDialect(t, driver)
			e := p2Fixture(t, driver)
			ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
			defer cancel()
			p := e.d.Client.Product.Create().SetName("dual wait").SetSlug("dual-wait").SetPrice(100).SetStatus(1).SaveX(ctx)
			uc := *e.uc
			uc.Inv = fakeInventory{}
			locked, release := make(chan struct{}), make(chan struct{})
			written := make(chan error, 1)
			go func() {
				written <- data.Tx(ctx, e.d, func(txCtx context.Context) error {
					c := data.Client(txCtx, e.d)
					if err := c.Product.UpdateOneID(p.ID).AddPluginRuleRevision(1).Exec(txCtx); err != nil {
						return err
					}
					if err := c.PluginRequirement.Create().SetPluginID(e.command.PluginID).SetSubsiteID(0).SetProductID(p.ID).SetRequired(true).SetRevision(1).Exec(txCtx); err != nil {
						return err
					}
					close(locked)
					<-release
					return nil
				})
			}()
			p2Wait(t, locked)
			before := p2Snapshot(t, e.d)
			done := make(chan error, 1)
			go func() {
				in := e.input(e.allowed.ID)
				in.Items = []OrderItemInput{{ProductID: p.ID, Quantity: 1}}
				_, err := uc.CreateOrder(ctx, in)
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("purchase did not wait for the rule writer: %v", err)
			case <-time.After(40 * time.Millisecond):
			}
			close(release)
			if err := <-written; err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || !strings.Contains(err.Error(), "PLUGIN_UNAVAILABLE") {
				t.Fatalf("purchase bypassed a rule committed while it waited: %v", err)
			}
			if before != p2Snapshot(t, e.d) {
				t.Fatal("gated denial changed business data")
			}
		})
	}
}
