// Package pluginui 嵌入插件界面的宿主脚本（/plugin-ui/loader.js）。
//
// 与 web/storefront、web/admin 前端产物不同，这里的脚本是手写源码、随仓库提交，
// 不依赖 fullstack 构建标签：API-only 构建同样托管 /plugin-ui/，前端外部部署时也能引用同一地址。
package pluginui

import _ "embed"

// BridgeHostJS 是沙箱通道宿主（函数 zcardBridgeHost，协议见 examples/plugins/sdk/BRIDGE_PROTOCOL.md）。
//
//go:embed bridge-host.js
var BridgeHostJS []byte

//go:embed loader.js
var loaderSource []byte

// LoaderJS 是 /plugin-ui/loader.js 的内容：通道宿主与加载脚本包进同一个闭包，不定义全局变量。
// 地址固定，内容与已装插件无关（插件清单由加载脚本运行时拉取）。
var LoaderJS = bundle(BridgeHostJS, loaderSource)

func bundle(parts ...[]byte) []byte {
	out := []byte("(function () {\n'use strict';\n")
	for _, p := range parts {
		out = append(out, p...)
		out = append(out, '\n')
	}
	return append(out, "})();\n"...)
}
