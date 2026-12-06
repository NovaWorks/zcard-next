package plugincontract

import (
	"bytes"
	"encoding/json"
	"path"
	"regexp"
)

// 清单 v3 在 v2 之上增加插件接口、沙箱页面、注入界面与声明式设置；第一、二代清单的规则不变。
const (
	SchemaVersionV3     = 3
	HostAPIVersionV3    = "3"
	CapabilityHTTPRoute = "http.route.v1"
	SettingsEditor      = "admin.plugin.settings.v1" // 声明了 settings 的插件在后台获得的设置页扩展点

	ScopeMemberRead       = "storefront:member:read" // 前台接口可拿到会员 ID 与昵称
	ScopeInjectStorefront = "ui:inject:storefront"
	ScopeInjectAdmin      = "ui:inject:admin"

	// 接口调用方
	AudienceStorefront = "storefront"
	AudienceAdmin      = "admin"
	AudienceWebhook    = "webhook"
	AudienceBridge     = "bridge" // 只经沙箱通道调用，必须指明所属页面

	// 沙箱页面挂载位置
	MountStorefrontFloating = "storefront.floating" // 每个插件最多一个
	MountAdminPage          = "admin.page"

	// 注入挂载点
	SlotStorefrontProductAfterBuy = "storefront.product.after-buy" // 需要 ui:inject:storefront
	SlotAdminOrderDetailActions   = "admin.order.detail.actions"   // 需要 ui:inject:admin

	// 设置字段类型
	SettingText   = "text"
	SettingNumber = "number"
	SettingSwitch = "switch"
	SettingSelect = "select"
	SettingSecret = "secret" // 加密保存、不回显、只在服务端可读

	// 安装包 ui/ 目录与接口请求体的上限（冻结常量之外新增）
	MaxUIFiles            = 64
	MaxUIBytes            = 2 << 20
	DefaultRouteBodyBytes = 16 << 10
	MaxRouteBodyBytes     = 256 << 10
)

// Route 是插件声明的一个 HTTP 接口，脚本里对应全局对象 routes 的同名函数。
type Route struct {
	ID           string `json:"id"`
	Audience     string `json:"audience"`
	Page         string `json:"page,omitempty"`         // 仅 bridge：所属 UIPage 的 ID，决定按前台还是后台规则鉴权
	MaxBodyBytes int    `json:"maxBodyBytes,omitempty"` // 0 表示默认 16 KiB
}

// BodyLimit 返回该接口实际生效的请求体上限。
func (r Route) BodyLimit() int {
	if r.MaxBodyBytes == 0 {
		return DefaultRouteBodyBytes
	}
	return r.MaxBodyBytes
}

// UIPage 是在沙箱 iframe 里加载的插件页面。
type UIPage struct {
	ID     string `json:"id"`
	Mount  string `json:"mount"`
	Entry  string `json:"entry"` // ui/ 下的 .html
	Title  string `json:"title"`
	Icon   string `json:"icon,omitempty"` // ui/ 下的图片文件
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// UIInject 是以同源 ES 模块方式注入宿主挂载点的入口，只允许官方签名的安装包使用。
type UIInject struct {
	Target string `json:"target"`
	Entry  string `json:"entry"` // ui/ 下的 .js 或 .mjs
}

// SettingField 是后台设置页的一个字段。
type SettingField struct {
	Key      string          `json:"key"`
	Type     string          `json:"type"`
	Label    string          `json:"label"`
	Required bool            `json:"required"`
	Default  json.RawMessage `json:"default,omitempty"` // 与 Type 对应的 JSON 值；secret 不允许默认值
	Options  []SettingOption `json:"options,omitempty"` // 仅 select
}

// SettingOption 是下拉字段的一个选项。
type SettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// uiPathPattern：ui/ 开头、相对、无空段，每段不以点开头（排除 . 与 ..），只用 URL 安全字符。
var uiPathPattern = regexp.MustCompile(`^ui(/[A-Za-z0-9_-][A-Za-z0-9._-]*)+$`)

// uiExtensions 是安装包 ui/ 目录允许的文件扩展名。
var uiExtensions = map[string]bool{
	".html": true, ".js": true, ".mjs": true, ".css": true, ".png": true,
	".jpg": true, ".svg": true, ".woff2": true, ".json": true,
}

// UIFileAllowed 报告安装包内的路径是否是合法的 ui/ 文件（规范化路径 + 扩展名白名单）。
func UIFileAllowed(name string) bool {
	return len(name) <= 200 && uiPathPattern.MatchString(name) && path.Clean(name) == name && uiExtensions[path.Ext(name)]
}

// hasV3Fields 报告清单是否带了任何第三代字段。
func (m Manifest) hasV3Fields() bool {
	return len(m.Routes) > 0 || len(m.UIPages) > 0 || len(m.UIInject) > 0 || len(m.Settings) > 0
}

// checkManifestV3 做 v3 清单的交叉校验：先沿用 v2 的能力与权限规则（接口插件也可出站），再校验第三代字段。
func checkManifestV3(m *Manifest) error {
	routes := m.HasCapability(CapabilityHTTPRoute)
	if err := checkCapabilityScopes(m, m.HasCapability(CapabilitySupplyAdapter) || routes); err != nil {
		return err
	}
	scopes := map[string]bool{}
	for _, s := range m.Scopes {
		scopes[s] = true
	}
	if routes != (len(m.Routes) > 0) {
		return invalid("http route capability and routes mismatch")
	}
	if scopes[ScopeMemberRead] && !routes {
		return invalid("storefront:member:read requires routes")
	}
	pages := map[string]bool{}
	floating := false
	for _, p := range m.UIPages {
		if pages[p.ID] {
			return invalid("duplicate UI page ID")
		}
		pages[p.ID] = true
		if p.Mount == MountStorefrontFloating {
			if floating {
				return invalid("at most one storefront.floating page")
			}
			floating = true
		}
		if !UIFileAllowed(p.Entry) || path.Ext(p.Entry) != ".html" {
			return invalid("UI page entry must be an .html file under ui/")
		}
		if p.Icon != "" && (!UIFileAllowed(p.Icon) || !imageExt(p.Icon)) {
			return invalid("UI page icon must be an image under ui/")
		}
	}
	ids := map[string]bool{}
	for _, r := range m.Routes {
		if ids[r.ID] {
			return invalid("duplicate route ID")
		}
		ids[r.ID] = true
		if r.Audience == AudienceBridge {
			if !pages[r.Page] {
				return invalid("bridge route must name a declared UI page")
			}
		} else if r.Page != "" {
			return invalid("only bridge routes may name a UI page")
		}
	}
	targets := map[string]bool{}
	for _, in := range m.UIInject {
		if targets[in.Target] {
			return invalid("duplicate UI inject target")
		}
		targets[in.Target] = true
		if ext := path.Ext(in.Entry); !UIFileAllowed(in.Entry) || (ext != ".js" && ext != ".mjs") {
			return invalid("UI inject entry must be a .js or .mjs module under ui/")
		}
	}
	if targets[SlotStorefrontProductAfterBuy] != scopes[ScopeInjectStorefront] || targets[SlotAdminOrderDetailActions] != scopes[ScopeInjectAdmin] {
		return invalid("UI inject targets and scopes mismatch")
	}
	return checkSettings(m.Settings)
}

func imageExt(name string) bool {
	switch path.Ext(name) {
	case ".png", ".jpg", ".svg":
		return true
	}
	return false
}

// checkSettings 校验设置字段：键唯一、下拉必须有选项且值唯一、默认值与类型一致、敏感字段没有默认值。
func checkSettings(fields []SettingField) error {
	keys := map[string]bool{}
	for _, f := range fields {
		if keys[f.Key] {
			return invalid("duplicate setting key")
		}
		keys[f.Key] = true
		if (f.Type == SettingSelect) != (len(f.Options) > 0) {
			return invalid("only select settings have options, and they must")
		}
		values := map[string]bool{}
		for _, o := range f.Options {
			if values[o.Value] {
				return invalid("duplicate select option")
			}
			values[o.Value] = true
		}
		if len(f.Default) == 0 {
			continue
		}
		var v any
		d := json.NewDecoder(bytes.NewReader(f.Default))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			return invalid("invalid setting default")
		}
		ok := false
		switch x := v.(type) {
		case string:
			ok = f.Type == SettingText || (f.Type == SettingSelect && values[x])
		case json.Number:
			ok = f.Type == SettingNumber
		case bool:
			ok = f.Type == SettingSwitch
		}
		if !ok {
			return invalid("setting default does not match its type")
		}
	}
	return nil
}
