// Package marketextended 是给认识清单 v2 的宿主用的目录：条目可以是 v1 或 v2 清单。
// 免费目录为接口版本 3，付费目录为接口版本 4。marketcontract（1）与 marketlicensed（2）保持冻结。
package marketextended

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"time"

	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

const (
	FreeAPIVersion = "3"
	FreePrefix     = "/api/market/v3"
	PaidAPIVersion = "4"
	PaidPrefix     = "/api/market/v4"
)

// SigningMessage 的签名域随接口版本区分，两代目录的签名不会互相通用。
func SigningMessage(c mc.Catalog) ([]byte, error) {
	if c.APIVersion != FreeAPIVersion && c.APIVersion != PaidAPIVersion {
		return nil, fmt.Errorf("unsupported catalog version")
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return nil, e
	}
	return append([]byte("zcard.market.catalog.v"+c.APIVersion+"\n"), raw...), nil
}

func Sign(c mc.Catalog, keyID string, key ed25519.PrivateKey) (mc.Envelope, error) {
	if len(key) != ed25519.PrivateKeySize {
		return mc.Envelope{}, fmt.Errorf("invalid catalog key")
	}
	raw, e := SigningMessage(c)
	if e != nil {
		return mc.Envelope{}, e
	}
	return mc.Envelope{Catalog: c, KeyID: keyID, Signature: ed25519.Sign(key, raw)}, nil
}

// Verify 与 marketlicensed.Verify 规则一致；paid 决定接口版本、下载路径前缀，
// 并且为假时只接受免费条目。
func Verify(e mc.Envelope, origin string, keys map[string]ed25519.PublicKey, now time.Time, paid bool) error {
	version, prefix := FreeAPIVersion, FreePrefix
	if paid {
		version, prefix = PaidAPIVersion, PaidPrefix
	}
	c := e.Catalog
	key := keys[e.KeyID]
	raw, err := SigningMessage(c)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, raw, e.Signature) {
		return fmt.Errorf("untrusted catalog signature")
	}
	normalized, err := mc.Origin(c.Origin)
	if err != nil || normalized != origin || c.Origin != origin || c.APIVersion != version {
		return fmt.Errorf("catalog origin or API mismatch")
	}
	if _, err = mc.Revision(c.Revision); err != nil {
		return err
	}
	if c.IssuedAt <= 0 || c.IssuedAt > now.Add(30*time.Second).Unix() || c.ExpiresAt <= now.Unix() || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > int64(mc.CatalogLifetime/time.Second) {
		return fmt.Errorf("catalog expired or invalid validity interval")
	}
	if len(c.Entries) > mc.MaxEntries || c.Entries == nil {
		return fmt.Errorf("catalog entry limit")
	}
	seen := map[string]bool{}
	for _, v := range c.Entries {
		id := v.Descriptor.PluginID + "@" + v.Descriptor.Version
		if seen[id] || len(v.Name) == 0 || len(v.Name) > 128 {
			return fmt.Errorf("duplicate or invalid catalog entry")
		}
		seen[id] = true
		msg, err := pc.SigningMessage(v.Descriptor)
		key := keys[v.Descriptor.KeyID]
		if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, msg, v.Signature) {
			return fmt.Errorf("untrusted artifact descriptor")
		}
		manifest, _ := json.Marshal(v.Manifest)
		mode := v.Manifest.Entitlement.Mode
		// pc.Validate 同时接受 v1 与 v2 清单。
		if pc.Validate(pc.ManifestKind, manifest) != nil || v.Manifest.ID != v.Descriptor.PluginID || v.Manifest.Version != v.Descriptor.Version || (mode != "free" && !(paid && mode == "paid")) {
			return fmt.Errorf("invalid or unsupported entry manifest")
		}
		// ZIP 校验器会拿清单原始字节与描述文件核对。
		if v.ArtifactPath != prefix+"/artifacts/"+v.Descriptor.ArchiveSHA256 {
			return fmt.Errorf("artifact path mismatch")
		}
	}
	return nil
}
