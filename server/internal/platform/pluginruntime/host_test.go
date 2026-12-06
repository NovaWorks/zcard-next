package pluginruntime

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/httpx"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// pingScript 把被测逻辑放进 ping，其余操作沿用 okDriver。
func pingScript(body string) string {
	return strings.Replace(okDriver, `ping:function(c,i){return {balanceCents:-1}}`, `ping:function(c,i){`+body+`}`, 1)
}

// withUpstream 起一个模拟上游，用放行它的 DriverLimits 建 Engine，并准备 ping 为给定脚本的驱动。
func withUpstream(t *testing.T, handler http.HandlerFunc, ping string) (r *Runtime, base string) {
	return withUpstreamLimits(t, fastLimits(), handler, ping)
}

func withUpstreamLimits(t *testing.T, l DriverLimits, handler http.HandlerFunc, ping string) (*Runtime, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	l.TestOrigin = srv.URL
	return mustPrepareWith(t, NewEngineWithLimits(l), pingScript(ping)), srv.URL
}

// callAt 构造一次 ping 调用；kase 经 Input 交给脚本分支（不进入缓存命名空间）。
func callAt(base, kase string) pc.Call {
	conn, _ := json.Marshal(pc.SupplyConnection{BaseURL: base, Credentials: map[string]string{}})
	in, _ := json.Marshal(map[string]string{"case": kase})
	return pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpPing, BaseURL: base, Context: conn, Input: in}
}

// site 调用并取回脚本经 siteName 带回的值。
func site(t *testing.T, r *Runtime, call pc.Call) (string, pc.Reply) {
	t.Helper()
	reply, err := r.Invoke(ctx, call)
	if err != nil || reply.Error != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	var out struct {
		SiteName string `json:"siteName"`
	}
	if err = json.Unmarshal(reply.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out.SiteName, reply
}

// codeOf 是脚本里的辅助：执行 f，返回 "ok" 或捕获到的 hostCode。
const codeOf = `function codeOf(f){try{f();return "ok"}catch(e){return String(e.hostCode)}}`

func TestHTTPSameOriginIsAllowed(t *testing.T) {
	var ua atomic.Value
	r, base := withUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		ua.Store(req.UserAgent())
		w.Header().Set("X-Trace", "a")
		w.Header().Add("X-Trace", "b")
		w.Write([]byte(`{"ok":true}`))
	}, `var r=host.http.request({method:"GET",url:c.baseUrl+"/api/ping"});
	if(i.case==="headers"){return {balanceCents:-1,siteName:r.headers["x-trace"]+":"+typeof r.headers["X-Trace"]}}
	return {balanceCents:-1,siteName:r.status+":"+r.body}`)
	got, reply := site(t, r, callAt(base, ""))
	if got != `200:{"ok":true}` || reply.RequestsSent != 1 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}
	if ua.Load() != httpx.UserAgent {
		t.Fatalf("缺省 User-Agent 不对: %v", ua.Load())
	}
	// 响应头名字转小写，只保留第一个值。
	if got, _ = site(t, r, callAt(base, "headers")); got != "a:undefined" {
		t.Fatal(got)
	}
}

// Review Focus 1：路径前缀、默认端口、主机名大小写都不影响同源判断。
func TestOriginComparison(t *testing.T) {
	for _, tc := range []struct {
		base, url string
		want      bool
	}{
		{"https://Up.Example.com:443/shop/", "https://up.example.com/shop/api/orders", true},
		{"https://up.example.com/shop", "https://up.example.com/other", true},
		{"http://up.example.com", "http://up.example.com:80/x", true},
		{"https://up.example.com", "http://up.example.com/x", false},
		{"https://up.example.com", "https://up.example.com:8443/x", false},
		{"https://up.example.com", "https://up.example.com.evil.test/x", false},
		{"https://up.example.com", "https://user:pw@up.example.com/x", false},
		{"https://user:pw@up.example.com", "https://up.example.com/x", false},
		{"", "https://up.example.com/x", false},
		{"https://up.example.com", "https://up.example.com:0443/x", false},
	} {
		if got := sameOrigin(tc.base, tc.url); got != tc.want {
			t.Errorf("%s vs %s = %v", tc.base, tc.url, got)
		}
	}
}

// 验收 7。
func TestDestinationPolicy(t *testing.T) {
	// 1) 非渠道地址被拒绝，且不计入已发出请求数。
	r, base := withUpstream(t, func(w http.ResponseWriter, _ *http.Request) {}, codeOf+`
	return {balanceCents:-1,siteName:codeOf(function(){host.http.request({method:"GET",url:"https://other.example.com/"})})}`)
	if got, reply := site(t, r, callAt(base, "")); got != "HOST_DESTINATION_DENIED" || reply.RequestsSent != 0 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}

	// 2) 清单固定域名：只放行 https + 443。
	fixed := &Runtime{allowedHosts: []string{"api.example.com"}}
	for target, want := range map[string]bool{
		"https://api.example.com/x":         true,
		"https://API.example.com:443/x":     true,
		"http://api.example.com/x":          false,
		"https://api.example.com:8443/x":    false,
		"https://u:p@api.example.com/x":     false,
		"https://api.example.com.evil.io/x": false,
	} {
		if got := fixed.destinationAllowed("https://up.example.com", target); got != want {
			t.Errorf("%s = %v", target, got)
		}
	}

	// 3) 重定向不跟随，3xx 原样交给脚本。
	var hits atomic.Int32
	r, base = withUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		http.Redirect(w, req, "http://127.0.0.1:1/", http.StatusFound)
	}, `var r=host.http.request({method:"GET",url:c.baseUrl+"/go"});return {balanceCents:-1,siteName:String(r.status)+":"+r.headers.location}`)
	if got, reply := site(t, r, callAt(base, "")); got != "302:http://127.0.0.1:1/" || reply.RequestsSent != 1 || hits.Load() != 1 {
		t.Fatalf("%q %d hits=%d", got, reply.RequestsSent, hits.Load())
	}

	// 4) 渠道地址本身是内网地址、未设 TestOrigin：拨号前被拦截，上游收不到请求。
	hits.Store(0)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	r = mustPrepareWith(t, NewEngineWithLimits(fastLimits()), pingScript(codeOf+`
	return {balanceCents:-1,siteName:codeOf(function(){host.http.request({method:"GET",url:c.baseUrl+"/x"})})}`))
	if got, _ := site(t, r, callAt(srv.URL, "")); (got != "HOST_NETWORK" && got != "HOST_DESTINATION_DENIED") || hits.Load() != 0 {
		t.Fatalf("%q hits=%d", got, hits.Load())
	}

	// 5) 下单钩子的 VM 里没有 host。
	hook, err := NewEngineWithLimits(fastLimits()).Prepare(ctx, "hook-no-host", `function evaluate(input){return {allow:typeof host==="undefined",reason:"OK"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := hook.Evaluate(ctx, input(t)); err != nil || !d.Allow {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestRequestAndResponseLimits(t *testing.T) {
	big := strings.Repeat("x", 2<<20+1)
	r, base := withUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/big":
			w.Write([]byte(big))
		case "/chunked": // 分块发送，没有 Content-Length
			for i := 0; i < 3; i++ {
				w.Write([]byte(big[:1<<20]))
				w.(http.Flusher).Flush()
			}
		case "/binary":
			w.Write([]byte{0xff, 0xfe, 0x00})
		}
	}, codeOf+`
	function get(path){return function(){host.http.request({method:"GET",url:c.baseUrl+path})}}
	switch(i.case){
	case "big": return {balanceCents:-1,siteName:[codeOf(get("/big")),codeOf(get("/chunked")),codeOf(get("/binary"))].join(",")};
	case "count":
	  for(var n=0;n<64;n++){host.http.request({method:"GET",url:c.baseUrl+"/ok"})}
	  return {balanceCents:-1,siteName:codeOf(get("/ok"))};
	case "body":
	  return {balanceCents:-1,siteName:codeOf(function(){host.http.request({method:"POST",url:c.baseUrl+"/ok",body:"x".repeat(1048577)})})};
	case "invalid":
	  var bad=[
	    {method:"GET",url:c.baseUrl+"/ok",headers:{Host:"evil.test"}},
	    {method:"GET",url:c.baseUrl+"/ok",headers:{"content-length":"1"}},
	    {method:"GET",url:c.baseUrl+"/ok",headers:{"X-A":"s3cr3t\r\nX-B: 1"}},
	    {method:"TRACE",url:c.baseUrl+"/ok"},
	    {method:"GET",url:c.baseUrl+"/ok#frag"},
	    {method:"GET",url:c.baseUrl+"/ok",headers:{"X-A":1}},
	  ];
	  var codes=[];
	  for(var k=0;k<bad.length;k++){codes.push(codeOf((function(req){return function(){host.http.request(req)}})(bad[k])))}
	  try{host.http.request(bad[2])}catch(e){if(String(e.message).indexOf("s3cr3t")>=0)codes.push("LEAK")}
	  return {balanceCents:-1,siteName:codes.join(",")};
	}`)
	if got, reply := site(t, r, callAt(base, "big")); got != "HOST_RESPONSE_TOO_LARGE,HOST_RESPONSE_TOO_LARGE,HOST_BAD_ENCODING" || reply.RequestsSent != 3 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}
	if got, reply := site(t, r, callAt(base, "count")); got != "HOST_REQUEST_LIMIT" || reply.RequestsSent != 64 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}
	if got, reply := site(t, r, callAt(base, "body")); got != "HOST_REQUEST_INVALID" || reply.RequestsSent != 0 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}
	want := strings.TrimSuffix(strings.Repeat("HOST_REQUEST_INVALID,", 6), ",")
	if got, reply := site(t, r, callAt(base, "invalid")); got != want || reply.RequestsSent != 0 {
		t.Fatalf("%q %d", got, reply.RequestsSent)
	}
}

// 设计文档 §7：等待上游的时间不计入脚本预算；前后的计算时间累计。
func TestWaitingOnUpstreamIsNotScriptTime(t *testing.T) {
	l := fastLimits()
	l.Script = 100 * time.Millisecond
	r, base := withUpstreamLimits(t, l, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.Write([]byte("ok"))
	}, `function spin(ms){var t=Date.now();while(Date.now()-t<ms){}}
	if(i.case==="spin")spin(70);
	host.http.request({method:"GET",url:c.baseUrl+"/slow"});
	if(i.case==="spin")spin(70);
	return {balanceCents:-1}`)
	if reply, err := r.Invoke(ctx, callAt(base, "plain")); err != nil || reply.RequestsSent != 1 {
		t.Fatalf("%+v %v", reply, err)
	}
	if _, err := r.Invoke(ctx, callAt(base, "spin")); detail(err) != "script budget exceeded" {
		t.Fatal(err)
	}
}

// 运行期的取消必须到达在途请求：总时限到期、调用方取消、看门狗触发都立即结束等待。
func TestCancellationReachesInflightRequest(t *testing.T) {
	slow := func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-req.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}
	const wait = `host.http.request({method:"GET",url:c.baseUrl+"/slow"});return {balanceCents:-1}`

	// 总时限到期。
	l := fastLimits()
	l.Total = 300 * time.Millisecond
	r, base := withUpstreamLimits(t, l, slow, wait)
	start := time.Now()
	reply, err := r.Invoke(ctx, callAt(base, ""))
	if detail(err) != "operation timeout" || reply.RequestsSent != 1 || time.Since(start) > time.Second {
		t.Fatalf("%+v %v %v", reply, err, time.Since(start))
	}

	// 调用方取消。
	r, base = withUpstream(t, slow, wait)
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start = time.Now()
	reply, err = r.Invoke(cctx, callAt(base, ""))
	if detail(err) != "operation timeout" || reply.RequestsSent != 1 || time.Since(start) > time.Second {
		t.Fatalf("%+v %v %v", reply, err, time.Since(start))
	}

	// 看门狗在等待上游期间触发。
	var heap atomic.Uint64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		heap.Store(1 << 40)
		slow(w, req)
	}))
	defer srv.Close()
	l = fastLimits()
	l.TestOrigin = srv.URL
	e := NewEngineWithLimits(l)
	e.watchdog = newHeapWatchdog(l.HeapGrowth, heap.Load)
	r = mustPrepareWith(t, e, pingScript(wait))
	start = time.Now()
	reply, err = r.Invoke(ctx, callAt(srv.URL, ""))
	if detail(err) != "heap watchdog" || reply.RequestsSent != 1 || time.Since(start) > time.Second {
		t.Fatalf("%+v %v %v", reply, err, time.Since(start))
	}
}

func TestCryptoVectors(t *testing.T) {
	vectors := map[string]string{
		`host.crypto.hash("md5","abc")`:                                                  "900150983cd24fb0d6963f7d28e17f72",
		`host.crypto.hash("sha1","abc")`:                                                 "a9993e364706816aba3e25717850c26c9cd0d89d",
		`host.crypto.hash("sha256","abc")`:                                               "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		`host.crypto.hash("sha256","616263","hex")`:                                      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		`host.crypto.hmac("sha256","key","The quick brown fox jumps over the lazy dog")`: "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8",
		`host.encoding.convert("hello","utf8","base64")`:                                 "aGVsbG8=",
		`String(host.crypto.equal("a","a"))+String(host.crypto.equal("a","b"))`:          "truefalse",
		`String(host.crypto.randomHex(16).length)`:                                       "32",
	}
	exprs := make([]string, 0, len(vectors))
	for expr := range vectors {
		exprs = append(exprs, expr)
	}
	sort.Strings(exprs)
	var js strings.Builder
	js.WriteString(codeOf + `var k=c.credentials,out={};`)
	for n, expr := range exprs {
		fmt.Fprintf(&js, "out.v%d=%s;", n, expr)
	}
	js.WriteString(`
	out.sha512=host.crypto.hash("sha512","abc");
	out.cbc=host.crypto.aes("encrypt","cbc",k.key,k.iv,k.data);
	out.cbcBack=host.crypto.aes("decrypt","cbc",k.key,k.iv,out.cbc);
	out.gcm=host.crypto.aes("encrypt","gcm",k.key,k.nonce,k.data,k.aad);
	out.gcmBack=host.crypto.aes("decrypt","gcm",k.key,k.nonce,out.gcm,k.aad);
	var h=host.encoding.convert(out.gcm,"base64","hex");
	var flipped=host.encoding.convert((h[0]==="0"?"1":"0")+h.slice(1),"hex","base64");
	out.tamper=codeOf(function(){host.crypto.aes("decrypt","gcm",k.key,k.nonce,flipped,k.aad)});
	out.sig=host.crypto.rsaSign("sha256",k.priv,"hello");
	out.verify=String(host.crypto.rsaVerify("sha256",k.pub,"hello",out.sig));
	out.verifyBad=String(host.crypto.rsaVerify("sha256",k.pub,"hellO",out.sig));
	out.badHex=codeOf(function(){host.encoding.convert("zz","hex","utf8")});
	out.badRandom=codeOf(function(){host.crypto.randomHex(65)});
	return {balanceCents:-1,siteName:JSON.stringify(out)}`)

	key, iv, nonce := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, 16), bytes.Repeat([]byte{5}, 12)
	data, aad := []byte("card secret payload"), []byte("order-1")
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	b64 := base64.StdEncoding.EncodeToString
	conn, _ := json.Marshal(pc.SupplyConnection{BaseURL: "https://up.example.com", Credentials: map[string]string{
		"key": b64(key), "iv": b64(iv), "nonce": b64(nonce), "data": b64(data), "aad": b64(aad),
		"priv": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})),
		"pub":  string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})),
	}})
	l := fastLimits()
	l.Script = time.Second
	r := mustPrepareWith(t, NewEngineWithLimits(l), pingScript(js.String()))
	raw, _ := site(t, r, pc.Call{Capability: pc.CapabilitySupplyAdapter, Operation: pc.OpPing, Context: conn})
	var out map[string]string
	if err = json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	for n, expr := range exprs {
		if got := out[fmt.Sprintf("v%d", n)]; got != vectors[expr] {
			t.Errorf("%s = %q", expr, got)
		}
	}

	sum := sha512.Sum512([]byte("abc"))
	block, _ := aes.NewCipher(key)
	padded := append(append([]byte{}, data...), bytes.Repeat([]byte{byte(16 - len(data)%16)}, 16-len(data)%16)...)
	cbc := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(cbc, padded)
	gcm, _ := cipher.NewGCM(block)
	digest := sha256.Sum256([]byte("hello"))
	for name, want := range map[string]string{
		"sha512": hex.EncodeToString(sum[:]), "cbc": b64(cbc), "cbcBack": b64(data),
		"gcm": b64(gcm.Seal(nil, nonce, data, aad)), "gcmBack": b64(data), "tamper": "HOST_REQUEST_INVALID",
		"verify": "true", "verifyBad": "false", "badHex": "HOST_BAD_ENCODING", "badRandom": "HOST_REQUEST_INVALID",
	} {
		if out[name] != want {
			t.Errorf("%s = %q, want %q", name, out[name], want)
		}
	}
	sig, err := base64.StdEncoding.DecodeString(out["sig"])
	if err != nil || rsa.VerifyPKCS1v15(&priv.PublicKey, crypto.SHA256, digest[:], sig) != nil {
		t.Fatalf("rsaSign 的签名验证不过: %v", err)
	}
}

// 验收 8。
func TestBigIntegerJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"id":9007199254740993,"n":9007199254740991,"s":"9007199254740993","f":1.5e30,"neg":-9007199254740993}`: `{"id":"9007199254740993","n":9007199254740991,"s":"9007199254740993","f":1.5e30,"neg":"-9007199254740993"}`,
		`[12345678901234567890, "a\"9007199254740993", 0]`:                                                       `["12345678901234567890", "a\"9007199254740993", 0]`,
		`[9007199254740992,1.0,-0,"\\",12345678901234567.5]`:                                                     `["9007199254740992",1.0,-0,"\\",12345678901234567.5]`,
	} {
		if got := quoteBigIntegers(in); got != want {
			t.Errorf("%s → %s", in, got)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"order_id":9007199254740993}`))
	}))
	defer srv.Close()
	l := fastLimits()
	l.TestOrigin = srv.URL
	script := strings.Replace(okDriver, `createOrder:function(c,i){return {upstreamOrderId:"A",status:"pending",amountCents:1}}`,
		`createOrder:function(c,i){var o=host.json.parse(host.http.request({method:"POST",url:c.baseUrl+"/order"}).body);
		return {upstreamOrderId:o.order_id,status:"pending",amountCents:1}}`, 1)
	r := mustPrepareWith(t, NewEngineWithLimits(l), script)
	call := callAt(srv.URL, "")
	call.Operation = pc.OpCreateOrder
	call.Input = json.RawMessage(`{"productId":"1","quantity":1,"orderNo":"N1"}`)
	reply, err := r.Invoke(ctx, call)
	if err != nil || reply.Error != nil {
		t.Fatalf("%+v %v", reply, err)
	}
	var order pc.SupplyOrder
	if err = pc.DecodeSupplyOutput(pc.OpCreateOrder, reply.Output, &order); err != nil || order.UpstreamOrderID != "9007199254740993" {
		t.Fatalf("%+v %v", order, err)
	}
}

func TestCacheScopeAndLimits(t *testing.T) {
	e := NewEngineWithLimits(fastLimits())
	now := time.Unix(1_700_000_000, 0)
	e.cache.now = func() time.Time { return now }
	r := mustPrepareWith(t, e, pingScript(codeOf+`
	var ok=function(v){return {balanceCents:-1,siteName:v}};
	switch(i.case){
	case "set": host.cache.set("token","t1",60); return ok("set");
	case "get": return ok(String(host.cache.get("token")));
	case "delete": host.cache.delete("token"); return ok("deleted");
	case "limits":
	  return ok([
	    codeOf(function(){host.cache.set("a","v",0)}),
	    codeOf(function(){host.cache.set("a","v",3601)}),
	    codeOf(function(){host.cache.set("a","x".repeat(4097),60)}),
	    codeOf(function(){host.cache.set("","v",60)}),
	    codeOf(function(){host.cache.set("k".repeat(65),"v",60)}),
	  ].join(","));
	case "keys":
	  for(var n=1;n<=32;n++){host.cache.set("k"+n,"v",60)}
	  host.cache.set("k1","again",60); // 覆盖已有键不受个数限制
	  return ok(codeOf(function(){host.cache.set("k33","v",60)}));
	}`))
	callWith := func(cred, kase string) pc.Call {
		call := callAt("https://up.example.com", kase)
		call.Context = json.RawMessage(`{"baseUrl":"https://up.example.com","credentials":{"api_key":"` + cred + `"}}`)
		return call
	}
	if got, _ := site(t, r, callWith("A", "set")); got != "set" {
		t.Fatal(got)
	}
	if got, _ := site(t, r, callWith("A", "get")); got != "t1" {
		t.Fatalf("同一连接没读到缓存: %q", got)
	}
	if got, _ := site(t, r, callWith("B", "get")); got != "null" {
		t.Fatalf("换了凭据仍读到缓存: %q", got)
	}
	// 另一个插件（不同的插件 ID）看不到同一连接的缓存。
	other := mustPrepareWith(t, e, pingScript(`return {balanceCents:-1,siteName:String(host.cache.get("token"))}`))
	other.id = "another-plugin"
	if got, _ := site(t, other, callWith("A", "get")); got != "null" {
		t.Fatalf("跨插件读到缓存: %q", got)
	}
	now = now.Add(61 * time.Second)
	if got, _ := site(t, r, callWith("A", "get")); got != "null" {
		t.Fatalf("过期后仍读到缓存: %q", got)
	}
	site(t, r, callWith("A", "set"))
	site(t, r, callWith("A", "delete"))
	if got, _ := site(t, r, callWith("A", "get")); got != "null" {
		t.Fatalf("删除后仍读到缓存: %q", got)
	}
	if got, _ := site(t, r, callWith("A", "limits")); got != strings.TrimSuffix(strings.Repeat("HOST_REQUEST_INVALID,", 5), ",") {
		t.Fatal(got)
	}
	if got, _ := site(t, r, callWith("C", "keys")); got != "HOST_REQUEST_LIMIT" {
		t.Fatal(got)
	}
}

func TestCacheEvictsLeastRecentlyUsedNamespace(t *testing.T) {
	c := newHostCache()
	for n := 0; n < cacheSpaces; n++ {
		c.set(fmt.Sprint(n), "k", "v", time.Minute)
	}
	if _, ok := c.get("0", "k"); !ok { // 读一次，"0" 变成最近使用
		t.Fatal("缓存丢了")
	}
	c.set("new", "k", "v", time.Minute)
	if _, ok := c.get("0", "k"); !ok {
		t.Fatal("最近使用的命名空间被淘汰了")
	}
	if _, ok := c.get("1", "k"); ok {
		t.Fatal("最久未使用的命名空间没有被淘汰")
	}
	if len(c.spaces) != cacheSpaces {
		t.Fatalf("命名空间个数 %d", len(c.spaces))
	}
}

// syncBuffer 让 slog 的输出可以在测试里安全读取。
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestLogRedactionAndCaps(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	r := mustPrepare(t, pingScript(`
	if(i.case==="bytes"){host.log.warn("a".repeat(3000));host.log.warn("b".repeat(3000));host.log.warn("tail");return {balanceCents:-1}}
	host.log.info("token=s3cr3t-value");
	host.log.info("overlap=abcdef short=abc");
	for(var n=0;n<25;n++){host.log.info("n"+n)}
	return {balanceCents:-1}`))
	call := callAt("https://up.example.com", "entries")
	call.Secrets = []string{"s3cr3t-value", "abcd", "abcdef", "abc"}
	if _, err := r.Invoke(ctx, call); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"token=***", "overlap=***", "short=abc", "n17", "digest=", "capability=supply.adapter.v1", "operation=ping"} {
		if !strings.Contains(out, want) {
			t.Errorf("日志缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "s3cr3t-value") || strings.Contains(out, "ef ") {
		t.Fatalf("日志泄露了凭据:\n%s", out)
	}
	// 第 21 条（n18）起丢弃。
	if strings.Contains(out, "n18") || strings.Count(out, "\n") != 20 {
		t.Fatalf("日志条数上限没生效:\n%s", out)
	}

	buf.mu.Lock()
	buf.b.Reset()
	buf.mu.Unlock()
	if _, err := r.Invoke(ctx, callAt("https://up.example.com", "bytes")); err != nil {
		t.Fatal(err)
	}
	// 合计 4 KiB：第二条 3000 字节放不下被丢弃，之后的短消息仍可写入。
	if out = buf.String(); !strings.Contains(out, "aaa") || strings.Contains(out, "bbb") || !strings.Contains(out, "tail") {
		t.Fatalf("日志字节上限没生效:\n%s", out)
	}
}

// M10：驱动日志带上清单里的插件 ID，排障时能对上是哪个插件。
func TestDriverLogCarriesPluginID(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	r := mustPrepare(t, pingScript(`host.log.info("hello");return {balanceCents:-1}`))
	if _, err := r.Invoke(ctx, callAt("https://up.example.com", "")); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "plugin_id=dujiao-driver") || !strings.Contains(out, "message=hello") {
		t.Fatalf("驱动日志缺少插件 ID:\n%s", out)
	}
}

// I2：驱动调用被中断（预算、看门狗、超时、脚本异常等）时运行时打一条 Warn，带插件 ID、操作与宿主固定的原因，不带凭据。
func TestDriverInterruptionIsLogged(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	r := mustPrepareWith(t, NewEngineWithLimits(budgetLimits()), pingScript(`while(true){}`))
	call := callAt("https://up.example.com", "")
	call.Secrets = []string{"s3cr3t-value"}
	if _, err := r.Invoke(ctx, call); detail(err) != "script budget exceeded" {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"level=WARN", "plugin driver call failed", "plugin_id=dujiao-driver", "operation=ping", `reason="script budget exceeded"`, "requests_sent=0"} {
		if !strings.Contains(out, want) {
			t.Errorf("中断日志缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "s3cr3t-value") {
		t.Fatalf("日志泄露了凭据:\n%s", out)
	}
}

// 计算型宿主函数的耗时照常计入脚本预算：循环调用不能把 CPU 烧到总时限。
func TestHostComputationCountsAgainstBudget(t *testing.T) {
	l := fastLimits()
	l.Script = 100 * time.Millisecond
	l.Total = 3 * time.Second
	r := mustPrepareWith(t, NewEngineWithLimits(l), pingScript(`var s="x".repeat(1<<20);while(true){host.crypto.hash("sha256",s)}`))
	start := time.Now()
	_, err := r.Invoke(ctx, pingCall)
	if d := time.Since(start); detail(err) != "script budget exceeded" || d > time.Second {
		t.Fatalf("%v %v", err, d)
	}
}

// 绊线：goja 的 JSON.parse 经 encoding/json.Decoder 解析，依赖标准库扫描器自带的嵌套上限（10000 层），
// 极深的嵌套只会得到可捕获的 SyntaxError，不会打爆栈。将来依赖升级后若解析方式变了，这条用例会先失败。
func TestDeepJSONFromUpstreamIsCatchable(t *testing.T) {
	l := fastLimits()
	l.Script = time.Second
	deep := strings.Repeat("[", 1<<20)
	r, base := withUpstreamLimits(t, l, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(deep)) }, `
	var b=host.http.request({method:"GET",url:c.baseUrl+"/deep"}).body;
	var got=[];
	try{JSON.parse(b);got.push("parsed")}catch(e){got.push(e instanceof SyntaxError?"SyntaxError":"other")}
	try{host.json.parse(b);got.push("parsed")}catch(e){got.push(String(e.hostCode))}
	return {balanceCents:-1,siteName:got.join(",")}`)
	start := time.Now()
	got, _ := site(t, r, callAt(base, ""))
	if d := time.Since(start); got != "SyntaxError,HOST_BAD_ENCODING" || d > time.Second {
		t.Fatalf("%q %v", got, d)
	}
}
