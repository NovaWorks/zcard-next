package pluginruntime

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// 调用方类别，交给脚本的 req.caller.kind。
const (
	CallerVisitor = "visitor"
	CallerMember  = "member"
	CallerAdmin   = "admin"
	CallerWebhook = "webhook"
)

// MaxRouteReplyBytes 是脚本出参（status、body、headers 整体的 JSON）的上限。
const MaxRouteReplyBytes = pc.MaxRouteBodyBytes

// 出参里允许的响应头：只能是小写名字，cache-control 或 x-plugin- 开头，最多 maxRouteReplyHeaders 个；
// 其余（如 x-accel-redirect、x-frame-options、x-content-type-options）一律按出参不合规拒绝。
const maxRouteReplyHeaders = 16

// Caller 是宿主认定的调用方。Member 只在清单声明 storefront:member:read 且管理员确认后由宿主填写。
type Caller struct {
	Kind      string  `json:"kind"`
	VisitorID string  `json:"visitorId"`
	Member    *Member `json:"member"`
	Admin     *Admin  `json:"admin"`
}

type Member struct {
	ID       uint64 `json:"id"`
	Nickname string `json:"nickname"`
}

type Admin struct {
	ID   uint64 `json:"id"`
	Role string `json:"role"`
}

// HostServices 是宿主按次绑定给脚本的服务。插件 ID 取自清单，分站取自这里，脚本都选不了。
type HostServices struct {
	Store     RecordStore     // host.store 的后端；nil 时 host.store 的操作抛 HOST_STORE_UNAVAILABLE
	SubsiteID uint64          // host.store 绑定的分站，同时作为 req.subsiteId 交给脚本
	Config    json.RawMessage // 当前设置（JSON 对象，含敏感字段明文），host.config.get 读取；Configure 时是待保存的新设置
	Secrets   []string        // 另外要遮蔽的值；清单里 secret 类型设置项的值由运行时自动加入
	// 以下只在 Configure 时使用，作为 onConfigure 的第二个参数 {siteUrl, webhooks} 交给脚本：
	SiteURL  string            // 系统设置里的站点地址（可能为空；是否必须 https 由插件自己判断）
	Webhooks map[string]string // webhook 接口 ID → 完整公网地址；没有站点地址时为空
}

// RouteRequest 是一次插件接口调用的入参，由宿主的 HTTP 入口填写。
type RouteRequest struct {
	Method   string
	Headers  map[string]string // 小写名字，只取第一个值
	Query    map[string]string // 只取第一个值
	Body     json.RawMessage   // JSON 请求体；空表示 null（大小由宿主按清单上限先行拦截）
	Caller   Caller
	Services HostServices
}

// RouteReply 是脚本出参：状态码 100–599（缺省 200）、JSON 响应体（缺省 null）、白名单内的响应头。
type RouteReply struct {
	Status  int
	Body    json.RawMessage
	Headers map[string]string
}

// RejectError 是脚本用 host.reject(message) 明确给出的拒绝原因：已遮蔽凭据并截断到 256 个字符，
// 可直接展示给管理员（设置页）或作为 4xx 的原因返回。
type RejectError struct{ Message string }

func (e *RejectError) Error() string { return "plugin rejected: " + e.Message }

// InvokeRoute 在插件接口专用的资源池里调用 routes[routeID](req)。routeID 必须是清单声明过的接口。
// 失败返回 *pc.Error（宿主固定原因）或 *RejectError（脚本调用了 host.reject）。
func (r *Runtime) InvokeRoute(ctx context.Context, routeID string, req RouteRequest) (RouteReply, error) {
	if r.closed.Load() {
		return RouteReply{}, unavailable("runtime closed")
	}
	if !slices.Contains(r.routes, routeID) {
		return RouteReply{}, unavailable("unknown route")
	}
	in, err := req.scriptInput()
	if err != nil {
		return RouteReply{}, unavailable("invalid route request")
	}
	st, err := r.routeState(pc.CapabilityHTTPRoute, routeID, &req.Services)
	if err != nil {
		return RouteReply{}, err
	}
	name, _ := pc.CapabilityGlobal(pc.CapabilityHTTPRoute)
	out, err := r.runDriver(ctx, st, name, routeID, nil, in, nil)
	if err == nil && st.reject != nil {
		return RouteReply{}, st.reject
	}
	if err == nil {
		var reply RouteReply
		if reply, err = parseRouteReply(out); err == nil {
			if err = reply.redact(st.call.Secrets); err == nil {
				return reply, nil
			}
		}
	}
	// 队列满、等名额超时、脚本失败等在前台高频调用下会成片出现：同一“插件 + 接口 + 原因”每个窗口只记一条，带被抑制的次数。
	reason := safeReason(err)
	if ok, suppressed := r.engine.routeLog.Allow(r.id + "\n" + routeID + "\n" + reason); ok {
		slog.Warn("plugin route call failed", "plugin_id", r.id, "digest", r.digest, "route", routeID, "reason", reason,
			"requests_sent", st.requests, "suppressed", suppressed)
	}
	return RouteReply{}, err
}

// Configure 在插件接口的资源池里调用可选的 onConfigure(svc.Config, {siteUrl, webhooks})；没有该函数视为成功。
// 运行时不保留任何设置：失败时调用方不得落库，之后的调用照旧用宿主当次给的设置。
func (r *Runtime) Configure(ctx context.Context, svc HostServices) error {
	if r.closed.Load() {
		return unavailable("runtime closed")
	}
	st, err := r.routeState(pc.SettingsEditor, "onConfigure", &svc)
	if err != nil {
		return err
	}
	st.configure = true
	cfg := []byte(svc.Config)
	if len(cfg) == 0 {
		cfg = []byte("{}")
	}
	webhooks := svc.Webhooks
	if webhooks == nil {
		webhooks = map[string]string{}
	}
	site, err := json.Marshal(struct {
		SiteURL  string            `json:"siteUrl"`
		Webhooks map[string]string `json:"webhooks"`
	}{svc.SiteURL, webhooks})
	if err != nil {
		return unavailable("invalid host config")
	}
	if _, err = r.runDriver(ctx, st, "", "", nil, cfg, site); err != nil {
		slog.Warn("plugin configure failed", "plugin_id", r.id, "digest", r.digest, "reason", safeReason(err), "requests_sent", st.requests)
		return err
	}
	if st.reject != nil {
		return st.reject
	}
	return nil
}

// routeState 准备插件接口与 onConfigure 的宿主状态：解析设置，把 secret 类型设置项的值加入遮蔽列表。
func (r *Runtime) routeState(capability, op string, svc *HostServices) (*hostState, error) {
	cfg := map[string]json.RawMessage{}
	if len(svc.Config) > 0 {
		if json.Unmarshal(svc.Config, &cfg) != nil || cfg == nil {
			return nil, unavailable("invalid host config")
		}
	}
	secrets := slices.Clone(svc.Secrets)
	for _, k := range r.secretKeys {
		var v string
		if json.Unmarshal(cfg[k], &v) == nil && v != "" {
			secrets = append(secrets, v)
		}
	}
	return &hostState{rt: r, pool: r.engine.route, svc: svc, config: cfg,
		call: pc.Call{Capability: capability, Operation: op, Secrets: secrets}}, nil
}

// scriptInput 生成交给 routes[id] 的 JSON：{method, headers, query, body, caller, subsiteId}。
func (req RouteRequest) scriptInput() ([]byte, error) {
	headers := make(map[string]string, len(req.Headers))
	for k, v := range req.Headers {
		headers[strings.ToLower(k)] = v
	}
	query := req.Query
	if query == nil {
		query = map[string]string{}
	}
	body := req.Body
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	return json.Marshal(struct {
		Method    string            `json:"method"`
		Headers   map[string]string `json:"headers"`
		Query     map[string]string `json:"query"`
		Body      json.RawMessage   `json:"body"`
		Caller    Caller            `json:"caller"`
		SubsiteID uint64            `json:"subsiteId"`
	}{req.Method, headers, query, body, req.Caller, req.Services.SubsiteID})
}

// parseRouteReply 按出参规则取回 status、body、headers；其余属性忽略。
func parseRouteReply(out []byte) (RouteReply, error) {
	invalid := unavailable("invalid route reply")
	if len(out) > MaxRouteReplyBytes {
		return RouteReply{}, unavailable("route reply limit")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(out, &raw) != nil || raw == nil {
		return RouteReply{}, invalid
	}
	reply := RouteReply{Status: 200, Body: json.RawMessage("null"), Headers: map[string]string{}}
	if v, ok := raw["status"]; ok {
		// 401、407 是宿主自己的登录态信号（后台会据此续期、登出），插件不得返回；鉴权失败请用 403（裁定 R24）。
		if json.Unmarshal(v, &reply.Status) != nil || reply.Status < 100 || reply.Status > 599 ||
			reply.Status == 401 || reply.Status == 407 {
			return RouteReply{}, invalid
		}
	}
	if v, ok := raw["body"]; ok {
		reply.Body = v
	}
	if v, ok := raw["headers"]; ok {
		var h map[string]string
		if json.Unmarshal(v, &h) != nil || len(h) > maxRouteReplyHeaders {
			return RouteReply{}, invalid
		}
		for k, val := range h {
			if k != strings.ToLower(k) || (k != "cache-control" && !strings.HasPrefix(k, "x-plugin-")) || !validHeader(k, val) {
				return RouteReply{}, invalid
			}
			reply.Headers[k] = val
		}
	}
	return reply, nil
}

// redact 把响应体与响应头值里出现的凭据和敏感设置值替换成 ***，不让它们到达浏览器。
// 响应体是 JSON 文本，凭据也按 JSON 转义后的写法匹配；替换后不再是合法 JSON（例如凭据出现在字符串之外）时整次失败。
func (reply *RouteReply) redact(secrets []string) error {
	all := slices.Clone(secrets)
	for _, v := range secrets {
		if q, err := json.Marshal(v); err == nil && string(q[1:len(q)-1]) != v {
			all = append(all, string(q[1:len(q)-1]))
		}
	}
	body := redact(string(reply.Body), all)
	if !json.Valid([]byte(body)) {
		return unavailable("invalid route reply")
	}
	reply.Body = json.RawMessage(body)
	for k, v := range reply.Headers {
		reply.Headers[k] = redact(v, secrets)
	}
	return nil
}
