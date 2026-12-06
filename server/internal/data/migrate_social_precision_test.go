package data

import (
	atlasmigrate "ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/sqlclient"
	"context"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/migrations"
	mysqldriver "github.com/go-sql-driver/mysql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFiveDecimalMigrationSQLite(t *testing.T)   { fiveDecimalMigration(t, db.SQLite) }
func TestFiveDecimalMigrationMySQL(t *testing.T)    { fiveDecimalMigration(t, db.MySQL) }
func TestFiveDecimalMigrationPostgres(t *testing.T) { fiveDecimalMigration(t, db.Postgres) }
func fiveDecimalMigration(t *testing.T, dialect db.Dialect) {
	d, dsn := precisionMigrationStore(t, dialect)
	ctx := context.Background()
	fs, e := migrations.FS(string(dialect))
	if e != nil {
		t.Fatal(e)
	}
	dir, e := embedToMemDir(fs)
	if e != nil {
		t.Fatal(e)
	}
	files, e := dir.Files()
	if e != nil {
		t.Fatal(e)
	}
	before := -1
	for i, f := range files {
		if strings.Contains(f.Name(), "social_five_decimal") {
			before = i
			break
		}
	}
	if before < 1 {
		t.Fatal("missing precise money migration")
	}
	driver, e := atlasDriver(d.DB, dialect)
	if e != nil {
		t.Fatal(e)
	}
	if dialect == db.Postgres {
		client, e := sqlclient.Open(ctx, dsn)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { client.Close() })
		driver = client
	}
	revisions, e := newRevisionReadWriter(d.DB, dialect)
	if e != nil {
		t.Fatal(e)
	}
	executor, e := atlasmigrate.NewExecutor(driver, dir, revisions)
	if e != nil {
		t.Fatal(e)
	}
	if e = executor.ExecuteN(ctx, before); e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{
		`INSERT INTO wallet_accounts(id,user_id,available,locked,updated_at) VALUES(9001,9001,100,0,CURRENT_TIMESTAMP)`,
		`INSERT INTO wallet_transactions(id,user_id,direction,type,amount,balance_before,balance_after,reference,created_at) VALUES(9001,9001,'in','recharge',100,0,100,'legacy-precision',CURRENT_TIMESTAMP)`,
		`INSERT INTO orders(id,created_at,updated_at,order_no,total_amount,status) VALUES(9001,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'LEGACY-PRECISION',5,'paid')`,
	} {
		if _, e = d.DB.ExecContext(ctx, q); e != nil {
			t.Fatal(e)
		}
	}
	for i := 0; i < 2; i++ {
		if e = ApplyMigrations(ctx, d.DB, dialect, dsn); e != nil {
			t.Fatal(e)
		}
	}
	account := d.Client.WalletAccount.GetX(ctx, 9001)
	tx := d.Client.WalletTransaction.GetX(ctx, 9001)
	o := d.Client.Order.GetX(ctx, 9001)
	if account.Available != 100 || account.AvailableRemainder != 0 || tx.Amount != 100 || tx.AmountUnits != 0 || o.TotalAmount != 5 || o.TotalUnits != 0 {
		t.Fatal("legacy amounts changed", account, tx, o)
	}
	d.Client.WalletAccount.UpdateOneID(9001).SetAvailable(96).SetAvailableRemainder(40).ExecX(ctx)
	if a := d.Client.WalletAccount.GetX(ctx, 9001); a.Available*1000+a.AvailableRemainder != 96040 {
		t.Fatal("precise schema write", a)
	}
}

func precisionMigrationStore(t *testing.T, dialect db.Dialect) (*Data, string) {
	t.Helper()
	ctx := context.Background()
	target := fmt.Sprintf("zcard_feature_%d", time.Now().UnixNano())
	var dsn string
	switch dialect {
	case db.SQLite:
		dsn = "file:" + filepath.Join(t.TempDir(), "upgrade.sqlite")
	case db.MySQL, db.Postgres:
		env := "ZCARD_TEST_MYSQL_DSN"
		if dialect == db.Postgres {
			env = "ZCARD_TEST_PG_DSN"
		}
		adminDSN := os.Getenv(env)
		if adminDSN == "" {
			t.Skip(env + " not configured")
		}
		admin, e := dialect.Open(adminDSN)
		if e != nil {
			t.Fatal(e)
		}
		if dialect == db.MySQL {
			if _, e = admin.ExecContext(ctx, "CREATE DATABASE "+target+" CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); e != nil {
				admin.Close()
				t.Fatal(e)
			}
			cfg, e := mysqldriver.ParseDSN(adminDSN)
			if e != nil {
				t.Fatal(e)
			}
			cfg.DBName = target
			dsn = cfg.FormatDSN()
			t.Cleanup(func() { admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+target); admin.Close() })
		} else {
			if _, e = admin.ExecContext(ctx, "CREATE SCHEMA "+target); e != nil {
				admin.Close()
				t.Fatal(e)
			}
			u, e := url.Parse(adminDSN)
			if e != nil {
				t.Fatal(e)
			}
			q := u.Query()
			q.Set("search_path", target)
			u.RawQuery = q.Encode()
			dsn = u.String()
			t.Cleanup(func() {
				admin.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+target+" CASCADE")
				admin.Close()
			})
		}
	}
	d, closeDB, e := NewData(&conf.Data{Database: &conf.Data_Database{Driver: string(dialect), Source: dsn, MaxOpenConns: 5, MaxIdleConns: 5}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(closeDB)
	return d, dsn
}
