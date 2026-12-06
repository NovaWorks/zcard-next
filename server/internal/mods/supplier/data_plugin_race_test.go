package supplier

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	catalogport "github.com/NovaWorks/zcard-next/server/internal/mods/catalog/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
)

// 首条必需规则的写入事务持有商品排他锁时，下游供货必须等它提交，并在商品锁之后读到要求而拒绝。
func TestSupplyWaitsForConcurrentFirstRule(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			var svc *SupplyAPIService
			var repo *SupplierRepoImpl
			if driver == "sqlite" {
				svc, repo, _ = newCompatEnv(t)
			} else {
				source := os.Getenv("ZCARD_P2_SUPPLY_" + strings.ToUpper(driver) + "_DSN")
				if source == "" {
					t.Skip("isolated P2 supply database not configured")
				}
				d, closeDB, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: driver, Source: isolatedPluginDSN(t, driver, source)}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(closeDB)
				if err = d.Client.Schema.Create(context.Background()); err != nil {
					t.Fatal(err)
				}
				box, err := crypto.NewBox(make([]byte, 32))
				if err != nil {
					t.Fatal(err)
				}
				repo = NewSupplierRepoImpl(d, box)
				svc = &SupplyAPIService{repo: repo, reader: &fakeCatalog{prods: []catalogport.SupplierProduct{{ID: 1, Name: "P2 supply", Price: 1000, Status: 1}}}}
			}
			securityStock(t, svc, 2)
			account := seedCompatAccount(t, repo, "zcard", "race-"+driver+time.Now().Format("150405.000000"), "secret", 10000)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			locked, release := make(chan struct{}), make(chan struct{})
			written := make(chan error, 1)
			go func() {
				written <- data.Tx(ctx, repo.data, func(tx context.Context) error {
					c := data.Client(tx, repo.data)
					if err := c.Product.UpdateOneID(1).AddPluginRuleRevision(1).Exec(tx); err != nil {
						return err
					}
					if err := c.PluginRequirement.Create().SetPluginID("member-purchase-gate").SetSubsiteID(0).SetProductID(1).SetRequired(true).SetRevision(1).Exec(tx); err != nil {
						return err
					}
					close(locked)
					<-release
					return nil
				})
			}()
			select {
			case <-locked:
			case <-time.After(5 * time.Second):
				t.Fatal("rule writer did not start")
			}
			before := supplyBusinessSnapshot(t, repo)
			type outcome struct {
				out *fulfillOutcome
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				o, err := svc.fulfillOrder(ctx, account.ID, 1, 1, "race-"+time.Now().Format("150405.000000"), "", "")
				done <- outcome{o, err}
			}()
			select {
			case got := <-done:
				t.Fatalf("supply did not wait for the rule writer: %+v %v", got.out, got.err)
			case <-time.After(40 * time.Millisecond):
			}
			close(release)
			if err := <-written; err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil || got.out == nil || !got.out.rejected || got.out.errCode != "SUPPLY_RESTRICTED" {
				t.Fatalf("supply bypassed a rule committed while it waited: %+v %v", got.out, got.err)
			}
			if before != supplyBusinessSnapshot(t, repo) {
				t.Fatal("supply denial changed business data")
			}
		})
	}
}
