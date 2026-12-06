package marketextended

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// signedEntry 用测试密钥为夹具清单现签描述文件，返回目录条目。
func signedEntry(t *testing.T, key ed25519.PrivateKey, fixture, prefix string) mc.Entry {
	t.Helper()
	raw, err := os.ReadFile("../plugincontract/testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("b", 64)
	d := pc.ArtifactDescriptor{SchemaVersion: 1, PluginID: m.ID, Version: m.Version, ManifestSHA256: strings.Repeat("a", 64), ArchiveSHA256: digest, ArchiveBytes: "1024", KeyID: "artifact"}
	msg, err := pc.SigningMessage(d)
	if err != nil {
		t.Fatal(err)
	}
	return mc.Entry{Name: m.ID, Descriptor: d, Signature: ed25519.Sign(key, msg), Manifest: m, ArtifactPath: prefix + "/artifacts/" + digest}
}

func TestExtendedCatalogCarriesBothGenerations(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	keys := map[string]ed25519.PublicKey{"catalog": pub, "artifact": pub}
	now := time.Now()
	origin := "https://market.example.com"
	build := func(version, prefix string) mc.Catalog {
		return mc.Catalog{APIVersion: version, Origin: origin, Revision: "3", IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(),
			Entries: []mc.Entry{signedEntry(t, key, "manifest-valid.json", prefix), signedEntry(t, key, "manifest-v2-driver.json", prefix)}}
	}
	roundTrip := func(c mc.Catalog) mc.Envelope {
		e, err := Sign(c, "catalog", key)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(e)
		out, err := mc.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	free := roundTrip(build("3", FreePrefix))
	if err := Verify(free, origin, keys, now, false); err != nil {
		t.Fatal(err)
	}
	if mc.Verify(free, origin, keys, now) == nil {
		t.Fatal("v3 目录被冻结的 v1 校验接受")
	}
	if Verify(free, origin, keys, now, true) == nil {
		t.Fatal("v3 目录被当作付费目录接受")
	}

	paid := roundTrip(build("4", PaidPrefix))
	if err := Verify(paid, origin, keys, now, true); err != nil {
		t.Fatal(err)
	}
	if Verify(paid, origin, keys, now, false) == nil {
		t.Fatal("v4 目录被当作免费目录接受")
	}

	// 免费目录里不得出现付费条目。
	c := build("3", FreePrefix)
	c.Entries[0].Manifest.Entitlement.Mode = "paid"
	if Verify(roundTrip(c), origin, keys, now, false) == nil {
		t.Fatal("免费目录接受了付费条目")
	}
	// 付费目录可以含付费条目。
	c = build("4", PaidPrefix)
	c.Entries[0].Manifest.Entitlement.Mode = "paid"
	if err := Verify(roundTrip(c), origin, keys, now, true); err != nil {
		t.Fatal(err)
	}

	// 免费目录的路径用了付费前缀。
	if Verify(roundTrip(build("3", PaidPrefix)), origin, keys, now, false) == nil {
		t.Fatal("路径前缀与目录代际不符仍被接受")
	}

	// 篡改任一条目的清单，目录签名失效。
	for i := range free.Catalog.Entries {
		bad := roundTrip(build("3", FreePrefix))
		bad.Catalog.Entries[i].Manifest.Version = "9.9.9"
		if Verify(bad, origin, keys, now, false) == nil {
			t.Fatal("篡改清单后签名校验仍通过")
		}
	}

	// 不支持的接口版本不能签名。
	if _, err := Sign(build("2", FreePrefix), "catalog", key); err == nil {
		t.Fatal("接口版本 2 被签名")
	}
}
