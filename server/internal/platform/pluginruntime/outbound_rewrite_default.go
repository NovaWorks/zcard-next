//go:build !plugintest

package pluginruntime

// 正式构建没有出站改写：两个函数都是空实现，出站请求一律发往脚本给出的原地址。

func rewriteOutbound(_ []string, target string) string { return target }

func outboundTestOrigin() string { return "" }
