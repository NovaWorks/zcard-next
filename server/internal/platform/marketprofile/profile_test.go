package marketprofile

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	ma "github.com/NovaWorks/zcard-next/server/internal/platform/marketaccount"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileReleaseGate(t *testing.T) {
	old, required := EmbeddedBase64, RequireOfficial
	t.Cleanup(func() { EmbeddedBase64 = old; RequireOfficial = required })
	EmbeddedBase64 = ""
	RequireOfficial = ""
	t.Setenv("ZCARD_MARKET_PROFILE", "")
	if p, e := Load(); e != nil || p != nil {
		t.Fatal(p, e)
	}
	RequireOfficial = "true"
	if _, e := Load(); e == nil {
		t.Fatal("missing official profile accepted")
	}
	p := ma.PublicProfile{ProfileID: "official", Origin: "https://market.zcard.dev", LicenseIssuer: "https://market.zcard.dev", DistributionRoots: map[string]string{"distribution": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))}, LicenseRoots: map[string]string{"license": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))}}
	raw, _ := json.Marshal(p)
	EmbeddedBase64 = base64.StdEncoding.EncodeToString(raw)
	if _, e := Load(); e != nil {
		t.Fatal(e)
	}
	for _, origin := range []string{"https://market.example.com", "https://localhost", "http://market.zcard.dev", "https://127.0.0.1", "https://market.zcard.dev/path"} {
		p.Origin = origin
		p.LicenseIssuer = origin
		raw, _ = json.Marshal(p)
		if _, e := Parse(raw, true); e == nil {
			t.Fatal(origin)
		}
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	os.WriteFile(path, []byte(`{}`), 0600)
	t.Setenv("ZCARD_MARKET_PROFILE", path)
	if _, e := Load(); e == nil {
		t.Fatal("bad explicit config fell back silently")
	}
}

// LoadEmbedded 只认编译内嵌的档案，不读环境变量 ZCARD_MARKET_PROFILE。
func TestLoadEmbeddedIgnoresEnvironment(t *testing.T) {
	old := EmbeddedBase64
	t.Cleanup(func() { EmbeddedBase64 = old })
	p := ma.PublicProfile{ProfileID: "official", Origin: "https://market.zcard.dev", LicenseIssuer: "https://market.zcard.dev", DistributionRoots: map[string]string{"distribution": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))}, LicenseRoots: map[string]string{"license": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))}}
	raw, _ := json.Marshal(p)
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZCARD_MARKET_PROFILE", path)
	EmbeddedBase64 = ""
	if got, err := LoadEmbedded(); err != nil || got != nil {
		t.Fatal("环境变量档案被当成内嵌档案", got, err)
	}
	if got, err := Load(); err != nil || got == nil {
		t.Fatal("Load 仍应读取环境变量档案", got, err)
	}
	p.DistributionRoots = map[string]string{"embedded": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))}
	raw, _ = json.Marshal(p)
	EmbeddedBase64 = base64.StdEncoding.EncodeToString(raw)
	got, err := LoadEmbedded()
	if err != nil || got == nil || got.DistributionRoots["embedded"] == "" || got.DistributionRoots["distribution"] != "" {
		t.Fatal(got, err)
	}
	EmbeddedBase64 = "!!"
	if _, err = LoadEmbedded(); err == nil {
		t.Fatal("损坏的内嵌档案被接受")
	}
}
