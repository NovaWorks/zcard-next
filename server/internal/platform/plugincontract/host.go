package plugincontract

// CurrentHost 返回本版本宿主的能力声明：接口版本 2，并显式接受 v1 清单，
// 并额外提供货源驱动能力。
func CurrentHost(coreVersion string, paidEntitlements bool) Host {
	return Host{
		PaidEntitlements:  paidEntitlements,
		CoreVersion:       coreVersion,
		APIVersion:        HostAPIVersionV2,
		LegacyAPIVersions: map[string]bool{"1": true},
		Capabilities:      map[string]bool{HookOrderPreCreate: true, CapabilitySupplyAdapter: true},
		UIExtensions:      map[string]bool{ProductEditor: true},
	}
}
