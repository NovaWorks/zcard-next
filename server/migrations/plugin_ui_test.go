package migrations_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/migrations"
)

// 从 719fcd03（plugin_foundation 为最新迁移）的库升级：先回放到 plugin_ui 之前并写入旧插件数据，
// 再执行生成的 plugin_ui 迁移，确认旧数据不变、新表可写、唯一索引生效。每个方言需要独立的空库。
func TestPluginUIUpgrade(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "upgrade.db")
			if driver != "sqlite" {
				source = os.Getenv("ZCARD_PLUGIN_UI_UPGRADE_" + strings.ToUpper(driver) + "_DSN")
				if source == "" {
					t.Skip("isolated plugin UI upgrade database not configured")
				}
			}
			d, cleanup, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: driver, Source: source}})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			d.DB.SetMaxOpenConns(1)
			dir, err := migrations.FS(driver)
			if err != nil {
				t.Fatal(err)
			}
			files, err := fs.Glob(dir, "*.sql")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, name := range files {
				raw, err := fs.ReadFile(dir, name)
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(name, "_plugin_ui.sql") {
					found = true
					for _, statement := range []string{
						`INSERT INTO installed_plugins(id,created_at,updated_at,plugin_id) VALUES(51,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'legacy-plugin')`,
						`INSERT INTO plugin_data(id,created_at,updated_at,plugin_id,subsite_id,entity_type,entity_id,` + quoteKey(driver) + `,payload) VALUES(52,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'legacy-plugin',0,'product',1,'config',` + bytesLiteral(driver) + `)`,
					} {
						if _, err = d.DB.Exec(statement); err != nil {
							t.Fatal(err)
						}
					}
				}
				if _, err = d.DB.Exec(string(raw)); err != nil {
					t.Fatal(name, err)
				}
			}
			if !found {
				t.Fatal("plugin UI migration missing")
			}
			ctx := context.Background()
			if p := d.Client.InstalledPlugin.GetX(ctx, 51); p.PluginID != "legacy-plugin" {
				t.Fatal("legacy plugin changed")
			}
			if row := d.Client.PluginData.GetX(ctx, 52); string(row.Payload) != "{}" {
				t.Fatalf("legacy plugin data changed: %q", row.Payload)
			}
			expires := time.Now().UTC().Add(time.Hour)
			d.Client.PluginRecord.Create().SetPluginID("legacy-plugin").SetSubsiteID(0).SetCollection("msgs").SetRecordKey("k").SetRef("s").SetSeq(1).SetPayload([]byte(`{}`)).SetExpiresAt(expires).SaveX(ctx)
			if _, err = d.Client.PluginRecord.Create().SetPluginID("legacy-plugin").SetSubsiteID(0).SetCollection("msgs").SetRecordKey("k").SetPayload([]byte(`{}`)).Save(ctx); err == nil {
				t.Fatal("plugin record unique index absent")
			}
			// 同键不同分站、不同插件、大小写不同的键都允许并存。
			d.Client.PluginRecord.Create().SetPluginID("legacy-plugin").SetSubsiteID(1).SetCollection("msgs").SetRecordKey("k").SetPayload([]byte(`{}`)).SaveX(ctx)
			d.Client.PluginRecord.Create().SetPluginID("other-plugin").SetSubsiteID(0).SetCollection("msgs").SetRecordKey("k").SetPayload([]byte(`{}`)).SaveX(ctx)
			d.Client.PluginRecord.Create().SetPluginID("legacy-plugin").SetSubsiteID(0).SetCollection("msgs").SetRecordKey("K").SetPayload([]byte(`{}`)).SaveX(ctx)
			d.Client.PluginRecordUsage.Create().SetPluginID("legacy-plugin").SetSubsiteID(0).SetRecords(1).SetBytes(2).SaveX(ctx)
			if _, err = d.Client.PluginRecordUsage.Create().SetPluginID("legacy-plugin").SetSubsiteID(0).Save(ctx); err == nil {
				t.Fatal("plugin record usage unique index absent")
			}
		})
	}
}

func quoteKey(driver string) string {
	if driver == "mysql" {
		return "`key`"
	}
	return `"key"`
}
func bytesLiteral(driver string) string {
	if driver == "postgres" {
		return `'\x7b7d'::bytea`
	}
	return `X'7b7d'`
}
