package plugin

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
)

func TestCheckpointsPerCatalogGeneration(t *testing.T) {
	ctx := context.Background()
	d, cleanup, e := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite", Source: filepath.Join(t.TempDir(), "generation.db")}})
	if e != nil {
		t.Fatal(e)
	}
	defer cleanup()
	if e = d.Client.Schema.Create(ctx); e != nil {
		t.Fatal(e)
	}
	r := NewRepo(d, NewCoordinator(), nil)
	origin := "https://market.example.com"
	if e = r.configureMarket(ctx, origin); e != nil {
		t.Fatal(e)
	}
	// 同一来源、同一修订号、条目不同：接口版本 1 与 3 各有各的检查点表，都能被接受。
	v1 := mc.Catalog{APIVersion: "1", Origin: origin, Revision: "10", Entries: []mc.Entry{}}
	v3 := v1
	v3.APIVersion = "3"
	v3.Entries = []mc.Entry{{Name: "extended addition"}}
	if e = r.acceptCatalog(ctx, v1); e != nil {
		t.Fatal(e)
	}
	if e = r.acceptCatalog(ctx, v3); e != nil {
		t.Fatal("v3 与 v1 共用了检查点", e)
	}
	v4 := v3
	v4.APIVersion = "4"
	v4.Entries = []mc.Entry{{Name: "paid extended addition"}}
	if e = r.acceptCatalog(ctx, v4); e != nil {
		t.Fatal("v4 与其他代共用了检查点", e)
	}
	// 修订号更小的 v3 被拒绝。
	older := v3
	older.Revision = "9"
	if r.acceptCatalog(ctx, older) == nil {
		t.Fatal("v3 回放被接受")
	}
	// 同一修订号、条目不同的 v3 被拒绝。
	conflict := v3
	conflict.Entries = []mc.Entry{{Name: "changed"}}
	if r.acceptCatalog(ctx, conflict) == nil {
		t.Fatal("v3 同修订号冲突被接受")
	}
	// 检查点落盘后重启仍然有效。
	if NewRepo(d, NewCoordinator(), nil).acceptCatalog(ctx, older) == nil {
		t.Fatal("重启后接受了 v3 回放")
	}
	bad := v3
	bad.APIVersion = "5"
	if e = r.acceptCatalog(ctx, bad); e == nil || !strings.Contains(e.Error(), "unsupported catalog version") {
		t.Fatalf("接口版本 5 的结果不对: %v", e)
	}
}

func TestMarketStateWithoutExtendedTables(t *testing.T) {
	s, d, ctx, _ := serviceFixture(t)
	d.Client.Setting.Create().SetGroup("plugin_market").SetKey("state").SetValue([]byte(`{"origin":"https://market.example.com","checkpoints":{},"licensedCheckpoints":{}}`)).SaveX(ctx)
	state, e := s.manager.repo.readMarket(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if len(state.ExtendedCheckpoints) != 0 || len(state.ExtendedLicensedCheckpoints) != 0 {
		t.Fatal("新字段缺省时应为空")
	}
	// 新表缺省时仍能写入。
	c := mc.Catalog{APIVersion: "3", Origin: "https://market.example.com", Revision: "1", Entries: []mc.Entry{}}
	if e = s.manager.repo.acceptCatalog(ctx, c); e != nil {
		t.Fatal(e)
	}
}

func TestMarketExtendedHistoryLimit(t *testing.T) {
	s, d, ctx, _ := serviceFixture(t)
	table := []string{}
	for i := 0; i < 17; i++ {
		table = append(table, fmt.Sprintf(`"https://m%d.example.com":{"revision":"1","hash":"%s"}`, i, strings.Repeat("a", 64)))
	}
	d.Client.Setting.Create().SetGroup("plugin_market").SetKey("state").SetValue([]byte(`{"origin":"https://market.example.com","checkpoints":{},"extendedLicensedCheckpoints":{` + strings.Join(table, ",") + `}}`)).SaveX(ctx)
	if _, e := s.manager.repo.readMarket(ctx); e == nil {
		t.Fatal("超过 16 个的新检查点表被接受")
	}
}
