package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/NovaWorks/zcard-next/server/internal/platform/httpx"
	"github.com/dop251/goja"
)

var (
	requestMethods   = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}
	forbiddenHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection"}
)

// newDriverClient 创建驱动出站共用的客户端。私网拦截、DNS 复核和响应上限都在 httpx 里，
// 这里只把重定向改成不跟随：3xx 原样交给脚本，首跳地址仍由 httpx 的 RoundTrip 与拨号校验。
// 测试构建里 TestOrigin 留空时取出站改写的目标地址（正式构建为空）。
func newDriverClient(l DriverLimits) *http.Client {
	origin := l.TestOrigin
	if origin == "" {
		origin = outboundTestOrigin()
	}
	c, err := httpx.NewSafeClientWith(httpx.Options{Timeout: l.RequestTimeout, MaxResponseBytes: l.ResponseBytes, TestOrigin: origin})
	if err != nil {
		return nil
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// requestShim 在脚本时间里把请求对象拆成原始值再交给宿主：读取属性可能触发脚本的 getter，
// 不能放在预算暂停的宿主函数里做。请求头经事先捕获的 JSON.stringify 转成文本。
const requestShim = `(function(native,stringify){return function(req){
 if(req===null||typeof req!=='object')return native();
 var h=req.headers;
 return native(req.method,req.url,h===undefined?undefined:stringify(h),req.body);
};})`

func (s *hostState) installHTTP(o *goja.Object, stringify goja.Value) error {
	factory, err := s.vm.RunString(requestShim)
	if err != nil {
		return err
	}
	build, ok := goja.AssertFunction(factory)
	if !ok {
		return errors.New("request shim missing")
	}
	fn, err := build(goja.Undefined(), s.vm.ToValue(s.wrap(s.request)), stringify)
	if err != nil {
		return err
	}
	return o.Set("request", fn)
}

// request 的参数：method、url、请求头 JSON 文本（可缺省）、请求体（可缺省）。
func (s *hostState) request(call goja.FunctionCall) goja.Value {
	l := &s.pool.limits
	method := argText(call.Argument(0))
	if !slices.Contains(requestMethods, method) {
		throwHost(hostRequestInvalid, "method not allowed")
	}
	target := argText(call.Argument(1))
	u, err := url.Parse(target)
	if err != nil || u.User != nil || strings.Contains(target, "#") || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		throwHost(hostRequestInvalid, "invalid url")
	}
	header := http.Header{}
	if h := call.Argument(2); !goja.IsUndefined(h) {
		var m map[string]string
		if json.Unmarshal([]byte(argText(h)), &m) != nil {
			throwHost(hostRequestInvalid, "headers must map names to strings")
		}
		for k, v := range m {
			name := http.CanonicalHeaderKey(k)
			// 只差大小写的重名头在 map 遍历下取值不确定，直接拒绝。
			if _, dup := header[name]; dup || !validHeader(k, v) || slices.Contains(forbiddenHeaders, name) {
				throwHost(hostRequestInvalid, "header not allowed")
			}
			header.Set(name, v)
		}
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", httpx.UserAgent)
	}
	var body io.Reader
	if b := call.Argument(3); !goja.IsUndefined(b) {
		text := argText(b)
		if len(text) > l.RequestBytes {
			throwHost(hostRequestInvalid, "request body too large")
		}
		body = strings.NewReader(text)
	}
	if !s.rt.destinationAllowed(s.call.BaseURL, target) {
		throwHost(hostDestinationDenied, "destination not allowed")
	}
	if s.requests >= l.Requests {
		throwHost(hostRequestLimit, "request limit reached")
	}
	if s.pool.client == nil {
		throwHost(hostNetwork, "outbound client unavailable")
	}
	// 只在测试构建里生效：把声明过的域名改指本机模拟服务器（目的地检查之后、拨号之前）。正式构建原样返回。
	target = rewriteOutbound(s.rt.allowedHosts, target)
	req, err := http.NewRequestWithContext(s.ctx, method, target, body)
	if err != nil {
		throwHost(hostRequestInvalid, "invalid request")
	}
	req.Header = header
	s.requests++
	// fetch 返回时已恢复计时：之后的校验、构造返回对象、把错误转成 Error 都计入脚本预算。
	status, respHeader, data, err := s.fetch(req)
	if err != nil {
		throwHost(s.failure(err), "request failed")
	}
	if !utf8.Valid(data) {
		throwHost(hostBadEncoding, "response body is not UTF-8")
	}
	headers := s.vm.NewObject()
	for name, values := range respHeader {
		if len(values) > 0 {
			_ = headers.Set(strings.ToLower(name), values[0])
		}
	}
	out := s.vm.NewObject()
	_ = out.Set("status", status)
	_ = out.Set("headers", headers)
	_ = out.Set("body", string(data))
	return out
}

// fetch 只在等待网络的这一段（发出请求并读完响应体）暂停脚本预算并让出执行名额，见 awaitHost。
func (s *hostState) fetch(req *http.Request) (status int, header http.Header, body []byte, err error) {
	err = s.awaitHost(func() error {
		resp, err := s.pool.client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		status, header = resp.StatusCode, resp.Header
		body, err = io.ReadAll(resp.Body)
		return err
	})
	return status, header, body, err
}

// awaitHost 在等待外部资源（网络、数据库）期间暂停脚本预算并让出执行名额；等待仍计入总时限（s.ctx）。
// 回来时先取回名额再恢复计时；等名额期间本次操作结束（总时限、取消、halt）则不再走表，返回 ctx 的错误。
func (s *hostState) awaitHost(wait func() error) (err error) {
	s.budget.pause()
	s.releaseExecutor()
	defer func() {
		if s.acquireExecutor() {
			s.budget.resume()
		} else if err == nil {
			err = s.ctx.Err()
		}
	}()
	return wait()
}

// failure 把出站错误归到宿主错误码；错误原文可能带 URL，不交给脚本。
func (s *hostState) failure(err error) string {
	var blocked *httpx.ErrBlockedAddress
	var ne net.Error
	switch {
	case errors.Is(err, httpx.ErrResponseTooLarge):
		return hostResponseTooLarge
	case errors.As(err, &blocked):
		return hostDestinationDenied
	case s.ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return hostTimeout
	}
	return hostNetwork
}

// validHeader 要求名字是 HTTP token，值不含 CR、LF、NUL。
func validHeader(name, value string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`"(),/:;<=>?@[\]{}`, c) >= 0 {
			return false
		}
	}
	return !strings.ContainsAny(value, "\r\n\x00")
}

// sameOrigin 报告两个地址的协议、主机（不区分大小写）、端口（默认端口归一）是否都相同；
// 路径不参与比较。任一地址带用户名密码、无法解析或不是 http/https 时为 false。
func sameOrigin(baseURL, target string) bool {
	a, ok1 := originOf(baseURL)
	b, ok2 := originOf(target)
	return ok1 && ok2 && a == b
}

type originKey struct{ scheme, host, port string }

func originOf(raw string) (originKey, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return originKey{}, false
	}
	k := originKey{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname()), port: u.Port()}
	switch {
	case k.scheme == "http" && k.port == "":
		k.port = "80"
	case k.scheme == "https" && k.port == "":
		k.port = "443"
	case k.scheme != "http" && k.scheme != "https":
		return originKey{}, false
	}
	return k, true
}

// destinationAllowed：与渠道地址同源，或 https、443 端口、主机名在清单的固定域名里。
func (r *Runtime) destinationAllowed(baseURL, target string) bool {
	if sameOrigin(baseURL, target) {
		return true
	}
	k, ok := originOf(target)
	if !ok || k.scheme != "https" || k.port != "443" {
		return false
	}
	return slices.ContainsFunc(r.allowedHosts, func(h string) bool { return strings.EqualFold(h, k.host) })
}
