package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
)

// revocableUIManager 是带内置官方档案（可注入）与授权根（可签发撤销列表）的 SQLite 管理器；revoke 撤销一个插件。
func revocableUIManager(t *testing.T) (*Manager, context.Context, ed25519.PrivateKey, func(id string)) {
	t.Helper()
	m, ctx, _ := sqliteManager(t)
	p, key := driverPackagesAt(t, t.TempDir())
	p.setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
	m = newDriverManager(m.repo.data, p)
	m.bindingBox = testBox(t, 3)
	pub, lkey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	m.licensing = &licensePolicy{identity: fixedIdentity("instance-ui-cache"), issuer: "https://market.example",
		roots: map[string]pl.Root{"license-test": {Issuer: "https://market.example", PublicKey: pub}}, state: pl.NewState(), now: func() time.Time { return now }}
	if err = m.loadLicensing(ctx); err != nil {
		t.Fatal(err)
	}
	revoke := func(id string) {
		t.Helper()
		list := pl.RevocationList{SchemaVersion: 1, Issuer: "https://market.example", KeyID: "license-test", Sequence: "1", IssuedAt: now.Unix(),
			Entries: []pl.Revocation{{PluginID: id, Reason: "unsafe implementation"}}}
		env, err := pl.SignRevocations(list, lkey)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(env)
		if err = m.installSecurity(ctx, raw, true, LocalActor()); err != nil {
			t.Fatal(err)
		}
	}
	return m, ctx, key, revoke
}

// 终审 F2.5：前台界面清单在进程内短缓存——每次页面浏览不再查库；启停、撤销时立即作废；
// 缓存有效期内关掉数据库仍能给出清单。
func TestUIManifestShortCache(t *testing.T) {
	m, ctx, key, revoke := revocableUIManager(t)
	x := uniqueDriverID("uc")
	fx := fullUIPackage(t, key, x, "0.1.0")
	installDriver(t, ctx, m, fx)
	has := func(want bool, why string) {
		t.Helper()
		list, err := m.UIManifest(ctx, UIStorefront)
		if err != nil {
			t.Fatal(why, err)
		}
		if _, ok := uiPlugin(t, list, x); ok != want {
			t.Fatalf("%s: 清单里有该插件 = %v，应为 %v", why, ok, want)
		}
	}
	has(true, "启用后")
	if err := lifecycle(t, ctx, m, fx, "disable", 2); err != nil {
		t.Fatal(err)
	}
	has(false, "停用后立即")
	if err := lifecycle(t, ctx, m, fx, "enable", 3); err != nil {
		t.Fatal(err)
	}
	has(true, "重新启用后立即")
	// 安全撤销：不经过发布，也要立即作废。
	before := mustUIManifest(t, ctx, m, UIStorefront) // 先放进缓存
	if _, ok := uiPlugin(t, before, x); !ok {
		t.Fatal("撤销前应在清单里")
	}
	revoke(x)
	has(false, "安全撤销后立即")
	if f, err := m.InjectEligibility(ctx, x); err != nil || f.Eligible {
		t.Fatalf("撤销后注入资格: %+v %v", f, err)
	}

	// 缓存有效期内不查库：关掉数据库后清单照常返回（后台清单同样走缓存）。
	mustUIManifest(t, ctx, m, UIAdmin)
	if err := m.repo.data.DB.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		mustUIManifest(t, ctx, m, UIStorefront)
		mustUIManifest(t, ctx, m, UIAdmin)
	}
}

// countingStore 是只会返回同一个错误的安装包存储，记下打开次数。
type countingStore struct {
	opens int
	err   error
}

func (s *countingStore) Stage(context.Context, []byte, []byte, io.Reader) (port.Artifact, error) {
	return port.Artifact{}, s.err
}
func (s *countingStore) Open(context.Context, string) (port.Artifact, io.ReadCloser, error) {
	s.opens++
	if s.err != nil {
		return port.Artifact{}, nil, s.err
	}
	return port.Artifact{}, io.NopCloser(bytes.NewReader(nil)), nil
}

// 终审 F2.5：坏包（验签失败、缺失）有负缓存——同一摘要在有效期内不再反复读包验签；过期后重读；换摘要立即重读。
func TestPackageCacheNegative(t *testing.T) {
	c := newPackageCache()
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }
	s := &countingStore{err: contractError(pc.InvalidContract, "signature verification failed")}
	for i := 0; i < 10; i++ {
		if _, err := c.get(context.Background(), s, "bad", "d1"); err == nil {
			t.Fatal("坏包读成功")
		}
	}
	if s.opens != 1 {
		t.Fatalf("坏包读了 %d 次，应为 1", s.opens)
	}
	if _, err := c.get(context.Background(), s, "bad", "d2"); err == nil || s.opens != 2 {
		t.Fatalf("换摘要应重读: %d %v", s.opens, err)
	}
	now = now.Add(badPackageTTL)
	if _, err := c.get(context.Background(), s, "bad", "d2"); err == nil || s.opens != 3 {
		t.Fatalf("过期后应重读: %d %v", s.opens, err)
	}
	// 暂时性错误（上下文结束）不缓存。
	s2 := &countingStore{err: context.Canceled}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 3; i++ {
		_, _ = c.get(cctx, s2, "flaky", "d1")
	}
	if s2.opens != 3 {
		t.Fatalf("暂时性错误被缓存: %d", s2.opens)
	}
}

// 终审 F5：安全撤销后不再注入——前台、后台界面清单都不再列出该插件的页面与注入，注入资格给出撤销原因；
// 同时装的另一个插件不受影响。
func TestRevokedPluginNotInjected(t *testing.T) {
	m, ctx, key, revoke := revocableUIManager(t)
	x, y := uniqueDriverID("rv"), uniqueDriverID("ok")
	installDriver(t, ctx, m, fullUIPackage(t, key, x, "0.1.0"))
	installDriver(t, ctx, m, fullUIPackage(t, key, y, "0.1.0"))
	for _, surface := range []UISurface{UIStorefront, UIAdmin} {
		list := mustUIManifest(t, ctx, m, surface)
		for _, id := range []string{x, y} {
			if p, ok := uiPlugin(t, list, id); !ok || len(p.Pages) != 1 || len(p.Inject) != 1 {
				t.Fatalf("撤销前 %s 清单里 %s 应有页面与注入: %+v", surface, id, list)
			}
		}
	}
	revoke(x)
	for _, surface := range []UISurface{UIStorefront, UIAdmin} {
		list := mustUIManifest(t, ctx, m, surface)
		if p, ok := uiPlugin(t, list, x); ok {
			t.Fatalf("撤销后 %s 清单仍有该插件: %+v", surface, p)
		}
		if p, ok := uiPlugin(t, list, y); !ok || len(p.Pages) != 1 || len(p.Inject) != 1 {
			t.Fatalf("撤销别的插件影响了 %s: %+v", surface, list)
		}
	}
	if e, err := m.InjectEligibility(ctx, x); err != nil || e.Eligible || e.Reason != "security_revoked" {
		t.Fatalf("撤销后注入资格: %+v %v", e, err)
	}
	// 界面文件也不再提供。
	if _, err := m.UIFile(ctx, x, m.coordinator.slots[x].runtime.(*artifactRuntime).digest, "chat/index.html"); !errors.Is(err, ErrUINotFound) {
		t.Fatalf("撤销后界面文件: %v", err)
	}
}
