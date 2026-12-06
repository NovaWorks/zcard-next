package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	ma "github.com/NovaWorks/zcard-next/server/internal/platform/marketaccount"
	"github.com/NovaWorks/zcard-next/server/internal/platform/marketprofile"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	rt "github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

// injectManifest 是只声明一个接口与后台注入的第三代清单。
func injectManifest(t *testing.T, id string) pc.Manifest {
	t.Helper()
	m := storeManifest(t, id)
	m.Scopes = []string{pc.ScopeInjectAdmin}
	m.Routes = []pc.Route{{ID: "hook", Audience: pc.AudienceWebhook}}
	m.UIInject = []pc.UIInject{{Target: pc.SlotAdminOrderDetailActions, Entry: "ui/inject/admin.js"}}
	return m
}

// signedAs 用指定钥匙与钥匙 ID 重新签名一个安装包。
func signedAs(t *testing.T, f packageFixture, key ed25519.PrivateKey, keyID string) packageFixture {
	t.Helper()
	d := f.artifact.Descriptor
	d.KeyID = keyID
	desc, _ := json.Marshal(d)
	msg, err := pc.SigningMessage(d)
	if err != nil {
		t.Fatal(err)
	}
	return packageFixture{desc, ed25519.Sign(key, msg), f.archive, f.artifact}
}

func injectPackage(t *testing.T, key ed25519.PrivateKey, keyID, id string) packageFixture {
	t.Helper()
	f := signedV3Package(t, key, injectManifest(t, id), `var routes={hook:function(req){return {body:{ok:true}}}};`,
		zipEntry{"ui/inject/admin.js", []byte("export function mount(){}")})
	return signedAs(t, f, key, keyID)
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, key
}

const officialRequired = "该插件需要官方签名"

// 声明注入权限的包：只有官方钥匙（ID 与公钥字节都相等）签的才能安装；不声明注入的包不受影响。
func TestInjectPackageRequiresOfficialSignature(t *testing.T) {
	officialPub, officialKey := newKey(t)
	localPub, localKey := newKey(t)
	otherPub, _ := newKey(t)
	ctx := context.Background()
	p, err := NewFilePackages(t.TempDir(), map[string]ed25519.PublicKey{"official": officialPub, "local": localPub}, pc.CurrentHost("1.2.144", true))
	if err != nil {
		t.Fatal(err)
	}
	p.setOfficial(map[string]ed25519.PublicKey{"official": officialPub})

	local := injectPackage(t, localKey, "local", "inject-local")
	_, err = p.Stage(ctx, local.descriptor, local.signature, bytes.NewReader(local.archive))
	wantContractError(t, err, pc.Forbidden, officialRequired)
	f := injectPackage(t, officialKey, "official", "inject-official")
	a, err := p.Stage(ctx, f.descriptor, f.signature, bytes.NewReader(f.archive))
	if err != nil {
		t.Fatal(err)
	}
	if !p.officialSigned(a.Descriptor) {
		t.Fatal("官方钥匙签的包未被认作官方签名")
	}
	// 本地钥匙签、不声明注入的包照常安装，但不是官方签名。
	plain := signedAs(t, signedV3Package(t, localKey, storeManifest(t, "plain-local"), storeRoutes), localKey, "local")
	a, err = p.Stage(ctx, plain.descriptor, plain.signature, bytes.NewReader(plain.archive))
	if err != nil || p.officialSigned(a.Descriptor) {
		t.Fatal(a.Descriptor.KeyID, err)
	}
	// 同一个钥匙 ID 在官方集合里是别的公钥：不算官方。
	p.setOfficial(map[string]ed25519.PublicKey{"local": otherPub})
	g := injectPackage(t, localKey, "local", "inject-mismatch")
	_, err = p.Stage(ctx, g.descriptor, g.signature, bytes.NewReader(g.archive))
	wantContractError(t, err, pc.Forbidden, officialRequired)
	// 后台看到的是这句原因，而不是笼统的“权限不足”。
	if e := kerrors.FromError(apiError(err)); e.Code != 403 || e.Message != officialRequired {
		t.Fatalf("%+v", e)
	}
}

// 官方钥匙集合只来自编译内嵌档案：环境变量档案与 plugin_trusted_keys 里的钥匙即使能验签也不算。
func TestOfficialKeysComeOnlyFromEmbeddedProfile(t *testing.T) {
	embeddedPub, embeddedKey := newKey(t)
	envPub, envKey := newKey(t)
	profile := func(pub ed25519.PublicKey) []byte {
		raw, _ := json.Marshal(ma.PublicProfile{ProfileID: "official", Origin: "https://market.zcard.dev", LicenseIssuer: "https://market.zcard.dev",
			DistributionRoots: map[string]string{"official-dist": base64.StdEncoding.EncodeToString(pub)},
			LicenseRoots:      map[string]string{"official-license": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))}})
		return raw
	}
	old, version := marketprofile.EmbeddedBase64, BuildVersion
	t.Cleanup(func() { marketprofile.EmbeddedBase64, BuildVersion = old, version })
	BuildVersion = "1.2.144"
	ctx := context.Background()
	stage := func(t *testing.T, cfg *conf.Data, f packageFixture) error {
		t.Helper()
		p, err := ProvideFilePackages(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Stage(ctx, f.descriptor, f.signature, bytes.NewReader(f.archive))
		return err
	}
	newConf := func(t *testing.T) *conf.Data { return &conf.Data{PluginDataDir: t.TempDir()} }

	t.Run("内嵌档案", func(t *testing.T) {
		t.Setenv("ZCARD_MARKET_PROFILE", "")
		marketprofile.EmbeddedBase64 = base64.StdEncoding.EncodeToString(profile(embeddedPub))
		if err := stage(t, newConf(t), injectPackage(t, embeddedKey, "official-dist", "inject-embedded")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("环境变量档案", func(t *testing.T) {
		marketprofile.EmbeddedBase64 = ""
		path := filepath.Join(t.TempDir(), "profile.json")
		if err := os.WriteFile(path, profile(envPub), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZCARD_MARKET_PROFILE", path)
		err := stage(t, newConf(t), injectPackage(t, envKey, "official-dist", "inject-env"))
		wantContractError(t, err, pc.Forbidden, officialRequired)
		// 同一把钥匙签的普通包照常可装：钥匙是可信的，只是不官方。
		plain := signedAs(t, signedV3Package(t, envKey, storeManifest(t, "plain-env"), storeRoutes), envKey, "official-dist")
		if err = stage(t, newConf(t), plain); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("环境变量档案覆盖内嵌档案的同名钥匙", func(t *testing.T) {
		marketprofile.EmbeddedBase64 = base64.StdEncoding.EncodeToString(profile(embeddedPub))
		path := filepath.Join(t.TempDir(), "profile.json")
		if err := os.WriteFile(path, profile(envPub), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZCARD_MARKET_PROFILE", path)
		err := stage(t, newConf(t), injectPackage(t, envKey, "official-dist", "inject-override"))
		wantContractError(t, err, pc.Forbidden, officialRequired)
	})
	t.Run("plugin_trusted_keys", func(t *testing.T) {
		marketprofile.EmbeddedBase64 = ""
		t.Setenv("ZCARD_MARKET_PROFILE", "")
		cfg := newConf(t)
		cfg.PluginTrustedKeys = map[string]string{"official-dist": base64.StdEncoding.EncodeToString(embeddedPub)}
		err := stage(t, cfg, injectPackage(t, embeddedKey, "official-dist", "inject-trusted"))
		wantContractError(t, err, pc.Forbidden, officialRequired)
	})
}

// 换成没有内置档案的构建后：已装的注入插件读包不失败、接口照常，但失去注入资格并给出原因。
func TestInjectEligibilityFollowsBuild(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		root := t.TempDir()
		p, key := driverPackagesAt(t, root)
		p.setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
		m := newDriverManager(d, p)
		id := uniqueDriverID("in")
		f := injectPackage(t, key, "test-artifact", id)
		installDriver(t, ctx, m, f)
		if e, err := m.InjectEligibility(ctx, id); err != nil || !e.Eligible || e.Reason != "" {
			t.Fatalf("官方构建: %+v %v", e, err)
		}
		plainID := uniqueDriverID("pl")
		plain := signedV3Package(t, key, storeManifest(t, plainID), storeRoutes)
		installDriver(t, ctx, m, plain)
		if e, err := m.InjectEligibility(ctx, plainID); err != nil || e.Eligible || e.Reason != "inject_not_declared" {
			t.Fatalf("未声明注入: %+v %v", e, err)
		}
		if e, err := m.InjectEligibility(ctx, uniqueDriverID("absent")); err != nil || e.Eligible || e.Reason != "not_installed" {
			t.Fatalf("未安装: %+v %v", e, err)
		}

		// 同一数据目录，换成没有官方钥匙集合的构建。
		p2, _ := driverPackagesAt(t, root)
		restarted := newDriverManager(d, p2)
		if err := restarted.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		if e, err := restarted.InjectEligibility(ctx, id); err != nil || e.Eligible || e.Reason != "official_signature_required" {
			t.Fatalf("非官方构建: %+v %v", e, err)
		}
		hook := RouteInvocation{Entry: RouteEntryPublic, Caller: rt.Caller{Kind: rt.CallerVisitor, VisitorID: "v"}, Method: "POST"}
		if reply, err := restarted.InvokeRoute(ctx, id, "hook", hook); err != nil || string(reply.Body) != `{"ok":true}` {
			t.Fatalf("其余能力: %s %v", reply.Body, err)
		}
		// 停用后不再注入。
		if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
			t.Fatal(err)
		}
		if e, err := m.InjectEligibility(ctx, id); err != nil || e.Eligible || e.Reason != "plugin_disabled" {
			t.Fatalf("停用: %+v %v", e, err)
		}
	})
}
