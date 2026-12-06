//go:build plugintest

package pluginruntime

import (
	"net/url"
	"os"
	"slices"
	"strings"
)

// OutboundRewriteEnv 只在测试构建（-tags plugintest）里生效，格式 "域名=本机地址"，
// 例如 "api.telegram.org=http://127.0.0.1:18099"：把发往清单已声明的这个域名的请求改发到本机模拟服务器，
// 路径与查询串保留。本机地址必须是带端口的回环地址字面量（httpx 只放行这一个地址）。
const OutboundRewriteEnv = "ZCARD_PLUGINTEST_OUTBOUND"

func outboundRule() (host, origin string, ok bool) {
	host, origin, ok = strings.Cut(os.Getenv(OutboundRewriteEnv), "=")
	return strings.TrimSpace(host), strings.TrimSpace(origin), ok && host != "" && origin != ""
}

// rewriteOutbound 在目的地检查之后、拨号之前调用：只改写清单声明过的那一个域名。
func rewriteOutbound(allowedHosts []string, target string) string {
	host, origin, ok := outboundRule()
	if !ok || !slices.ContainsFunc(allowedHosts, func(h string) bool { return strings.EqualFold(h, host) }) {
		return target
	}
	u, err := url.Parse(target)
	o, err2 := url.Parse(origin)
	if err != nil || err2 != nil || !strings.EqualFold(u.Hostname(), host) {
		return target
	}
	u.Scheme, u.Host = o.Scheme, o.Host
	return u.String()
}

// outboundTestOrigin 让出站客户端放行改写目标这一个本机地址（创建引擎时读取环境变量）。
func outboundTestOrigin() string {
	_, origin, _ := outboundRule()
	return origin
}
