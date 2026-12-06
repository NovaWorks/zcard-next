package plugincontract

// CurrentHost 返回本版本宿主的能力声明：接口版本 3，并显式接受 v1、v2 清单；
// 提供下单钩子、货源驱动与插件接口三种能力，以及商品编辑与插件设置两个界面扩展点。
func CurrentHost(coreVersion string, paidEntitlements bool) Host {
	return Host{
		PaidEntitlements:  paidEntitlements,
		CoreVersion:       coreVersion,
		APIVersion:        HostAPIVersionV3,
		LegacyAPIVersions: map[string]bool{"1": true, HostAPIVersionV2: true},
		Capabilities:      map[string]bool{HookOrderPreCreate: true, CapabilitySupplyAdapter: true, CapabilityHTTPRoute: true},
		UIExtensions:      map[string]bool{ProductEditor: true, SettingsEditor: true},
	}
}
