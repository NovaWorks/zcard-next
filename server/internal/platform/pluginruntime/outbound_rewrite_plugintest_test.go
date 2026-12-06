//go:build plugintest

package pluginruntime

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 测试构建：环境变量把声明过的域名改指到本机模拟服务器，路径与查询串保留；未声明的域名仍被拒绝。
func TestOutboundRewriteInTestBuild(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.RequestURI()
		body, _ := io.ReadAll(r.Body)
		w.Write([]byte("echo:" + string(body)))
	}))
	defer srv.Close()
	t.Setenv(OutboundRewriteEnv, "rewrite.invalid="+srv.URL)
	r := prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(){
	  var res=host.http.request({method:"POST",url:"https://rewrite.invalid/bot1/getMe?x=1",body:"hi"});
	  var denied=codeOf(function(){host.http.request({method:"GET",url:"https://other.invalid/"})});
	  return {body:[res.status,res.body,denied]};
	}};`, "s")
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"})
	if err != nil || string(reply.Body) != `[200,"echo:hi","HOST_DESTINATION_DENIED"]` || got != "POST /bot1/getMe?x=1" {
		t.Fatalf("%s %v %q", reply.Body, err, got)
	}
}
