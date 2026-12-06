package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
)

// RouteEntry 是插件接口请求进入宿主的入口，由 HTTP 层按地址填写。
type RouteEntry string

const (
	// RouteEntryPublic：/api/v1/plugins/{pluginId}/routes/{routeId}，前台访客、会员与外部回调。
	RouteEntryPublic RouteEntry = "public"
	// RouteEntryAdmin：/api/v1/admin/plugins/{pluginId}/routes/{routeId}，已登录且有使用权限的管理员。
	RouteEntryAdmin RouteEntry = "admin"
)

// RouteInvocation 是 HTTP 层鉴权后交给 InvokeRoute 的一次调用。
// Caller 是 HTTP 层认定的调用方：前台入口填访客（必须带 VisitorID）或会员（另带 Member），
// 后台入口填管理员（Kind=admin 且 Admin 非空）。webhook 接口由 InvokeRoute 丢弃这些身份。
type RouteInvocation struct {
	Entry   RouteEntry
	Caller  pluginruntime.Caller
	Method  string
	Headers map[string]string // 小写名字，只取第一个值
	Query   map[string]string // 只取第一个值
	Body    json.RawMessage   // 已按 RouteSpec 返回的上限拦截过的 JSON；空表示 null
}

var (
	// ErrRouteNotFound：插件未安装，或清单没有声明该接口。HTTP 层映射为 404。
	ErrRouteNotFound = errors.New("plugin route not found")
	// ErrRouteCaller：入口或调用方与接口的 audience 不符，或请求来自分站。HTTP 层映射为 403。
	ErrRouteCaller = errors.New("plugin route caller not allowed")
)

// SettingsReader 读取插件当前设置：fields 是本次调用所用清单声明的设置字段（未保存的字段取默认值），
// config 是 JSON 对象（含敏感字段明文，只交给脚本），secrets 是要在日志、出参里遮蔽的敏感值。
// NewManager 接上设置存储（Manager.routeSettings）；为 nil 时设置为空。
type SettingsReader func(ctx context.Context, pluginID string, fields []pc.SettingField) (config json.RawMessage, secrets []string, err error)

// RouteSpec 返回插件声明的接口（HTTP 层据此取请求体上限）；未安装或未声明时返回 ErrRouteNotFound。
func (m *Manager) RouteSpec(ctx context.Context, pluginID, routeID string) (pc.Route, error) {
	manifest, err := m.routeManifest(ctx, pluginID)
	if err != nil {
		var ce *pc.Error
		if errors.As(err, &ce) && ce.Detail == reasonNotInstalled {
			return pc.Route{}, ErrRouteNotFound
		}
		return pc.Route{}, err
	}
	r, ok := findRoute(manifest, routeID)
	if !ok {
		return pc.Route{}, ErrRouteNotFound
	}
	return r, nil
}

// InvokeRoute 调用插件声明的一个接口。依次核对：单进程部署、主站、插件已安装且声明了该接口、
// 入口与调用方符合接口的 audience，再按插件状态取租约（停用、授权到期时只放行 webhook，安全撤销全部拒绝）。
// 记录存储固定绑定本插件与当前分站，脚本选不了。
//
// 错误：ErrRouteNotFound、ErrRouteCaller；状态拒绝与运行时失败为 *pc.Error（Unavailable 表示停用、
// 授权到期或暂不可用，Forbidden 表示安全撤销，Incompatible 表示安装包不兼容或缺失）；
// 脚本调用 host.reject 时为 *pluginruntime.RejectError。
func (m *Manager) InvokeRoute(ctx context.Context, pluginID, routeID string, in RouteInvocation) (pluginruntime.RouteReply, error) {
	var none pluginruntime.RouteReply
	if m.coordinator.readOnly {
		return none, contractError(pc.Unavailable, "single-process mode required")
	}
	tc, err := tenancy.Require(ctx)
	if err != nil {
		return none, fmt.Errorf("%w: tenant scope required", ErrRouteCaller)
	}
	if tc.SubsiteID != tenancy.MainSubsiteID {
		// 本切片插件接口只在主站生效；记录存储的分站列为以后分站各自配置留位置。
		return none, fmt.Errorf("%w: main site only", ErrRouteCaller)
	}
	manifest, err := m.routeManifest(ctx, pluginID)
	if err != nil {
		var ce *pc.Error
		if errors.As(err, &ce) && ce.Detail == reasonNotInstalled {
			return none, ErrRouteNotFound
		}
		return none, err
	}
	route, ok := findRoute(manifest, routeID)
	if !ok {
		return none, ErrRouteNotFound
	}
	caller, err := routeCaller(manifest, route, in.Entry, in.Caller)
	if err != nil {
		return none, err
	}
	l, err := m.routeLease(ctx, pluginID, route.Audience == pc.AudienceWebhook)
	if err != nil {
		return none, err
	}
	defer l.Release()
	svc := pluginruntime.HostServices{SubsiteID: tc.SubsiteID}
	if m.records != nil {
		svc.Store = recordStoreAdapter{s: m.records, gate: m.routeDB}
	}
	if m.settingsReader != nil {
		if svc.Config, svc.Secrets, err = m.settingsReader(ctx, pluginID, manifest.Settings); err != nil {
			return none, err
		}
	}
	return l.invokeRoute(ctx, route, pluginruntime.RouteRequest{Method: in.Method, Headers: in.Headers, Query: in.Query, Body: in.Body, Caller: caller, Services: svc})
}

func findRoute(m pc.Manifest, id string) (pc.Route, bool) {
	if !m.HasCapability(pc.CapabilityHTTPRoute) {
		return pc.Route{}, false
	}
	i := slices.IndexFunc(m.Routes, func(r pc.Route) bool { return r.ID == id })
	if i < 0 {
		return pc.Route{}, false
	}
	return m.Routes[i], true
}

// routeCaller 核对入口与调用方是否符合接口的 audience，返回交给脚本的调用方：
//   - webhook：只走前台入口，丢弃一切登录身份；
//   - storefront：只走前台入口，访客或会员，必须带访客标识；没声明 storefront:member:read 时会员按访客处理；
//   - admin：只走后台入口，必须是管理员；
//   - bridge：按所属页面的挂载位置，前台悬浮窗按 storefront、后台页面按 admin 处理。
func routeCaller(m pc.Manifest, r pc.Route, entry RouteEntry, c pluginruntime.Caller) (pluginruntime.Caller, error) {
	deny := func(why string) (pluginruntime.Caller, error) {
		return pluginruntime.Caller{}, fmt.Errorf("%w: %s", ErrRouteCaller, why)
	}
	audience := r.Audience
	if audience == pc.AudienceBridge {
		i := slices.IndexFunc(m.UIPages, func(p pc.UIPage) bool { return p.ID == r.Page })
		switch {
		case i < 0:
			return deny("bridge page missing")
		case m.UIPages[i].Mount == pc.MountStorefrontFloating:
			audience = pc.AudienceStorefront
		case m.UIPages[i].Mount == pc.MountAdminPage:
			audience = pc.AudienceAdmin
		default:
			return deny("unknown bridge mount")
		}
	}
	switch audience {
	case pc.AudienceWebhook:
		if entry != RouteEntryPublic {
			return deny("webhook routes use the public entry")
		}
		return pluginruntime.Caller{Kind: pluginruntime.CallerWebhook}, nil
	case pc.AudienceStorefront:
		if entry != RouteEntryPublic || c.VisitorID == "" || c.Admin != nil {
			return deny("storefront routes require a storefront visitor")
		}
		switch {
		case c.Kind == pluginruntime.CallerMember && c.Member != nil && slices.Contains(m.Scopes, pc.ScopeMemberRead):
			return pluginruntime.Caller{Kind: pluginruntime.CallerMember, VisitorID: c.VisitorID, Member: c.Member}, nil
		case c.Kind == pluginruntime.CallerMember || c.Kind == pluginruntime.CallerVisitor:
			return pluginruntime.Caller{Kind: pluginruntime.CallerVisitor, VisitorID: c.VisitorID}, nil
		}
		return deny("storefront routes require a storefront visitor")
	case pc.AudienceAdmin:
		if entry != RouteEntryAdmin || c.Kind != pluginruntime.CallerAdmin || c.Admin == nil {
			return deny("admin routes require an administrator")
		}
		return pluginruntime.Caller{Kind: pluginruntime.CallerAdmin, Admin: c.Admin}, nil
	}
	return deny("unknown audience")
}

// invokeRoute 在租约的运行时上调用接口。运行时的清单必须仍声明同一个接口（准备与调用之间可能换代）；
// 受限租约只放行 webhook 接口，其余不执行脚本。
func (l *lease) invokeRoute(ctx context.Context, route pc.Route, req pluginruntime.RouteRequest) (pluginruntime.RouteReply, error) {
	a, ok := l.slot.runtime.(*artifactRuntime)
	if !ok {
		return pluginruntime.RouteReply{}, contractError(pc.Unavailable, "capability not prepared")
	}
	if current, ok := findRoute(a.manifest, route.ID); !ok || current != route {
		return pluginruntime.RouteReply{}, contractError(pc.Unavailable, "generation changed")
	}
	if l.restricted && route.Audience != pc.AudienceWebhook {
		return pluginruntime.RouteReply{}, contractError(pc.Unavailable, "operation restricted")
	}
	return a.InvokeRoute(ctx, route.ID, req)
}

// recordStoreAdapter 把插件模块的记录存储接到运行时的 host.store：逐字段转换记录，
// 参数不合法、超额分别以 %w 映射到 pluginruntime.ErrStoreInvalid、ErrStoreQuota，其余错误原样返回。
// 每次操作先占插件接口的数据库名额（gate，连接池上限的一半）：等待计入调用的总时限（ctx），
// 不计脚本预算（运行时等存储时已暂停预算、让出执行名额）；等不到时按存储超时交给脚本。
type recordStoreAdapter struct {
	s    *RecordStore
	gate routeDBGate
}

var _ pluginruntime.RecordStore = recordStoreAdapter{}

func storeError(err error) error {
	switch {
	case errors.Is(err, ErrRecordInvalid):
		return fmt.Errorf("%w: %v", pluginruntime.ErrStoreInvalid, err)
	case errors.Is(err, ErrRecordQuota):
		return fmt.Errorf("%w: %v", pluginruntime.ErrStoreQuota, err)
	}
	return err
}
func toRuntimeRecord(r Record) pluginruntime.Record {
	return pluginruntime.Record{Collection: r.Collection, Key: r.Key, Ref: r.Ref, Seq: r.Seq, Payload: r.Payload, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}
func (a recordStoreAdapter) Get(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (r pluginruntime.Record, ok bool, err error) {
	err = a.gate.do(ctx, func() error {
		var rec Record
		rec, ok, err = a.s.Get(ctx, pluginID, subsiteID, collection, key)
		r = toRuntimeRecord(rec)
		return err
	})
	return r, ok, storeError(err)
}
func (a recordStoreAdapter) Put(ctx context.Context, pluginID string, subsiteID uint64, r pluginruntime.Record) error {
	return storeError(a.gate.do(ctx, func() error {
		return a.s.Put(ctx, pluginID, subsiteID, Record{Collection: r.Collection, Key: r.Key, Ref: r.Ref, Seq: r.Seq, Payload: r.Payload, ExpiresAt: r.ExpiresAt})
	}))
}
func (a recordStoreAdapter) Delete(ctx context.Context, pluginID string, subsiteID uint64, collection, key string) (ok bool, err error) {
	err = a.gate.do(ctx, func() error {
		ok, err = a.s.Delete(ctx, pluginID, subsiteID, collection, key)
		return err
	})
	return ok, storeError(err)
}
func (a recordStoreAdapter) List(ctx context.Context, pluginID string, subsiteID uint64, collection, ref string, afterSeq int64, limit int) ([]pluginruntime.Record, error) {
	var rs []Record
	err := a.gate.do(ctx, func() (err error) {
		rs, err = a.s.List(ctx, pluginID, subsiteID, collection, ref, afterSeq, limit)
		return err
	})
	if err != nil {
		return nil, storeError(err)
	}
	out := make([]pluginruntime.Record, len(rs))
	for i, r := range rs {
		out[i] = toRuntimeRecord(r)
	}
	return out, nil
}
func (a recordStoreAdapter) Count(ctx context.Context, pluginID string, subsiteID uint64, collection string) (n int64, err error) {
	err = a.gate.do(ctx, func() error {
		n, err = a.s.Count(ctx, pluginID, subsiteID, collection)
		return err
	})
	return n, storeError(err)
}
func (a recordStoreAdapter) Incr(ctx context.Context, pluginID string, subsiteID uint64, counter string) (n int64, err error) {
	err = a.gate.do(ctx, func() error {
		n, err = a.s.Incr(ctx, pluginID, subsiteID, counter)
		return err
	})
	return n, storeError(err)
}

// 注入资格不可用的原因（另外也可能是插件状态的原因，如 plugin_disabled、security_revoked、not_installed）。
const (
	reasonInjectNotDeclared = "inject_not_declared"         // 清单没有声明 ui:inject:*
	reasonOfficialRequired  = "official_signature_required" // 不是由本构建内嵌官方档案的分发公钥签发
)

// InjectEligibility 是一个插件当前能否以注入方式运行界面，以及不能时的原因。
type InjectEligibility struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"` // Eligible 时为空
}

// InjectEligibility 判定注入资格：插件须处于正常状态（停用、授权到期、安全撤销都不注入）、
// 清单声明了注入权限、安装包由本构建内嵌官方档案的分发公钥签发。读包失败按错误返回；
// 不是官方签名不影响插件的其余能力。安装包按摘要缓存（P14），每次只重新取安装状态与授权。
func (m *Manager) InjectEligibility(ctx context.Context, pluginID string) (InjectEligibility, error) {
	f, a, _, err := m.inspect(ctx, pluginID, true)
	if err != nil {
		return InjectEligibility{}, err
	}
	if state, reason := classifyPlugin(f); state != DriverActive {
		return InjectEligibility{Reason: reason}, nil
	}
	if !declaresInject(a.Manifest) {
		return InjectEligibility{Reason: reasonInjectNotDeclared}, nil
	}
	if !m.officialSigned(a) {
		return InjectEligibility{Reason: reasonOfficialRequired}, nil
	}
	return InjectEligibility{Eligible: true}, nil
}

// PluginInjectEligibility 是一个声明了注入权限的已安装插件的注入资格，后台已安装列表据此展示不注入的原因。
type PluginInjectEligibility struct {
	PluginID string `json:"plugin_id"`
	InjectEligibility
}

// InjectEligibilities 列出所有声明了注入权限（ui:inject:*）的已安装插件的注入资格；没声明注入、已卸载、
// 安装包读不出来的插件不列出。安装包按摘要缓存。
func (m *Manager) InjectEligibilities(ctx context.Context) ([]PluginInjectEligibility, error) {
	ids, err := m.repo.installedIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := []PluginInjectEligibility{}
	for _, id := range ids {
		f, a, _, err := m.inspect(ctx, id, true)
		if errors.Is(err, errPackageUnreadable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !f.Installed || !f.PackageOK || !declaresInject(a.Manifest) {
			continue
		}
		e, err := m.InjectEligibility(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, PluginInjectEligibility{PluginID: id, InjectEligibility: e})
	}
	return out, nil
}

// officialSigned 报告已验签的安装包是否为官方签名；不是文件安装包存储（测试替身）时一律不是。
func (m *Manager) officialSigned(a port.Artifact) bool {
	p, ok := m.packages.(*FilePackages)
	return ok && p.officialSigned(a.Descriptor)
}
