package plugin

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// permPluginUse 是后台插件页面、后台插件接口与后台界面清单的权限点（authz.PermPluginUse）。
const permPluginUse = "plugin:use"

const (
	publicRoutePath = "/api/v1/plugins/{pluginId}/routes/{routeId}"
	adminRouteTmpl  = "/api/v1/admin/plugins/{pluginId}/routes/{routeId}"
)

// RegisterRoutes 注册插件接口与访客标识的手写路由（plugin.proto 冻结）；必须先于生成的路由与 SPA 兜底注册。
//
//	POST     /api/v1/plugins/visitor                             免登录，按 IP 限流 → {"visitor_token","visitor_id"}
//	GET|POST /api/v1/plugins/{pluginId}/routes/{routeId}         前台与回调：webhook 免登录；其余要求 X-Zcard-Visitor
//	GET|POST /api/v1/admin/plugins/{pluginId}/routes/{routeId}   后台：plugin:use
//
// 鉴权、限流、请求体上限在这里做；调用方与接口 audience 是否相符、插件状态、主站限制由 Manager.InvokeRoute 判定。
// 请求体、请求头与访客令牌都不进日志；审计过滤器对后台接口只记路径。
func (s *AdminPluginService) RegisterRoutes(srv *khttp.Server) {
	r := srv.Route("/")
	r.POST("/api/v1/plugins/visitor", s.issueVisitorHTTP)
	public, admin := s.routeHTTP(RouteEntryPublic), s.routeHTTP(RouteEntryAdmin)
	r.GET(publicRoutePath, public)
	r.POST(publicRoutePath, public)
	r.GET(adminRouteTmpl, admin)
	r.POST(adminRouteTmpl, admin)
}

var (
	errRouteUnavailable = errors.ServiceUnavailable("plugin.ROUTE_UNAVAILABLE", "插件暂不可用，请稍后重试")
	errRateLimited      = errors.New(http.StatusTooManyRequests, "plugin.RATE_LIMITED", "请求过于频繁，请稍后再试")
)

// issueVisitorHTTP 签发匿名访客标识。令牌由加载脚本存在 localStorage，调用前台接口时放在 X-Zcard-Visitor 头里。
func (s *AdminPluginService) issueVisitorHTTP(c khttp.Context) error {
	out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
		box := s.manager.bindingBox
		if s.manager.coordinator.readOnly || box == nil {
			return nil, errRouteUnavailable
		}
		if !s.visitorLimit.allow(routeClientIP(c.Request())) {
			c.Response().Header().Set("Retry-After", "2")
			return nil, errRateLimited
		}
		token, id, err := issueVisitor(box)
		if err != nil {
			slog.Warn("plugin.visitor_issue_failed", "err", err)
			return nil, errRouteUnavailable
		}
		return map[string]string{"visitor_token": token, "visitor_id": id}, nil
	})(c, nil)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.Result(http.StatusOK, out)
}

func (s *AdminPluginService) routeHTTP(entry RouteEntry) khttp.HandlerFunc {
	return func(c khttp.Context) error {
		if entry == RouteEntryAdmin {
			khttp.SetOperation(c, "/zcard.api.admin.v1.AdminPluginService/InvokePluginRoute")
		}
		pluginID, routeID := c.Vars().Get("pluginId"), c.Vars().Get("routeId")
		out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
			return s.invokeRouteHTTP(ctx, c, entry, pluginID, routeID)
		})(c, nil)
		if err != nil {
			return err
		}
		writeRouteReply(c.Response(), out.(pluginruntime.RouteReply))
		return nil
	}
}

// invokeRouteHTTP 认定调用方（后台：管理员；前台：访客标识，另有用户登录态时带会员；webhook：无身份），
// 按“插件 + 接口 + 调用方”限流（带访客标识的前台请求另按“插件 + 来源 IP”限流），按接口声明的上限读请求体，
// 再交给 Manager.InvokeRoute。
//
// 顺序保证被拒绝的请求不碰数据库（终审 F2）：限流（内存）→ 读请求体（全局上限）→ 占插件接口排队名额 →
// 接口声明（有运行时时只读内存）→ 调用方与请求体上限 → 调用。前台调用方在限流前只验访客令牌（只算签名）：
// 带有效访客标识的按访客计，其余（webhook、缺少或无效的访客标识）按来源 IP 计。
func (s *AdminPluginService) invokeRouteHTTP(ctx context.Context, c khttp.Context, entry RouteEntry, pluginID, routeID string) (any, error) {
	if s.manager.coordinator.readOnly {
		return nil, errRouteUnavailable
	}
	req := c.Request()
	var caller pluginruntime.Caller
	var who string
	var visitorErr error
	if entry == RouteEntryAdmin {
		a, err := s.authorize(ctx, permPluginUse, false, false)
		if err != nil {
			return nil, err
		}
		role := ""
		if claims := authn.ClaimsFromContext(ctx); claims != nil {
			role = s.az.RoleCode(ctx, claims.RoleID)
		}
		caller = pluginruntime.Caller{Kind: pluginruntime.CallerAdmin, Admin: &pluginruntime.Admin{ID: a.AdminID, Role: role}}
		who = "admin:" + strconv.FormatUint(a.AdminID, 10)
	} else if caller, visitorErr = s.storefrontCaller(ctx, req); visitorErr == nil {
		who = "visitor:" + caller.VisitorID
		// 总量闸门（R27）：带有效访客标识的前台请求（storefront 与前台 bridge）另按“插件 + 来源 IP”限流，
		// 同一 IP 不停换访客标识也绕不过。此时还不知道接口声明（读声明可能查库），所以按“带访客标识”判定：
		// webhook 不带访客标识（Telegram 等外部回调），不受这一层影响。
		if !s.ipLimit.allow(pluginID + "\n" + routeClientIP(req)) {
			c.Response().Header().Set("Retry-After", "1")
			return nil, errRateLimited
		}
	} else {
		who = "ip:" + routeClientIP(req)
	}
	if !s.routeLimit.allow(pluginID + "\n" + routeID + "\n" + who) {
		c.Response().Header().Set("Retry-After", "1")
		return nil, errRateLimited
	}
	body, err := readRouteBody(c.Response(), req, pc.MaxRouteBodyBytes)
	if err != nil {
		return nil, err
	}
	ctx, release, err := s.manager.admitRoute(ctx)
	if err != nil {
		return nil, routeAPIError(pluginID, routeID, err)
	}
	defer release()
	route, err := s.manager.RouteSpec(ctx, pluginID, routeID)
	if err != nil {
		return nil, routeAPIError(pluginID, routeID, err)
	}
	if entry == RouteEntryPublic {
		if route.Audience == pc.AudienceWebhook {
			caller = pluginruntime.Caller{} // webhook 不带登录身份（InvokeRoute 也会丢弃）
		} else if visitorErr != nil {
			return nil, visitorErr
		}
	}
	if len(body) > route.BodyLimit() {
		return nil, errRouteBodyTooLarge
	}
	reply, err := s.manager.InvokeRoute(ctx, pluginID, routeID, RouteInvocation{
		Entry: entry, Caller: caller, Method: req.Method,
		Headers: routeHeaders(req.Header), Query: firstValues(req.URL.Query()), Body: body,
	})
	if err != nil {
		return nil, routeAPIError(pluginID, routeID, err)
	}
	return reply, nil
}

// storefrontCaller 从 X-Zcard-Visitor 取访客；带有效的用户登录态（userAuthMiddleware 已解析）时另带会员，
// 是否交给脚本由 Manager 按清单的 storefront:member:read 决定。用户表没有昵称或显示名字段，会员昵称一律为空；
// 不得用登录名代替（登录名常是邮箱或手机号，插件会把昵称发往第三方，R27 第 3 项）。
// 只验签名，不查库。
func (s *AdminPluginService) storefrontCaller(ctx context.Context, req *http.Request) (pluginruntime.Caller, error) {
	box := s.manager.bindingBox
	if box == nil {
		return pluginruntime.Caller{}, errRouteUnavailable
	}
	token := req.Header.Get(VisitorHeader)
	if token == "" {
		return pluginruntime.Caller{}, errors.Unauthorized("plugin.VISITOR_REQUIRED", "缺少访客标识")
	}
	id, ok := openVisitor(box, token)
	if !ok {
		return pluginruntime.Caller{}, errors.Unauthorized("plugin.VISITOR_INVALID", "访客标识无效，请刷新页面")
	}
	caller := pluginruntime.Caller{Kind: pluginruntime.CallerVisitor, VisitorID: id}
	if claims := authn.ClaimsFromContext(ctx); claims != nil && claims.Realm == authn.RealmUser && claims.Subject != 0 {
		caller.Kind, caller.Member = pluginruntime.CallerMember, &pluginruntime.Member{ID: claims.Subject}
	}
	return caller, nil
}

var errRouteBodyTooLarge = errors.New(http.StatusRequestEntityTooLarge, "plugin.ROUTE_BODY_TOO_LARGE", "请求内容超过大小限制")

// readRouteBody 按上限读请求体：超限 413；只收 JSON；GET 不带请求体；空请求体交给脚本 null。
// 调用方先按插件接口的总上限读（此时还不知道接口声明），取到接口声明后再按声明的上限比较。
func readRouteBody(w http.ResponseWriter, req *http.Request, limit int) (json.RawMessage, error) {
	if req.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, int64(limit)))
	var tooLarge *http.MaxBytesError
	switch {
	case stderrors.As(err, &tooLarge):
		return nil, errRouteBodyTooLarge
	case err != nil:
		return nil, errors.BadRequest("plugin.ROUTE_BODY_INVALID", "请求内容读取失败")
	case len(raw) == 0:
		return nil, nil
	case req.Method == http.MethodGet || !json.Valid(raw):
		return nil, errors.BadRequest("plugin.ROUTE_BODY_INVALID", "请求内容必须是 JSON")
	}
	return raw, nil
}

// credentialHeaders 是会携带本站登录态或凭据的请求头，一律不交给脚本（任何接口都不给，含 webhook：
// 设计约定 webhook 不带登录态、由插件自己验签）。前台用 Authorization（会员 Bearer）、X-Order-Access-Token
// （游客订单凭据）、X-Zcard-Visitor（访客令牌），主题预览用 X-Theme-Preview。
var credentialHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true,
	"x-zcard-visitor": true, "x-order-access-token": true, "x-theme-preview": true,
}

// routeHeaders 把请求头交给脚本：名字小写、只取第一个值，去掉 credentialHeaders。
func routeHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		name := strings.ToLower(k)
		if len(v) == 0 || credentialHeaders[name] {
			continue
		}
		out[name] = v[0]
	}
	return out
}

func firstValues(q map[string][]string) map[string]string {
	out := make(map[string]string, len(q))
	for k, v := range q {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// routeClientIP 取限流用的客户端 IP：有 X-Forwarded-For 时取最右一段（最近一层反代看到的地址；
// 最左一段由客户端随意填写），解析不出合法 IP 时改用连接地址；再按审计的口径归一（IPv4 原样，IPv6 取 /64），
// 键长有界，同一 /64 共用一个桶。直连部署时客户端仍可伪造该头分散到多个桶，限流表的键数上限与
// 插件接口自己的执行名额兜底，下单与渠道驱动不受影响。
func routeClientIP(r *http.Request) string {
	if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
		last := v[len(v)-1]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			last = last[i+1:]
		}
		if ip := net.ParseIP(strings.TrimSpace(last)); ip != nil {
			return auditport.NormalizeIP(ip.String())
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		return auditport.NormalizeIP(ip.String())
	}
	return "unknown"
}

// writeRouteReply 写插件出参：JSON 响应体，默认不缓存；插件可用 cache-control 与 x-* 头覆盖（运行时已校验白名单）。
// 出参按访客、会员、管理员各不相同，Vary 防止插件误设可缓存时被共享缓存串给别人。
func writeRouteReply(w http.ResponseWriter, reply pluginruntime.RouteReply) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Authorization, X-Zcard-Visitor")
	for k, v := range reply.Headers {
		h.Set(k, v)
	}
	status := reply.Status
	if status < 200 { // 1xx 不是最终响应，按 200 处理
		status = http.StatusOK
	}
	body := reply.Body
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// routeAPIError 把插件接口的错误换成给调用方看的错误：reject 原因（已遮蔽）原样给出，其余固定文案，
// 不带内部错误原文（Detail 只进日志）。
func routeAPIError(pluginID, routeID string, err error) error {
	var reject *pluginruntime.RejectError
	var ce *pc.Error
	var ke *errors.Error
	switch {
	case stderrors.Is(err, ErrRouteNotFound):
		return errors.NotFound("plugin.ROUTE_NOT_FOUND", "插件接口不存在")
	case stderrors.Is(err, ErrRouteCaller):
		return errors.Forbidden("plugin.ROUTE_FORBIDDEN", "无权调用该插件接口")
	case stderrors.As(err, &reject):
		return errors.New(http.StatusUnprocessableEntity, "plugin.ROUTE_REJECTED", reject.Message)
	case stderrors.As(err, &ke):
		return err
	case stderrors.As(err, &ce) && ce.Code == pc.Forbidden:
		return errors.Forbidden("plugin.ROUTE_UNAVAILABLE", "插件暂不可用")
	case stderrors.As(err, &ce) && ce.Code == pc.Unavailable && (strings.HasSuffix(ce.Detail, "queue full") || strings.HasSuffix(ce.Detail, "admission timeout")):
		return errors.ServiceUnavailable("plugin.ROUTE_BUSY", "插件繁忙，请稍后重试")
	case stderrors.As(err, &ce):
		// 停用、授权到期、包缺失等插件状态（脚本失败运行时已记日志），前台轮询下不逐条记日志。
		return errRouteUnavailable
	}
	// 数据库等宿主故障时每个请求都会走到这里：按“插件 + 接口”限频，带被抑制的次数。
	if ok, suppressed := routeErrorLog.Allow(pluginID + "\n" + routeID); ok {
		slog.Warn("plugin.route_request_failed", "plugin_id", pluginID, "route", routeID, "err", err, "suppressed", suppressed)
	}
	return errRouteUnavailable
}

// routeErrorLog 是 routeAPIError 未归类错误日志的限频表。
var routeErrorLog = pluginruntime.NewLogThrottle(pluginruntime.RouteLogWindow)
