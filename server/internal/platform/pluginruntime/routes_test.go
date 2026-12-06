package pluginruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

const testBotToken = "123456:bot-token-secret"

// routeManifest 构造一个声明了给定接口与一个敏感设置项 botToken 的第三代清单（准备阶段不做契约校验）。
func routeManifest(ids ...string) pc.Manifest {
	m := pc.Manifest{
		ID: "route-demo", SchemaVersion: pc.SchemaVersionV3, HostAPIVersion: pc.HostAPIVersionV3,
		RequiredCapabilities: []string{pc.CapabilityHTTPRoute},
		Scopes:               []string{pc.ScopeNetOutbound, pc.ScopeNetHostPrefix + "rewrite.invalid"},
		Settings: []pc.SettingField{
			{Key: "botToken", Type: pc.SettingSecret, Label: "Token"},
			{Key: "chatId", Type: pc.SettingText, Label: "群 ID"},
		},
	}
	for _, id := range ids {
		m.Routes = append(m.Routes, pc.Route{ID: id, Audience: pc.AudienceStorefront})
	}
	return m
}

func routeLimitsForTest() RouteLimits {
	l := DefaultRouteLimits()
	l.Script = 5 * time.Second
	l.Total = 5 * time.Second
	return l
}

func prepareRoutes(t *testing.T, e *Engine, script string, ids ...string) *Runtime {
	t.Helper()
	sum := sha256.Sum256([]byte(script))
	r, err := e.PrepareManifest(ctx, hex.EncodeToString(sum[:]), script, routeManifest(ids...))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func routeEngine() *Engine { return NewEngineWith(fastLimits(), routeLimitsForTest()) }

// memStore 是测试用的记录存储；delay 模拟数据库等待。
type memStore struct {
	mu      sync.Mutex
	delay   time.Duration
	calls   atomic.Int64
	bound   []string // 每次调用收到的 "pluginID/subsiteID"
	records map[string]Record
	counter map[string]int64
	fail    error
}

func newMemStore() *memStore {
	return &memStore{records: map[string]Record{}, counter: map[string]int64{}}
}

func (m *memStore) enter(ctx context.Context, pluginID string, subsiteID uint64) error {
	m.calls.Add(1)
	m.mu.Lock()
	m.bound = append(m.bound, fmt.Sprintf("%s/%d", pluginID, subsiteID))
	m.mu.Unlock()
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return m.fail
}

func (m *memStore) Get(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (Record, bool, error) {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return Record{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.records[collection+"/"+key]
	return r, ok, nil
}

func (m *memStore) Put(ctx context.Context, pluginID string, subsiteID uint64, r Record) error {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r.CreatedAt, r.UpdatedAt = time.UnixMilli(1000).UTC(), time.UnixMilli(2000).UTC()
	m.records[r.Collection+"/"+r.Key] = r
	return nil
}

func (m *memStore) Delete(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (bool, error) {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.records[collection+"/"+key]
	delete(m.records, collection+"/"+key)
	return ok, nil
}

func (m *memStore) List(ctx context.Context, pluginID string, subsiteID uint64, collection, ref string, afterSeq int64, limit int) ([]Record, error) {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Record
	for _, r := range m.records {
		if r.Collection == collection && r.Ref == ref && r.Seq > afterSeq {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) Count(ctx context.Context, pluginID string, subsiteID uint64, collection string) (int64, error) {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, r := range m.records {
		if r.Collection == collection {
			n++
		}
	}
	return n, nil
}

func (m *memStore) Incr(ctx context.Context, pluginID string, subsiteID uint64, counter string) (int64, error) {
	if err := m.enter(ctx, pluginID, subsiteID); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counter[counter]++
	return m.counter[counter], nil
}

func configJSON(token string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"botToken": token, "chatId": "-100"})
	return raw
}

// 正常路径：入参（方法、头、查询、请求体、调用方、分站）原样交给 routes[id]，出参按规则取回。
func TestInvokeRouteHappyPath(t *testing.T) {
	r := prepareRoutes(t, routeEngine(), `var routes={status:function(req){
	  return {status:201, headers:{"cache-control":"no-store","x-plugin-demo":"1"},
	    body:{method:req.method, ua:req.headers["user-agent"], page:req.query.page, n:req.body.n,
	          kind:req.caller.kind, visitor:req.caller.visitorId, member:req.caller.member, admin:req.caller.admin, subsite:req.subsiteId,
	          chat:host.config.get("chatId"), missing:host.config.get("nope")}};
	}};`, "status")
	reply, err := r.InvokeRoute(ctx, "status", RouteRequest{
		Method: "POST", Headers: map[string]string{"user-agent": "UA"}, Query: map[string]string{"page": "2"},
		Body:     json.RawMessage(`{"n":7}`),
		Caller:   Caller{Kind: CallerMember, VisitorID: "v-1", Member: &Member{ID: 9, Nickname: "小明"}},
		Services: HostServices{SubsiteID: 0, Config: configJSON(testBotToken)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"method":"POST","ua":"UA","page":"2","n":7,"kind":"member","visitor":"v-1","member":{"id":9,"nickname":"小明"},"admin":null,"subsite":0,"chat":"-100","missing":null}`
	if reply.Status != 201 || string(reply.Body) != want || reply.Headers["cache-control"] != "no-store" || reply.Headers["x-plugin-demo"] != "1" || len(reply.Headers) != 2 {
		t.Fatalf("%d %s %v", reply.Status, reply.Body, reply.Headers)
	}
	// 未写 status 时为 200，未写 body 时为 null。
	r = prepareRoutes(t, routeEngine(), `var routes={status:function(req){return {}}};`, "status")
	if reply, err = r.InvokeRoute(ctx, "status", RouteRequest{Method: "GET"}); err != nil || reply.Status != 200 || string(reply.Body) != "null" {
		t.Fatalf("%+v %v", reply, err)
	}
}

// 未声明的接口一律拒绝；清单声明了而脚本没有的接口在准备阶段拒绝；驱动入口调不到接口。
func TestUndeclaredRouteRejected(t *testing.T) {
	r := prepareRoutes(t, routeEngine(), `var routes={status:function(){return {}}, hidden:function(){return {}}};`, "status")
	if _, err := r.InvokeRoute(ctx, "hidden", RouteRequest{Method: "GET"}); detail(err) != "unknown route" {
		t.Fatal(err)
	}
	if _, err := r.Invoke(ctx, pc.Call{Capability: pc.CapabilityHTTPRoute, Operation: "status"}); err == nil {
		t.Fatal("驱动入口调到了插件接口")
	}
	if _, err := routeEngine().PrepareManifest(ctx, "missing-route", `var routes={status:function(){return {}}};`, routeManifest("status", "other")); err == nil {
		t.Fatal("缺少已声明的接口却准备成功")
	}
	// 驱动插件没有接口。
	d := mustPrepare(t, okDriver)
	if _, err := d.InvokeRoute(ctx, "status", RouteRequest{Method: "GET"}); detail(err) != "unknown route" {
		t.Fatal(err)
	}
}

// 出参不合规（状态码越界或为 401/407、响应头不在白名单、响应过大、不是对象）一律按失败处理。
func TestRouteReplyValidation(t *testing.T) {
	cases := map[string]string{
		"status": `return {status:700}`,
		"float":  `return {status:200.5}`,
		"401":    `return {status:401}`, // 宿主登录态信号，插件不得返回（R24）
		"407":    `return {status:407}`,
		"header": `return {headers:{"set-cookie":"a=b"}}`,
		"upper":  `return {headers:{"X-Demo":"1"}}`,
		"crlf":   `return {headers:{"x-plugin-demo":"a\r\nb"}}`,
		"big":    `return {body:"a".repeat(300*1024)}`,
		"null":   `return null`,
		"throw":  `throw new Error("boom")`,
	}
	for name, body := range cases {
		r := prepareRoutes(t, routeEngine(), `var routes={status:function(req){`+body+`}};`, "status")
		if _, err := r.InvokeRoute(ctx, "status", RouteRequest{Method: "GET"}); err == nil {
			t.Errorf("%s: 不合规的出参被接受", name)
		}
	}
}

// 验收：接口有独立的工作名额、队列和执行名额；接口满载时驱动调用照常拿到执行名额。
func TestRoutePoolIsSeparateFromDrivers(t *testing.T) {
	dl := fastLimits()
	dl.Executors = 1
	rl := routeLimitsForTest()
	rl.Workers, rl.Queue, rl.Executors = 2, 2, 1
	rl.Script = 600 * time.Millisecond
	e := NewEngineWith(dl, rl)
	routes := prepareRoutes(t, e, `var routes={spin:function(){while(true){}}};`, "spin")
	driver := mustPrepareWith(t, e, okDriver)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ { // 2 个在跑（其中 1 个持有执行名额），2 个排队
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = routes.InvokeRoute(ctx, "spin", RouteRequest{Method: "GET"}) }()
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(e.route.queue) != 4 || len(e.route.executors) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("等待接口名额占满超时")
		}
		time.Sleep(time.Millisecond)
	}
	// 接口队列已满：立即拒绝。
	start := time.Now()
	if _, err := routes.InvokeRoute(ctx, "spin", RouteRequest{Method: "GET"}); detail(err) != "route queue full" || time.Since(start) > 50*time.Millisecond {
		t.Fatal(err, time.Since(start))
	}
	// 驱动照常拿到名额并很快返回。
	for i := 0; i < 5; i++ {
		start = time.Now()
		if _, err := driver.Invoke(ctx, pingCall); err != nil || time.Since(start) > 100*time.Millisecond {
			t.Fatalf("接口满载影响了驱动: %v %v", err, time.Since(start))
		}
	}
	if len(e.driver.executors) != 0 || len(e.driver.queue) != 0 {
		t.Fatal("驱动名额被接口占用")
	}
	wg.Wait()
}

// 验收：等待存储的时间不计入脚本预算，期间让出执行名额，但仍计入总时限。
func TestStoreWaitIsNotScriptTime(t *testing.T) {
	rl := routeLimitsForTest()
	rl.Script = 100 * time.Millisecond
	rl.Executors = 1
	e := NewEngineWith(fastLimits(), rl)
	store := newMemStore()
	store.delay = 150 * time.Millisecond
	r := prepareRoutes(t, e, `var routes={
	  slow:function(){host.store.get("c","k");host.store.get("c","k");host.store.get("c","k");return {body:"slow"}},
	  quick:function(){return {body:"quick"}}};`, "slow", "quick")
	svc := HostServices{Store: store, SubsiteID: 3}
	var slowDone atomic.Int64
	slowErr := make(chan error, 1)
	go func() {
		_, err := r.InvokeRoute(ctx, "slow", RouteRequest{Method: "GET", Services: svc})
		slowDone.Store(time.Now().UnixNano())
		slowErr <- err
	}()
	for store.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if _, err := r.InvokeRoute(ctx, "quick", RouteRequest{Method: "GET"}); err != nil {
		t.Fatal(err)
	}
	quickDone := time.Now().UnixNano()
	if err := <-slowErr; err != nil {
		t.Fatalf("等待存储被算进了脚本预算: %v", err)
	}
	if slowDone.Load() <= quickDone {
		t.Fatal("等待存储时没有让出执行名额")
	}
	// 总时限照常生效：等待存储超过 Total 时失败。
	rl.Total = 200 * time.Millisecond
	r = prepareRoutes(t, NewEngineWith(fastLimits(), rl), `var routes={slow:function(){host.store.get("c","k");host.store.get("c","k");return {}}};`, "slow")
	if _, err := r.InvokeRoute(ctx, "slow", RouteRequest{Method: "GET", Services: svc}); detail(err) != "operation timeout" {
		t.Fatal(err)
	}
}

// host.store 绑定清单里的插件 ID 与宿主给的分站，脚本选不了；读写往返正确；错误按码抛给脚本。
func TestHostStoreOperations(t *testing.T) {
	store := newMemStore()
	r := prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(){
	  host.store.put({collection:"msg",key:"a",ref:"conv1",seq:5,payload:{text:"hi"},ttl:60});
	  var g=host.store.get("msg","a");
	  var l=host.store.list("msg","conv1",0,10);
	  var n=host.store.count("msg");
	  var i1=host.store.incr("visitor"), i2=host.store.incr("visitor");
	  var miss=host.store.get("msg","zz");
	  var del=host.store.delete("msg","a"), del2=host.store.delete("msg","a");
	  var bad=codeOf(function(){host.store.put({collection:"msg",key:"b",payload:undefined})});
	  return {body:{text:g.payload.text,ref:g.ref,seq:g.seq,exp:g.expiresAt>0,created:g.createdAt,list:l.length,n:n,i:[i1,i2],miss:miss,del:[del,del2],bad:bad}};
	}};`, "s")
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: HostServices{Store: store, SubsiteID: 7}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"text":"hi","ref":"conv1","seq":5,"exp":true,"created":1000,"list":1,"n":1,"i":[1,2],"miss":null,"del":[true,false],"bad":"HOST_REQUEST_INVALID"}`
	if string(reply.Body) != want {
		t.Fatalf("%s", reply.Body)
	}
	for _, b := range store.bound {
		if b != "route-demo/7" {
			t.Fatalf("存储绑定错了: %v", store.bound)
		}
	}
	// 存储返回的哨兵错误映射成宿主错误码；没有存储时调用即报不可用。
	for sentinel, code := range map[error]string{ErrStoreQuota: hostStoreQuota, ErrStoreInvalid: hostRequestInvalid, errors.New("db down"): hostStoreFailed} {
		store.fail = fmt.Errorf("wrapped: %w", sentinel)
		r = prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(){return {body:codeOf(function(){host.store.incr("x")})}}};`, "s")
		reply, err = r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: HostServices{Store: store}})
		if err != nil || string(reply.Body) != `"`+code+`"` {
			t.Fatalf("%v: %s %v", sentinel, reply.Body, err)
		}
	}
	reply, err = r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"})
	if err != nil || string(reply.Body) != `"`+hostStoreUnavailable+`"` {
		t.Fatalf("%s %v", reply.Body, err)
	}
}

// 每次调用最多 50 次存储操作，之后的操作抛错且不再到达存储。
func TestStoreOperationCap(t *testing.T) {
	store := newMemStore()
	r := prepareRoutes(t, routeEngine(), codeOf+`var routes={s:function(){
	  for(var n=0;n<50;n++){host.store.incr("c")}
	  return {body:[codeOf(function(){host.store.incr("c")}),codeOf(function(){host.store.count("x")})]};
	}};`, "s")
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: HostServices{Store: store}})
	if err != nil || string(reply.Body) != `["HOST_REQUEST_LIMIT","HOST_REQUEST_LIMIT"]` || store.calls.Load() != MaxStoreOps {
		t.Fatalf("%s %v calls=%d", reply.Body, err, store.calls.Load())
	}
}

// 验收：host.reject 的消息经过遮蔽（敏感设置值、宿主给的凭据）并截断到 256 个字符。
func TestHostRejectRedactsAndTruncates(t *testing.T) {
	script := `var routes={s:function(){host.reject("token "+host.config.get("botToken")+" 无效 extra-secret "+"长".repeat(400))}};
	function onConfigure(cfg){host.reject("机器人 "+cfg.botToken+" 不是群管理员")}`
	r := prepareRoutes(t, routeEngine(), script, "s")
	svc := HostServices{Config: configJSON(testBotToken), Secrets: []string{"extra-secret"}}
	_, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: svc})
	var rej *RejectError
	if !errors.As(err, &rej) {
		t.Fatalf("应返回 RejectError: %v", err)
	}
	if strings.Contains(rej.Message, testBotToken) || strings.Contains(rej.Message, "extra-secret") || !strings.HasPrefix(rej.Message, "token *** 无效 *** 长") || utf8.RuneCountInString(rej.Message) != 256 {
		t.Fatalf("%q", rej.Message)
	}
	err = r.Configure(ctx, svc)
	if !errors.As(err, &rej) || rej.Message != "机器人 *** 不是群管理员" {
		t.Fatalf("%v", err)
	}
	// 驱动路径没有 host.reject。
	d := mustPrepare(t, pingScript(`host.reject("x")`))
	if _, err = d.Invoke(ctx, pingCall); detail(err) != "script execution failed" {
		t.Fatal(err)
	}
}

// 验收：敏感设置值出现在日志里时被替换成 ***。
func TestSensitiveConfigRedactedInLogs(t *testing.T) {
	var buf syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	r := prepareRoutes(t, routeEngine(), `var routes={s:function(){host.log.info("token="+host.config.get("botToken")+" chat="+host.config.get("chatId"));return {}}};
	function onConfigure(cfg){host.log.warn("cfg "+cfg.botToken)}`, "s")
	svc := HostServices{Config: configJSON(testBotToken)}
	if _, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: svc}); err != nil {
		t.Fatal(err)
	}
	if err := r.Configure(ctx, svc); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, testBotToken) || !strings.Contains(out, "token=***") || !strings.Contains(out, "chat=-100") || !strings.Contains(out, "cfg ***") {
		t.Fatalf("日志没有遮蔽敏感设置:\n%s", out)
	}
}

// 验收：onConfigure 抛错时 Configure 返回错误；运行时不保留配置，之后的调用只看宿主当次给的配置。
func TestConfigureFailureDoesNotApply(t *testing.T) {
	r := prepareRoutes(t, routeEngine(), `var routes={s:function(){return {body:host.config.get("chatId")}}};
	function onConfigure(cfg){if(cfg.chatId==="bad")throw new Error("bad chat")}`, "s")
	old := json.RawMessage(`{"chatId":"old"}`)
	if err := r.Configure(ctx, HostServices{Config: json.RawMessage(`{"chatId":"bad"}`)}); detail(err) != "script execution failed" {
		t.Fatal(err)
	}
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: HostServices{Config: old}})
	if err != nil || string(reply.Body) != `"old"` {
		t.Fatalf("%s %v", reply.Body, err)
	}
	if err = r.Configure(ctx, HostServices{Config: json.RawMessage(`{"chatId":"good"}`)}); err != nil {
		t.Fatal(err)
	}
	// 没有 onConfigure 视为成功；onConfigure 不是函数视为失败。
	r = prepareRoutes(t, routeEngine(), `var routes={s:function(){return {}}};`, "s")
	if err = r.Configure(ctx, HostServices{Config: old}); err != nil {
		t.Fatal(err)
	}
	r = prepareRoutes(t, routeEngine(), `var routes={s:function(){return {}}}; var onConfigure=1;`, "s")
	if err = r.Configure(ctx, HostServices{Config: old}); err == nil {
		t.Fatal("onConfigure 不是函数却成功了")
	}
	// onConfigure 也能用存储（计入 50 次上限）。
	store := newMemStore()
	r = prepareRoutes(t, routeEngine(), `var routes={s:function(){return {}}}; function onConfigure(){host.store.put({collection:"cfg",key:"secret",payload:"x"})}`, "s")
	if err = r.Configure(ctx, HostServices{Config: old, Store: store}); err != nil || len(store.records) != 1 {
		t.Fatal(err, store.records)
	}
}

// onConfigure 的第二个参数是宿主给的站点信息：站点地址与本插件各 webhook 接口的完整地址（P13）；
// 没有站点地址时 siteUrl 为空串、webhooks 为空对象，参数同样被冻结。
func TestConfigureReceivesSiteContext(t *testing.T) {
	r := prepareRoutes(t, routeEngine(), `var routes={s:function(){return {}}};
	function onConfigure(cfg, site){try{site.siteUrl="x"}catch(e){} host.store.put({collection:"cfg",key:"site",payload:site})}`, "s")
	for _, tc := range []struct {
		svc  HostServices
		want string
	}{
		{HostServices{SiteURL: "https://shop.test", Webhooks: map[string]string{"hook": "https://shop.test/api/v1/plugins/demo/routes/hook"}},
			`{"siteUrl":"https://shop.test","webhooks":{"hook":"https://shop.test/api/v1/plugins/demo/routes/hook"}}`},
		{HostServices{}, `{"siteUrl":"","webhooks":{}}`},
	} {
		store := newMemStore()
		tc.svc.Store = store
		if err := r.Configure(ctx, tc.svc); err != nil {
			t.Fatal(err)
		}
		if got := string(store.records["cfg/site"].Payload); got != tc.want {
			t.Fatalf("site = %s, want %s", got, tc.want)
		}
	}
}

// 修复轮 1：响应头只放行 cache-control 与 x-plugin-*；会被反向代理执行或覆盖安全头的一律拒绝。
func TestRouteReplyHeaderAllowlist(t *testing.T) {
	for _, h := range []string{"x-accel-redirect", "x-accel-buffering", "x-frame-options", "x-content-type-options", "x-forwarded-for", "content-type", "set-cookie"} {
		r := prepareRoutes(t, routeEngine(), `var routes={s:function(){return {headers:{"`+h+`":"1"}}}};`, "s")
		if _, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"}); detail(err) != "invalid route reply" {
			t.Errorf("%s 未被拒绝: %v", h, err)
		}
	}
	r := prepareRoutes(t, routeEngine(), `var routes={s:function(){return {headers:{"x-plugin-foo":"1","cache-control":"no-store"}}}};`, "s")
	if reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET"}); err != nil || reply.Headers["x-plugin-foo"] != "1" {
		t.Fatalf("%+v %v", reply, err)
	}
}

// 修复轮 1：敏感设置值与宿主给的凭据不会经响应体、响应头到达浏览器（含 JSON 转义后的写法）。
func TestRouteReplyRedactsSecrets(t *testing.T) {
	r := prepareRoutes(t, routeEngine(), `var routes={s:function(){var tk=host.config.get("botToken");
	  return {headers:{"x-plugin-t":tk}, body:{token:tk, nested:["a"+tk+"b"], extra:"k=extra\"secret"}}}};`, "s")
	svc := HostServices{Config: configJSON(testBotToken), Secrets: []string{`extra"secret`}}
	reply, err := r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: svc})
	if err != nil {
		t.Fatal(err)
	}
	if string(reply.Body) != `{"token":"***","nested":["a***b"],"extra":"k=***"}` || reply.Headers["x-plugin-t"] != "***" {
		t.Fatalf("%s %v", reply.Body, reply.Headers)
	}
	// 凭据出现在字符串之外，替换后不是合法 JSON：整次失败，不回传。
	r = prepareRoutes(t, routeEngine(), `var routes={s:function(){return {body:12345678}}};`, "s")
	if _, err = r.InvokeRoute(ctx, "s", RouteRequest{Method: "GET", Services: HostServices{Secrets: []string{"12345678"}}}); detail(err) != "invalid route reply" {
		t.Fatal(err)
	}
}

// 修复轮 1：双方都自动时，两池执行名额各至少 1 个，合计不超过 max(2, GOMAXPROCS-1)。
func TestDefaultExecutorSplit(t *testing.T) {
	dl, rl := DefaultDriverLimits(), DefaultRouteLimits()
	for procs := 1; procs <= 128; procs++ {
		d, r := splitExecutors(dl.Executors, dl.Workers, rl.Executors, rl.Workers, procs)
		if d < 1 || r < 1 || d+r > max(2, procs-1) {
			t.Fatalf("GOMAXPROCS=%d: driver=%d route=%d", procs, d, r)
		}
	}
	if d, r := splitExecutors(3, 4, 5, 4, 2); d != 3 || r != 5 {
		t.Fatal("显式给定的值被改了", d, r)
	}
	e := NewEngine()
	if d, r := cap(e.driver.executors), cap(e.route.executors); d+r > max(2, runtime.GOMAXPROCS(0)-1) {
		t.Fatal(d, r)
	}
}
