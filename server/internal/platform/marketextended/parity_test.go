package marketextended

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	ml "github.com/NovaWorks/zcard-next/server/internal/platform/marketlicensed"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// TestVerifyIsAsStrictAsLicensed 防止 Verify 与冻结的 marketlicensed.Verify 规则漂移：
// 每一种让目录非法的改动，接口版本 2 与接口版本 4 的校验都必须拒绝；基线两边都通过。
func TestVerifyIsAsStrictAsLicensed(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	keys := map[string]ed25519.PublicKey{"catalog": pub, "artifact": pub}
	now := time.Now()
	origin := "https://market.example.com"

	type generation struct {
		version, prefix string
		sign            func(mc.Catalog) (mc.Envelope, error)
		verify          func(mc.Envelope) error
	}
	generations := []generation{
		{"2", ml.Prefix,
			func(c mc.Catalog) (mc.Envelope, error) { return ml.Sign(c, "catalog", key) },
			func(e mc.Envelope) error { return ml.Verify(e, origin, keys, now) }},
		{"4", PaidPrefix,
			func(c mc.Catalog) (mc.Envelope, error) { return Sign(c, "catalog", key) },
			func(e mc.Envelope) error { return Verify(e, origin, keys, now, true) }},
	}

	// entry 现签一个版本为 0.1.<n> 的条目，描述文件用 artifact 密钥签名。
	entry := func(g generation, n int) mc.Entry {
		version := fmt.Sprintf("0.1.%d", n)
		raw, err := os.ReadFile("../plugincontract/testdata/manifest-valid.json")
		if err != nil {
			t.Fatal(err)
		}
		var m pc.Manifest
		if err = json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m.Version = version
		digest := strings.Repeat("b", 64)
		d := pc.ArtifactDescriptor{SchemaVersion: 1, PluginID: m.ID, Version: version, ManifestSHA256: strings.Repeat("a", 64), ArchiveSHA256: digest, ArchiveBytes: "1024", KeyID: "artifact"}
		msg, err := pc.SigningMessage(d)
		if err != nil {
			t.Fatal(err)
		}
		return mc.Entry{Name: "gate", Descriptor: d, Signature: ed25519.Sign(key, msg), Manifest: m, ArtifactPath: g.prefix + "/artifacts/" + digest}
	}
	// resign 在改动清单、路径等字段后重新签描述文件，使目录只因这一项改动而非法。
	resign := func(e *mc.Entry) {
		msg, err := pc.SigningMessage(e.Descriptor)
		if err != nil {
			t.Fatal(err)
		}
		e.Signature = ed25519.Sign(key, msg)
	}

	cases := []struct {
		name string
		cat  func(c *mc.Catalog)  // 签名前改目录
		env  func(e *mc.Envelope) // 签名后改信封
		many bool                 // 条目数超过上限（条目按各代前缀现签）
	}{
		{name: "baseline"},
		{name: "expired", cat: func(c *mc.Catalog) {
			c.IssuedAt = now.Add(-2 * time.Minute).Unix()
			c.ExpiresAt = now.Add(-time.Minute).Unix()
		}},
		{name: "issued in the future", cat: func(c *mc.Catalog) { c.IssuedAt = now.Add(time.Hour).Unix(); c.ExpiresAt = c.IssuedAt + 60 }},
		{name: "issuedAt not positive", cat: func(c *mc.Catalog) { c.IssuedAt = 0 }},
		{name: "expires before issued", cat: func(c *mc.Catalog) { c.ExpiresAt = c.IssuedAt }},
		{name: "lifetime too long", cat: func(c *mc.Catalog) { c.ExpiresAt = c.IssuedAt + 301 }},
		{name: "origin mismatch", cat: func(c *mc.Catalog) { c.Origin = "https://other.example.com" }},
		{name: "origin not normalized", cat: func(c *mc.Catalog) { c.Origin = origin + "/" }},
		{name: "invalid revision", cat: func(c *mc.Catalog) { c.Revision = "02" }},
		{name: "nil entries", cat: func(c *mc.Catalog) { c.Entries = nil }},
		{name: "too many entries", many: true},
		{name: "duplicate entry", cat: func(c *mc.Catalog) { c.Entries = append(c.Entries, c.Entries[0]) }},
		{name: "empty name", cat: func(c *mc.Catalog) { c.Entries[0].Name = "" }},
		{name: "name too long", cat: func(c *mc.Catalog) { c.Entries[0].Name = strings.Repeat("n", 129) }},
		{name: "descriptor signature tampered", cat: func(c *mc.Catalog) { c.Entries[0].Signature = make([]byte, ed25519.SignatureSize) }},
		{name: "descriptor key unknown", cat: func(c *mc.Catalog) { c.Entries[0].Descriptor.KeyID = "nobody"; resign(&c.Entries[0]) }},
		{name: "manifest version mismatch", cat: func(c *mc.Catalog) { c.Entries[0].Manifest.Version = "9.9.9" }},
		{name: "manifest id mismatch", cat: func(c *mc.Catalog) { c.Entries[0].Manifest.ID = "someone-else" }},
		{name: "manifest invalid", cat: func(c *mc.Catalog) { c.Entries[0].Manifest.Entry = "../main.js" }},
		{name: "entitlement mode unknown", cat: func(c *mc.Catalog) { c.Entries[0].Manifest.Entitlement.Mode = "trial" }},
		{name: "artifact path wrong prefix", cat: func(c *mc.Catalog) {
			c.Entries[0].ArtifactPath = "/api/market/v1/artifacts/" + c.Entries[0].Descriptor.ArchiveSHA256
		}},
		{name: "artifact path wrong digest", cat: func(c *mc.Catalog) {
			c.Entries[0].ArtifactPath = strings.TrimSuffix(c.Entries[0].ArtifactPath, "b") + "c"
		}},
		{name: "catalog signature tampered", env: func(e *mc.Envelope) { e.Signature = make([]byte, ed25519.SignatureSize) }},
		{name: "catalog key unknown", env: func(e *mc.Envelope) { e.KeyID = "attacker" }},
		{name: "catalog revision changed after signing", env: func(e *mc.Envelope) { e.Catalog.Revision = "4" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, g := range generations {
				c := mc.Catalog{APIVersion: g.version, Origin: origin, Revision: "3", IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Entries: []mc.Entry{entry(g, 0)}}
				if tc.cat != nil {
					tc.cat(&c)
				}
				if tc.many {
					c.Entries = nil
					for i := 0; i <= mc.MaxEntries; i++ {
						c.Entries = append(c.Entries, entry(g, i))
					}
				}
				e, err := g.sign(c)
				if err != nil {
					t.Fatal(err)
				}
				if tc.env != nil {
					tc.env(&e)
				}
				err = g.verify(e)
				if tc.name == "baseline" {
					if err != nil {
						t.Fatalf("接口版本 %s 基线被拒绝: %v", g.version, err)
					}
				} else if err == nil {
					t.Fatalf("接口版本 %s 接受了非法目录", g.version)
				}
			}
		})
	}
}
