//go:build !plugintest

package pluginruntime

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 正式构建：没有出站改写。即使设置了测试构建用的环境变量，请求仍发往原域名（这里解析失败），本机服务器收不到。
func TestNoOutboundRewriteInDefaultBuild(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	t.Setenv("ZCARD_PLUGINTEST_OUTBOUND", "rewrite.invalid="+srv.URL)
	if outboundTestOrigin() != "" || rewriteOutbound([]string{"rewrite.invalid"}, "https://rewrite.invalid/x") != "https://rewrite.invalid/x" {
		t.Fatal("正式构建里存在出站改写")
	}
	r := prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(){
	  return {body:codeOf(function(){host.http.request({method:"GET",url:"https://rewrite.invalid/bot1/getMe"})})};
	}};`, "s")
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"})
	if err != nil || string(reply.Body) != `"HOST_NETWORK"` || hits.Load() != 0 {
		t.Fatalf("%s %v hits=%d", reply.Body, err, hits.Load())
	}
	// 直接请求本机地址同样被私网拦截。
	r = prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(u){
	  return {body:codeOf(function(){host.http.request({method:"GET",url:"`+srv.URL+`/"})})};
	}};`, "s")
	if reply, err = r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"}); err != nil || string(reply.Body) != `"HOST_DESTINATION_DENIED"` || hits.Load() != 0 {
		t.Fatalf("%s %v hits=%d", reply.Body, err, hits.Load())
	}
}
