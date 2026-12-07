package plugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	mc "github.com/NovaWorks/zcard-next/server/internal/platform/marketcontract"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
	"github.com/go-kratos/kratos/v3/errors"
	"golang.org/x/mod/semver"
)

// 获取意向：后台“购买 / 续费 / 试用 / 免费安装”确认后留下的持久记录（设计第 2、4、5 节）。
// 存在 plugin_market 分组的 acquisitions 设置键里，与绑定状态同用 repo.marketMu；不新增表。
// 状态只由签名许可与本地安装结果推进；结账小窗回传的订单号只作展示（裁定 R7）。

// 意向阶段。
const (
	acqAwaitingPayment   = "awaiting_payment"   // 等待付款（含等待绑定、等待签名许可同步）
	acqInstalling        = "installing"         // 许可已到（或免费），正在下载安装启用
	acqEnabled           = "enabled"            // 已启用，完成
	acqNeedsConfirmation = "needs_confirmation" // 待管理员重新确认，不自动换版本（决定 3）
	acqFailed            = "failed"             // 失败，可重试
	acqExpired           = "expired"            // 超过 24 小时
)

const (
	acquisitionKey       = "acquisitions"
	acquisitionLifetime  = 24 * time.Hour
	acquisitionRetention = 24 * time.Hour // 过期后再留一天供查看，之后清理
	maxAcquisitions      = 32
	maxAcquisitionOrders = 16
	// acquisitionMaxBackoff 是瞬时故障退避的上限（终审 F1）。
	acquisitionMaxBackoff = 5 * time.Minute
)

var (
	acquisitionIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	orderIDPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	scopePattern         = regexp.MustCompile(`^[a-z0-9:*._-]{1,128}$`)
)

type acquisition struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	PluginID       string   `json:"pluginId"`
	Version        string   `json:"version"`
	Digest         string   `json:"digest"`
	ApprovedScopes []string `json:"approvedScopes"`
	Free           bool     `json:"free"`
	PriceRevision  string   `json:"priceRevision,omitempty"`
	Nonce          string   `json:"nonce,omitempty"`
	Origin         string   `json:"origin"`
	ReturnOrigin   string   `json:"returnOrigin,omitempty"`
	Phase          string   `json:"phase"`
	Reason         string   `json:"reason,omitempty"`
	NewerVersion   string   `json:"newerVersion,omitempty"`
	OrderIDs       []string `json:"orderIds,omitempty"`
	// Unconfirmed 表示未绑定时发起的“仅绑定”意向（裁定 R29，两段式；字段名沿用 R19 以兼容已存记录）：
	// 小窗只做登录与绑定；绑定后不等许可，只解析锁定版本的摘要与权限（RequiredScopes，仅作展示）
	// 并停在待确认，永不进入付款、安装或启用。管理员确认后另建带摘要与权限的意向付款。
	Unconfirmed    bool     `json:"unconfirmed,omitempty"`
	RequiredScopes []string `json:"requiredScopes,omitempty"`
	// PairRequestID 是本意向发起的配对的请求编号；只有它才自动二次确认（裁定 R3）。
	PairRequestID string `json:"pairRequestId,omitempty"`
	// LicenseRevision 是创建时已有的许可修订号，用来区分“付款后签发的新许可”与旧许可。
	LicenseRevision string `json:"licenseRevision,omitempty"`
	// RetryAt、Attempts 是瞬时故障（网络、5xx、408、429）后的退避：RetryAt 之前推进不再拉目录与下载（终审 F1）。
	RetryAt           int64  `json:"retryAt,omitempty"`
	Attempts          int    `json:"attempts,omitempty"`
	InitiatorID       uint64 `json:"initiatorId"`
	CreatedAt         int64  `json:"createdAt"`
	ExpiresAt         int64  `json:"expiresAt"`
	UpdatedAt         int64  `json:"updatedAt"`
	ImportOperationID string `json:"importOperationId"`
	EnableOperationID string `json:"enableOperationId"`
}

// acquisitionRequest 是创建接口的请求体。
type acquisitionRequest struct {
	PluginID       string   `json:"pluginId"`
	Version        string   `json:"version"`
	Digest         string   `json:"digest"`
	ApprovedScopes []string `json:"approvedScopes"`
	PriceRevision  string   `json:"priceRevision,omitempty"`
	ReturnOrigin   string   `json:"returnOrigin"`
	Kind           string   `json:"kind"`
}

// acquisitionRetry 是重试接口的请求体（可为空）；orderId 是结账小窗回传的市场订单号，只作展示。
type acquisitionRetry struct {
	OrderID string `json:"orderId,omitempty"`
	// PopupClosed 表示后台发现结账小窗已关闭：只核对一次（等待付款时允许越过 sync 节流），
	// 不把失败或待确认的意向当作“重试”重置（终审 F2）。
	PopupClosed bool `json:"popupClosed,omitempty"`
}

// acquisitionView 是进度接口的响应；不含配对码与随机数。
type acquisitionView struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	PluginID       string   `json:"pluginId"`
	Version        string   `json:"version"`
	Digest         string   `json:"digest"`
	ApprovedScopes []string `json:"approvedScopes"`
	Free           bool     `json:"free"`
	PriceRevision  string   `json:"priceRevision,omitempty"`
	Phase          string   `json:"phase"`
	Reason         string   `json:"reason,omitempty"`
	NewerVersion   string   `json:"newerVersion,omitempty"`
	OrderIDs       []string `json:"orderIds"`
	CreatedAt      int64    `json:"createdAt"`
	ExpiresAt      int64    `json:"expiresAt"`
	UpdatedAt      int64    `json:"updatedAt"`
	// RequiredScopes 是未确认权限的意向在绑定后从签名目录解析出的该版本权限，只作展示（裁定 R19）。
	RequiredScopes []string `json:"requiredScopes,omitempty"`
	// BindOnly 表示未绑定时发起的“仅绑定”意向（裁定 R29）：小窗只做登录与绑定，绑定后停在待确认，永不付款或安装。
	BindOnly     bool   `json:"bindOnly,omitempty"`
	BindingState string `json:"bindingState,omitempty"`
	AccountName  string `json:"accountName,omitempty"`
}

// acquisitionCreated 是创建接口的响应；配对码只出现在这里的 checkoutUrl 片段里。
type acquisitionCreated struct {
	Acquisition acquisitionView `json:"acquisition"`
	CheckoutURL string          `json:"checkoutUrl,omitempty"`
	// Owned 为真表示锁定版本已有有效许可，不需要结账，已直接进入安装。
	Owned bool   `json:"owned,omitempty"`
	Nonce string `json:"nonce,omitempty"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}

// newOperationID 生成 operationPattern 要求的 UUIDv4。
func newOperationID() (string, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	v := hex.EncodeToString(b[:])
	return v[:8] + "-" + v[8:12] + "-" + v[12:16] + "-" + v[16:20] + "-" + v[20:], nil
}

// returnOrigin 只接受恰好 scheme://host[:port] 的小写来源。
func returnOrigin(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && len(raw) <= 256 && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery && u.Opaque == "" && raw == strings.ToLower(raw) && u.String() == raw
}

// syncMode 决定推进时是否向市场 sync：市场的绑定接口按 60 秒窗口限流（全局与每 IP），不能每次查进度都打。
type syncMode int

const (
	syncThrottled syncMode = iota // 距上次落库的同步不足 syncEvery 就不 sync
	syncForce                     // 刚收到新的订单号信号：立即 sync 一次（信号本身不改状态）
	syncSkip                      // 后台循环刚 sync 过：除非本轮刚完成绑定，否则不再 sync
)

// acquisitionWorkTimeout 是一次推进（同步、下载、导入、启用）的独立时限，不随请求取消。
const acquisitionWorkTimeout = 2 * time.Minute

// detached 让推进不受请求取消或 25 秒请求时限影响：关掉对话框、两个标签页排队，都不会把可恢复的意向打成失败。
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), acquisitionWorkTimeout)
}

func (s *AdminPluginService) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// ---- 绑定与许可的只读辅助 ----

// pendingPairID 返回当前待定配对的请求编号；已绑定或没有配对时为空。
func (m *Manager) pendingPairID(ctx context.Context) (string, error) {
	m.repo.marketMu.Lock()
	defer m.repo.marketMu.Unlock()
	v, e := m.repo.readMarket(ctx)
	if e != nil {
		return "", e
	}
	id, e := m.bindingIdentity()
	if e != nil {
		return "", e
	}
	b, e := m.openBinding(v, id)
	if e != nil || b.Credential.Token != "" {
		return "", e
	}
	return b.Pair.PairID, nil
}

// acquisitionLicense 用锁定的插件、版本、摘要核对签名许可，并返回当前许可修订号。
func (m *Manager) acquisitionLicense(a acquisition) (pl.Reason, string) {
	m.coordinator.mu.Lock()
	defer m.coordinator.mu.Unlock()
	reason := m.licenseReason(port.Artifact{Manifest: pc.Manifest{ID: a.PluginID, Version: a.Version, Entitlement: pc.Entitlement{Mode: "paid"}}, Descriptor: pc.ArtifactDescriptor{ArchiveSHA256: a.Digest}})
	revision := ""
	if p := m.licensing; p != nil && p.ready {
		if env, ok := p.state.Licenses[p.issuer+"/"+p.instanceID+"/"+a.PluginID]; ok {
			revision = env.License.Revision
		}
	}
	return reason, revision
}

// lockedEntry 在已验签目录里找锁定的版本，并给出同插件可用的更高版本（供“待确认”展示）。
func (s *AdminPluginService) lockedEntry(ctx context.Context, origin string, a acquisition) (*mc.Entry, string, error) {
	env, e := s.catalog(ctx, origin)
	if e != nil {
		return nil, "", e
	}
	host := s.manager.packages.(*FilePackages).host
	var selected *mc.Entry
	newer := ""
	for _, entry := range env.Catalog.Entries {
		if entry.Descriptor.PluginID != a.PluginID {
			continue
		}
		if _, e := pc.CheckCompatibility(entry.Manifest, host); e != nil {
			continue
		}
		// 摘要为空（未确认权限的意向首次解析）时只按版本号匹配。
		if entry.Descriptor.Version == a.Version && (a.Digest == "" || entry.Descriptor.ArchiveSHA256 == a.Digest) {
			selected = &entry
			continue
		}
		if semver.Compare("v"+entry.Descriptor.Version, "v"+a.Version) > 0 && (newer == "" || semver.Compare("v"+entry.Descriptor.Version, "v"+newer) > 0) {
			newer = entry.Descriptor.Version
		}
	}
	return selected, newer, nil
}

// ---- 接口 ----

func (s *AdminPluginService) createAcquisition(ctx context.Context, in acquisitionRequest, actor port.Actor) (acquisitionCreated, error) {
	bad := func(msg string) (acquisitionCreated, error) {
		return acquisitionCreated{}, errors.BadRequest("plugin.INVALID_ACQUISITION", msg)
	}
	// 不带摘要表示未确认权限的意向：只允许未绑定实例的购买或试用，且不能带权限（裁定 R19、R29）。
	unconfirmed := in.Digest == ""
	if len(in.PluginID) > 64 || !pluginIDPattern.MatchString(in.PluginID) || len(in.Version) > 64 || !semver.IsValid("v"+in.Version) || (!unconfirmed && !digestPattern.MatchString(in.Digest)) {
		return bad("插件、版本或摘要格式不正确")
	}
	if unconfirmed && (len(in.ApprovedScopes) != 0 || (in.Kind != "purchase" && in.Kind != "trial")) {
		return bad("不带摘要的意向只能是购买或试用，且不能带权限")
	}
	if len(in.ApprovedScopes) > 64 || slices.ContainsFunc(in.ApprovedScopes, func(v string) bool { return !scopePattern.MatchString(v) }) {
		return bad("批准的权限格式不正确")
	}
	if in.Kind != "purchase" && in.Kind != "renew" && in.Kind != "trial" {
		return bad("类型只能是购买、续费或试用")
	}
	if !returnOrigin(in.ReturnOrigin) {
		return bad("后台来源必须是不含路径的地址")
	}
	if !actor.InstanceAdmin || actor.SubsiteID != 0 || actor.AdminID == 0 {
		return acquisitionCreated{}, errors.Forbidden("plugin.INSTANCE_ADMIN_REQUIRED", "此操作需要主站实例管理员")
	}
	m := s.manager
	s.acquisitionMu.Lock()
	defer s.acquisitionMu.Unlock()
	origin, e := m.repo.marketOrigin(ctx)
	if e != nil {
		return acquisitionCreated{}, e
	}
	if origin == "" {
		return bad("请先配置插件市场地址")
	}
	instanceID, e := m.bindingIdentity()
	if e != nil {
		return acquisitionCreated{}, errors.New(503, "plugin.LICENSING_UNAVAILABLE", "授权模块尚未初始化")
	}
	binding, e := m.bindingStatus(ctx)
	if e != nil {
		return acquisitionCreated{}, e
	}
	if binding.State == "pair_expired" {
		// 已过期的配对只剩本地残留，清掉后按未绑定处理。
		if binding, e = m.bindingOperation(ctx, bindingAction{Action: "cancel"}, actor); e != nil {
			return acquisitionCreated{}, errors.BadRequest("plugin.BINDING_FAILED", e.Error())
		}
	}
	if unconfirmed && binding.State != "unbound" {
		if binding.State != "bound" {
			return acquisitionCreated{}, errors.Conflict("plugin.BINDING_PENDING", "市场绑定有未完成的操作，请先在绑定面板完成或取消")
		}
		return bad("已绑定的实例必须带版本摘要与批准的权限")
	}
	var entry *mc.Entry
	if !unconfirmed {
		if entry, _, e = s.lockedEntry(ctx, origin, acquisition{PluginID: in.PluginID, Version: in.Version, Digest: in.Digest}); e != nil {
			return acquisitionCreated{}, errors.New(503, "plugin.MARKET_UNAVAILABLE", "市场目录不可用或校验失败")
		}
	}
	free := false
	switch {
	case entry != nil:
		// 已签名目录里有这个版本：批准的权限必须与清单完全相等。
		if !sameScopes(in.ApprovedScopes, entry.Manifest.Scopes) {
			return acquisitionCreated{}, errors.Conflict("plugin.ACQUISITION_SCOPES_MISMATCH", "批准的权限与该版本声明不一致，请刷新后重新确认")
		}
		free = entry.Manifest.Entitlement.Mode == "free"
	case binding.State == "unbound":
		// 未绑定时只能读免费目录：付费版本的摘要与权限要绑定后才能从签名付费目录解析，见下方“仅绑定”。
	default:
		return acquisitionCreated{}, errors.Conflict("plugin.MARKET_VERSION_WITHDRAWN", "版本已撤回或目录已更新，请刷新")
	}
	// 两段式（裁定 R29）：未绑定实例的付费意向一律“仅绑定”，管理员看到真实权限并确认之前不进入付款。
	bindOnly := !free && binding.State == "unbound"
	if !free {
		if binding.State != "bound" && binding.State != "unbound" {
			return acquisitionCreated{}, errors.Conflict("plugin.BINDING_PENDING", "市场绑定有未完成的操作，请先在绑定面板完成或取消")
		}
		// 仅绑定意向不付款，不需要价格修订号（确认权限后的付款意向再核对价格）。
		if n, e := strconv.ParseUint(in.PriceRevision, 10, 64); !bindOnly && (e != nil || n == 0 || strconv.FormatUint(n, 10) != in.PriceRevision) {
			return bad("价格修订号格式不正确")
		}
	}
	now := s.clock()
	a := acquisition{Kind: in.Kind, PluginID: in.PluginID, Version: in.Version, Digest: in.Digest, ApprovedScopes: slices.Clone(in.ApprovedScopes), Free: free, Origin: origin, Phase: acqAwaitingPayment, Unconfirmed: bindOnly, InitiatorID: actor.AdminID, CreatedAt: now.Unix(), ExpiresAt: now.Add(acquisitionLifetime).Unix(), UpdatedAt: now.Unix()}
	if a.ApprovedScopes == nil {
		a.ApprovedScopes = []string{}
	}
	switch {
	case free:
		a.Phase = acqInstalling
	case bindOnly:
		a.ReturnOrigin = in.ReturnOrigin
	default:
		a.PriceRevision = in.PriceRevision
		a.ReturnOrigin = in.ReturnOrigin
	}
	for _, target := range []*string{&a.ImportOperationID, &a.EnableOperationID} {
		if *target, e = newOperationID(); e != nil {
			return acquisitionCreated{}, e
		}
	}
	if a.ID, e = randomHex(16); e != nil {
		return acquisitionCreated{}, e
	}
	licenseReason, revision := m.acquisitionLicense(a)
	a.LicenseRevision = revision
	// 已绑定、锁定版本已有有效许可的“购买”不需要再付钱（非买断插件再买等于续费、会真的扣款）。
	owned := !free && in.Kind == "purchase" && binding.State == "bound" && licenseReason == pl.Valid
	if owned {
		a.Phase = acqInstalling
	}
	pairCode := ""
	if !free && !owned {
		if a.Nonce, e = randomHex(16); e != nil {
			return acquisitionCreated{}, e
		}
		if binding.State == "unbound" {
			// 实例未绑定：按现有流程申请配对码，记下请求编号；配对码只放进本次响应。
			view, e := m.bindingOperation(ctx, bindingAction{Action: "start"}, actor)
			if e != nil {
				return acquisitionCreated{}, errors.BadRequest("plugin.BINDING_FAILED", e.Error())
			}
			if a.PairRequestID, e = m.pendingPairID(ctx); e != nil || a.PairRequestID == "" || view.UserCode == "" {
				return acquisitionCreated{}, errors.New(503, "plugin.BINDING_FAILED", "市场配对未就绪，请重试")
			}
			pairCode = view.UserCode
		}
	}
	if e = m.repo.putAcquisition(ctx, a, now); e != nil {
		return acquisitionCreated{}, e
	}
	m.repo.auditAcquisition(ctx, actor, "plugin.acquisition_create", a)
	out := acquisitionCreated{Owned: owned}
	if free || owned {
		// 免费或已拥有：不需要结账，直接进入流水线。
		work, cancel := detached(ctx)
		a = s.advanceLocked(work, a, syncThrottled)
		cancel()
	} else {
		q := url.Values{"plugin": {a.PluginID}, "instance": {instanceID}, "revision": {a.PriceRevision}, "intent": {a.ID}, "return": {a.ReturnOrigin}, "nonce": {a.Nonce}}
		if a.Kind == "trial" {
			q.Set("trial", "1") // 试用走同一结账小窗（裁定 R20）
		}
		if bindOnly {
			// 仅绑定小窗：不带价格修订、随机数与试用标记，结账页据 bind=1 只做登录与配对批准，不渲染付款区。
			// 随机数仍在响应里返回，供后台建立小窗会话；小窗不知道它，因此也发不出“已付款”信号。
			q = url.Values{"plugin": {a.PluginID}, "instance": {instanceID}, "intent": {a.ID}, "return": {a.ReturnOrigin}, "bind": {"1"}}
		}
		out.CheckoutURL = origin + "/checkout?" + q.Encode()
		if pairCode != "" {
			out.CheckoutURL += "#pair=" + url.QueryEscape(pairCode)
		}
		out.Nonce = a.Nonce
	}
	out.Acquisition = s.acquisitionView(ctx, a)
	return out, nil
}

// acquisitionProgress 推进一次并返回进度。
func (s *AdminPluginService) acquisitionProgress(ctx context.Context, id string) (acquisitionView, error) {
	if !acquisitionIDPattern.MatchString(id) {
		return acquisitionView{}, errors.BadRequest("plugin.INVALID_ACQUISITION", "意向编号格式不正确")
	}
	ctx, cancel := detached(ctx)
	defer cancel()
	if !s.acquisitionMu.TryLock() {
		// 另一个请求或后台循环正在推进：直接返回已保存的进度，不排队。
		a, e := s.manager.repo.getAcquisition(ctx, id)
		if e != nil {
			return acquisitionView{}, e
		}
		return s.acquisitionView(ctx, a), nil
	}
	defer s.acquisitionMu.Unlock()
	a, e := s.manager.repo.getAcquisition(ctx, id)
	if e != nil {
		return acquisitionView{}, e
	}
	return s.acquisitionView(ctx, s.advanceLocked(ctx, a, syncThrottled)), nil
}

// retryAcquisition 记录可选的订单号（只作展示），失败或待确认的意向换新操作编号后重新核对，再推进一次。
func (s *AdminPluginService) retryAcquisition(ctx context.Context, id string, in acquisitionRetry, actor port.Actor) (acquisitionView, error) {
	if !acquisitionIDPattern.MatchString(id) || (in.OrderID != "" && !orderIDPattern.MatchString(in.OrderID)) {
		return acquisitionView{}, errors.BadRequest("plugin.INVALID_ACQUISITION", "意向编号或订单号格式不正确")
	}
	ctx, cancel := detached(ctx)
	defer cancel()
	s.acquisitionMu.Lock()
	defer s.acquisitionMu.Unlock()
	a, e := s.manager.repo.getAcquisition(ctx, id)
	if e != nil {
		return acquisitionView{}, e
	}
	mode := syncThrottled
	newOrder := in.OrderID != "" && !slices.Contains(a.OrderIDs, in.OrderID) && len(a.OrderIDs) < maxAcquisitionOrders
	if newOrder {
		a.OrderIDs = append(a.OrderIDs, in.OrderID)
		mode = syncForce
	}
	if in.PopupClosed {
		// 小窗关闭：等待付款时立即核对一次（另一个窗口可能已付款）；其他阶段原样推进，不当作重试。
		if a.Phase == acqAwaitingPayment {
			mode = syncForce
		}
		if newOrder {
			if e = s.manager.repo.putAcquisition(ctx, a, s.clock()); e != nil {
				return acquisitionView{}, e
			}
		}
		return s.acquisitionView(ctx, s.advanceLocked(ctx, a, mode)), nil
	}
	if a.Phase == acqFailed && (a.Reason == "pair_expired" || a.Reason == "market_changed") {
		// 沿用旧配对请求或旧市场地址必然再次失败：必须回到目录重新发起购买（终审 F4）。
		return acquisitionView{}, errors.Conflict("plugin.ACQUISITION_RESTART_REQUIRED", "市场配对已过期或市场地址已变更，请重新发起购买")
	}
	if (a.Phase == acqFailed || a.Phase == acqNeedsConfirmation) && s.clock().Unix() < a.ExpiresAt {
		a.Phase, a.Reason, a.NewerVersion, a.RetryAt, a.Attempts = acqAwaitingPayment, "", "", 0, 0
		if a.Free {
			a.Phase = acqInstalling
		}
		for _, target := range []*string{&a.ImportOperationID, &a.EnableOperationID} {
			if *target, e = newOperationID(); e != nil {
				return acquisitionView{}, e
			}
		}
	}
	a.UpdatedAt = s.clock().Unix()
	if e = s.manager.repo.putAcquisition(ctx, a, s.clock()); e != nil {
		return acquisitionView{}, e
	}
	s.manager.repo.auditAcquisition(ctx, actor, "plugin.acquisition_retry", a)
	return s.acquisitionView(ctx, s.advanceLocked(ctx, a, mode)), nil
}

// listAcquisitions 列出保留期内的意向（新的在前），供关掉页面再打开时恢复进度；不推进。
func (s *AdminPluginService) listAcquisitions(ctx context.Context) ([]acquisitionView, error) {
	s.manager.repo.marketMu.Lock()
	items, e := s.manager.repo.readAcquisitions(ctx)
	s.manager.repo.marketMu.Unlock()
	if e != nil {
		return nil, e
	}
	binding, _ := s.manager.bindingStatus(ctx)
	out := []acquisitionView{}
	now := s.clock().Unix()
	for i := len(items) - 1; i >= 0; i-- {
		a := items[i]
		if now >= a.ExpiresAt+int64(acquisitionRetention/time.Second) {
			continue
		}
		if now >= a.ExpiresAt && a.Phase != acqEnabled {
			a.Phase = acqExpired
		}
		out = append(out, viewAcquisition(a, binding))
	}
	return out, nil
}

// advanceAcquisitions 由授权同步循环在每轮同步之后调用，推进所有进行中的意向。
func (s *AdminPluginService) advanceAcquisitions(ctx context.Context) {
	s.manager.repo.marketMu.Lock()
	items, e := s.manager.repo.readAcquisitions(ctx)
	s.manager.repo.marketMu.Unlock()
	if e != nil {
		return
	}
	for _, it := range items {
		if acquisitionTerminal(it.Phase) || ctx.Err() != nil {
			continue
		}
		s.acquisitionMu.Lock()
		if a, e := s.manager.repo.getAcquisition(ctx, it.ID); e == nil {
			s.advanceLocked(ctx, a, syncSkip)
		}
		s.acquisitionMu.Unlock()
	}
}

func (s *AdminPluginService) acquisitionView(ctx context.Context, a acquisition) acquisitionView {
	binding, _ := s.manager.bindingStatus(ctx)
	return viewAcquisition(a, binding)
}

func viewAcquisition(a acquisition, binding bindingView) acquisitionView {
	out := acquisitionView{ID: a.ID, Kind: a.Kind, PluginID: a.PluginID, Version: a.Version, Digest: a.Digest, ApprovedScopes: a.ApprovedScopes, Free: a.Free, PriceRevision: a.PriceRevision, Phase: a.Phase, Reason: a.Reason, NewerVersion: a.NewerVersion, OrderIDs: a.OrderIDs, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt, UpdatedAt: a.UpdatedAt, RequiredScopes: a.RequiredScopes, BindOnly: a.Unconfirmed, BindingState: binding.State}
	if out.OrderIDs == nil {
		out.OrderIDs = []string{}
	}
	if binding.State == "bound" {
		out.AccountName = binding.AccountName
	}
	return out
}

// ---- 流水线 ----

// advanceLocked 推进一条意向并保存结果；调用方持有 acquisitionMu。网络或瞬时故障只留待下一轮，不改阶段。
func (s *AdminPluginService) advanceLocked(ctx context.Context, a acquisition, mode syncMode) acquisition {
	before := a
	now := s.clock()
	switch {
	case a.Phase == acqEnabled || a.Phase == acqExpired:
	case now.Unix() >= a.ExpiresAt:
		a.Phase = acqExpired
	case a.Phase == acqFailed || a.Phase == acqNeedsConfirmation:
		// 只由重试重新核对。
	default:
		s.step(ctx, &a, mode)
	}
	if a.Phase == before.Phase && a.Reason == before.Reason && a.NewerVersion == before.NewerVersion && a.ImportOperationID == before.ImportOperationID && a.EnableOperationID == before.EnableOperationID && a.RetryAt == before.RetryAt && a.Attempts == before.Attempts {
		return a
	}
	a.UpdatedAt = now.Unix()
	if e := s.manager.repo.putAcquisition(ctx, a, now); e != nil {
		return before
	}
	if a.Phase != before.Phase && acquisitionTerminal(a.Phase) {
		// 后台以系统身份推进，审计元数据带上意向发起人。
		s.manager.repo.auditAcquisition(ctx, LocalActor(), "plugin.acquisition_"+a.Phase, a)
	}
	return a
}

func (s *AdminPluginService) step(ctx context.Context, a *acquisition, mode syncMode) {
	m := s.manager
	now := s.clock()
	// 阶段变化（含完成）时清零退避。
	stop := func(phase, reason string) { a.Phase, a.Reason, a.RetryAt, a.Attempts = phase, reason, 0, 0 }
	// transient 记一次瞬时故障并安排下次尝试；在此之前查进度与后台循环都不再拉目录、不再下载。
	transient := func() {
		a.Reason = "market_unavailable"
		a.Attempts++
		a.RetryAt = now.Add(acquisitionBackoff(a.Attempts)).Unix()
	}
	origin, e := m.repo.marketOrigin(ctx)
	if e != nil {
		return
	}
	if origin != a.Origin {
		stop(acqFailed, "market_changed")
		return
	}
	if a.Unconfirmed {
		// 仅绑定意向（裁定 R29）：本意向的配对自动确认后不等许可，只解析锁定版本的摘要与权限供展示，
		// 然后一律停下等管理员确认；这条分支在任何下载、安装、启用之前返回。
		if _, _, ok := s.ensureBound(ctx, a, stop); !ok {
			return
		}
		if a.RetryAt > now.Unix() {
			return
		}
		entry, newer, e := s.lockedEntry(ctx, origin, *a)
		if e != nil {
			transient()
			return
		}
		a.NewerVersion = newer
		if entry == nil {
			stop(acqNeedsConfirmation, "version_withdrawn")
			return
		}
		a.Digest = entry.Descriptor.ArchiveSHA256
		a.RequiredScopes = append([]string{}, entry.Manifest.Scopes...)
		stop(acqNeedsConfirmation, "scopes_unconfirmed")
		return
	}
	if !a.Free && !s.licensed(ctx, a, mode, stop) {
		return
	}
	if a.RetryAt > now.Unix() {
		return // 退避中：保持阶段与 market_unavailable 提示
	}
	if a.Phase != acqInstalling {
		a.RetryAt, a.Attempts = 0, 0
	}
	a.Phase, a.Reason = acqInstalling, ""
	st, e := m.Status(ctx, a.PluginID)
	if e != nil || st.State.ReconciliationPending {
		return
	}
	installed := st.State.DesiredGeneration > 0 && !st.Uninstalled
	if !installed || st.DesiredDigest != a.Digest {
		entry, newer, e := s.lockedEntry(ctx, origin, *a)
		if e != nil {
			transient()
			return
		}
		a.NewerVersion = newer
		if entry == nil {
			stop(acqNeedsConfirmation, "version_withdrawn")
			return
		}
		if !sameScopes(a.ApprovedScopes, entry.Manifest.Scopes) {
			stop(acqNeedsConfirmation, "scopes_changed")
			return
		}
		action := "import"
		if installed {
			action = "upgrade"
		}
		cmd := Command{OperationID: a.ImportOperationID, PluginID: a.PluginID, Action: action, TargetDigest: a.Digest, ExpectedGeneration: st.State.DesiredGeneration, ApprovedScopes: a.ApprovedScopes, Actor: LocalActor(), ConfirmPaid: !a.Free}
		if _, _, e = s.installFromMarket(ctx, origin, a.Version, cmd, false); e != nil {
			// 失败的操作记录是终态，重试时必须换新编号。
			if id, err := newOperationID(); err == nil {
				a.ImportOperationID = id
			}
			switch errors.Reason(e) {
			case "plugin.MARKET_VERSION_WITHDRAWN":
				stop(acqNeedsConfirmation, "version_withdrawn")
			case "plugin.MARKET_DOWNGRADE":
				stop(acqNeedsConfirmation, "downgrade")
			case "plugin.MARKET_ARTIFACT_INVALID":
				// 摘要或大小不符、市场拒绝下载（401/403/404）、路径非法：重试不会变好，直接失败并给出原因。
				stop(acqFailed, "download_failed")
			case "plugin.MARKET_UNAVAILABLE", "plugin.MARKET_CHANGED", "plugin.MARKET_DOWNLOAD_FAILED":
				transient() // 瞬时：退避后再试
			default:
				if ctx.Err() != nil {
					transient()
					return
				}
				stop(acqFailed, acquisitionFailure(e))
			}
			return
		}
		a.RetryAt, a.Attempts = 0, 0 // 下载安装成功：清零退避
		if st, e = m.Status(ctx, a.PluginID); e != nil || st.State.ReconciliationPending {
			return
		}
	}
	if st.DesiredDigest != a.Digest {
		stop(acqNeedsConfirmation, "state_changed")
		return
	}
	if !st.State.DesiredEnabled {
		// 启用前再按已装工件的签名清单核对权限：必须与购买前批准的一组完全相同。
		artifact, reader, e := m.packages.Open(ctx, a.Digest)
		if e != nil {
			stop(acqFailed, "artifact_unavailable")
			return
		}
		_ = reader.Close()
		if !sameScopes(a.ApprovedScopes, artifact.Manifest.Scopes) {
			stop(acqNeedsConfirmation, "scopes_changed")
			return
		}
		cmd := Command{OperationID: a.EnableOperationID, PluginID: a.PluginID, Action: "enable", TargetDigest: a.Digest, ExpectedGeneration: st.State.DesiredGeneration, ApprovedScopes: a.ApprovedScopes, Actor: LocalActor(), ConfirmPaid: !a.Free}
		if _, e = m.Operate(ctx, cmd); e != nil {
			if id, err := newOperationID(); err == nil {
				a.EnableOperationID = id
			}
			var ce *pc.Error
			if (stderrors.As(e, &ce) && ce.Code == pc.Conflict) || ctx.Err() != nil {
				return // 导入与启用之间代次变化、待对账或超时：下一轮换新编号再试
			}
			stop(acqFailed, acquisitionFailure(e))
			return
		}
		if st, e = m.Status(ctx, a.PluginID); e != nil || !st.State.DesiredEnabled {
			return
		}
	}
	stop(acqEnabled, "")
}

// licensed 处理付费意向的绑定与许可：本意向发起的配对自动确认，绑定后同步一次，
// 只有锁定版本的签名许可有效才返回真。
func (s *AdminPluginService) licensed(ctx context.Context, a *acquisition, mode syncMode, stop func(phase, reason string)) bool {
	m := s.manager
	binding, justBound, ok := s.ensureBound(ctx, a, stop)
	if !ok {
		return false
	}
	if justBound {
		binding.LastSync, mode = 0, syncForce // 刚绑定：立即同步一次
	}
	stale := time.Since(time.Unix(binding.LastSync, 0)) >= s.syncEvery
	if mode == syncForce || (mode == syncThrottled && stale) {
		_, _ = m.bindingOperation(ctx, bindingAction{Action: "sync"}, LocalActor())
	}
	reason, revision := m.acquisitionLicense(*a)
	fresh := revision != "" && revision != a.LicenseRevision
	switch {
	case reason == pl.SafetyRevoked:
		stop(acqNeedsConfirmation, "security_revoked")
		return false
	case reason == pl.Incompatible && fresh:
		stop(acqNeedsConfirmation, "version_out_of_range")
		return false
	case reason != pl.Valid:
		return false
	case a.Kind != "purchase" && !fresh:
		return false // 续费、试用要等付款后签发的新许可，不能拿旧许可当完成
	}
	return true
}

// ensureBound 让实例处于已绑定状态：未绑定时只推进本意向发起的配对（轮询、批准后自动确认，裁定 R3）。
// 返回当前绑定视图、本轮是否刚完成绑定、是否已绑定。
func (s *AdminPluginService) ensureBound(ctx context.Context, a *acquisition, stop func(phase, reason string)) (bindingView, bool, bool) {
	m := s.manager
	binding, e := m.bindingStatus(ctx)
	if e != nil {
		return binding, false, false
	}
	if binding.State == "bound" {
		return binding, false, true
	}
	if a.PairRequestID == "" {
		return binding, false, false // 本意向没有发起配对：等管理员在绑定面板处理
	}
	pending, e := m.pendingPairID(ctx)
	if e != nil || pending != a.PairRequestID {
		return binding, false, false // 其他来源的配对一律不自动确认（裁定 R3）
	}
	if binding.State == "pair_expired" {
		stop(acqFailed, "pair_expired")
		return binding, false, false
	}
	account := binding.AccountID
	switch binding.State {
	case "confirming":
		// 上一次自动确认丢了响应：用已轮询到的账户重试确认（绑定接口允许 confirming 状态重试）。
	case "pending", "approved":
		polled, e := m.bindingOperation(ctx, bindingAction{Action: "poll"}, LocalActor())
		if e != nil {
			return binding, false, false
		}
		if polled.State == "pair_expired" {
			stop(acqFailed, "pair_expired")
			return binding, false, false
		}
		if polled.State != "approved" {
			return binding, false, false
		}
		account = polled.AccountID
	default:
		return binding, false, false
	}
	// 管理员点“购买”即视为实例侧同意（决定 1）。
	confirmed, e := m.bindingOperation(ctx, bindingAction{Action: "confirm", AccountID: account, Confirm: true}, LocalActor())
	if e != nil {
		return binding, false, false
	}
	a.PairRequestID = ""
	// 记下绑定到的账户：配对码泄露被绑到别人账户时（裁定 R3），这是事后追查的唯一线索。不记配对码与随机数。
	m.repo.auditAcquisition(ctx, LocalActor(), "plugin.acquisition_pair_confirmed", *a, map[string]any{"account_id": confirmed.AccountID, "account_name": confirmed.AccountName})
	return confirmed, true, true
}

func acquisitionFailure(e error) string {
	if r := errors.Reason(e); r != "" {
		return r
	}
	var ce *pc.Error
	if stderrors.As(e, &ce) {
		return string(ce.Code)
	}
	return "install_failed"
}

// acquisitionBackoff 是第 n 次连续瞬时失败后的等待：60 秒起翻倍，封顶 5 分钟。
func acquisitionBackoff(n int) time.Duration {
	d := time.Minute
	for i := 1; i < n && d < acquisitionMaxBackoff; i++ {
		d *= 2
	}
	return min(d, acquisitionMaxBackoff)
}
