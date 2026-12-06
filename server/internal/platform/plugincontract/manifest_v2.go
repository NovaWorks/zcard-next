package plugincontract

import (
	"net/netip"
	"strings"
)

// 清单 v2 在 v1 之上增加货源驱动声明；v1 清单的字节与校验规则保持不变。
const (
	SchemaVersionV2         = 2
	HostAPIVersionV2        = "2"
	CapabilitySupplyAdapter = "supply.adapter.v1"
	ScopeOrderValidate      = "order:validate"
	ScopeConfigRead         = "plugin:config:read"
	ScopeSupplyAdapter      = "supply:adapter"
	ScopeNetOutbound        = "net:outbound"
	ScopeNetHostPrefix      = "net:host:" // 后接固定出站域名，逐个进入权限确认
	MaxDriverPluginIDLen    = 23          // 渠道驱动字段 "plugin:<ID>" 受 30 字符列宽限制
	OptionalCategories      = "categories"
	OptionalRefund          = "refund"
	OptionalCallback        = "callback"
)

// DriverSpec 描述插件作为上游货源渠道驱动时的后台表单与可选操作。
type DriverSpec struct {
	DisplayName  string            `json:"displayName"`
	Instructions string            `json:"instructions"`
	Credentials  []CredentialField `json:"credentials"`
	Optional     []string          `json:"optional"`
}

// CredentialField 是驱动在后台要求填写的一项凭据。
type CredentialField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
}

// HasCapability 报告清单是否声明了某项必需能力。
func (m Manifest) HasCapability(name string) bool {
	for _, c := range m.RequiredCapabilities {
		if c == name {
			return true
		}
	}
	return false
}

// AllowedHosts 返回 scopes 中 net:host:* 去掉前缀后的域名，保持清单顺序。
func (m Manifest) AllowedHosts() []string {
	var hosts []string
	for _, s := range m.Scopes {
		if h, ok := strings.CutPrefix(s, ScopeNetHostPrefix); ok {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// checkManifestV2 做 v2 清单的交叉校验（结构定义之外的规则）：只有货源驱动可以出站。
func checkManifestV2(m *Manifest) error {
	return checkCapabilityScopes(m, m.HasCapability(CapabilitySupplyAdapter))
}

// checkCapabilityScopes 校验能力、权限与 driver 的一致性（v2、v3 共用）；outbound 表示本清单是否允许声明出站。
func checkCapabilityScopes(m *Manifest, outbound bool) error {
	scopes := map[string]bool{}
	hasHost := false
	for _, s := range m.Scopes {
		scopes[s] = true
		if h, ok := strings.CutPrefix(s, ScopeNetHostPrefix); ok {
			hasHost = true
			// 结构定义的域名格式放行纯数字标签，IP 字面量在这里拒绝。
			if _, err := netip.ParseAddr(h); err == nil {
				return invalid("net:host must be a domain name, not an IP address")
			}
		}
	}
	hook := m.HasCapability(HookOrderPreCreate)
	if hook != scopes[ScopeOrderValidate] || hook != scopes[ScopeConfigRead] {
		return invalid("order hook capability and scopes mismatch")
	}
	if !hook && len(m.UIContributions) > 0 {
		return invalid("UI contributions require the order hook")
	}
	supply := m.HasCapability(CapabilitySupplyAdapter)
	if supply != scopes[ScopeSupplyAdapter] || supply != (m.Driver != nil) || (supply && !scopes[ScopeNetOutbound]) || (scopes[ScopeNetOutbound] && !outbound) {
		return invalid("supply adapter capability, scopes and driver mismatch")
	}
	if supply && len(m.ID) > MaxDriverPluginIDLen {
		return invalid("driver plugin ID too long")
	}
	if hasHost && !scopes[ScopeNetOutbound] {
		return invalid("net:host requires net:outbound")
	}
	if m.Driver != nil {
		keys := map[string]bool{}
		for _, c := range m.Driver.Credentials {
			if keys[c.Key] {
				return invalid("duplicate credential key")
			}
			keys[c.Key] = true
		}
		opts := map[string]bool{}
		for _, o := range m.Driver.Optional {
			if opts[o] {
				return invalid("duplicate optional operation")
			}
			opts[o] = true
		}
	}
	return nil
}
