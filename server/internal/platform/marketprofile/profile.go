// Package marketprofile loads only locally provisioned public trust roots.
package marketprofile

import (
	"encoding/base64"
	"fmt"
	ma "github.com/NovaWorks/zcard-next/server/internal/platform/marketaccount"
	"os"
)

// Injected by the explicit official build target. Ordinary offline builds may omit it.
var EmbeddedBase64 string
var RequireOfficial string

func Load() (*ma.PublicProfile, error) {
	var raw []byte
	var e error
	if path := os.Getenv("ZCARD_MARKET_PROFILE"); path != "" {
		raw, e = os.ReadFile(path)
	} else if EmbeddedBase64 != "" {
		raw, e = base64.StdEncoding.Strict().DecodeString(EmbeddedBase64)
	}
	if e != nil {
		return nil, fmt.Errorf("cannot read local official market profile")
	}
	if len(raw) == 0 {
		if RequireOfficial == "true" {
			return nil, fmt.Errorf("official market profile required")
		}
		return nil, nil
	}
	return Parse(raw, true)
}

// LoadEmbedded 只读编译时内嵌的官方档案，不看环境变量 ZCARD_MARKET_PROFILE；没有内嵌档案时返回 nil。
// 注入资格只认这里的分发公钥：环境变量档案可以指定信任的钥匙，但不能让本地签的包冒充官方。
func LoadEmbedded() (*ma.PublicProfile, error) {
	if EmbeddedBase64 == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(EmbeddedBase64)
	if err != nil {
		return nil, fmt.Errorf("cannot read embedded official market profile")
	}
	return Parse(raw, true)
}
func Parse(raw []byte, official bool) (*ma.PublicProfile, error) {
	var p ma.PublicProfile
	if ma.Decode("PublicProfile", raw, &p, ma.MaxRequestBytes) != nil || ma.ValidateProfile(p, official) != nil {
		return nil, fmt.Errorf("invalid official market public profile")
	}
	return &p, nil
}
