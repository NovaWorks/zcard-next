package plugin

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	pl "github.com/NovaWorks/zcard-next/server/internal/platform/pluginlicense"
)

type DriverState string

const (
	DriverActive     DriverState = "active"     // 所有操作可用
	DriverRestricted DriverState = "restricted" // 只放行受限操作
	DriverBlocked    DriverState = "blocked"    // 完全不执行
)

// 判定原因（DriverView.Reason 与拒绝错误的 Detail）；授权类原因直接取 pl.Reason 的字符串。
const (
	reasonPluginDisabled  = "plugin_disabled"
	reasonSecurityRevoked = "security_revoked"
	reasonIncompatible    = "incompatible"
	reasonPackageMissing  = "package_missing"
	reasonRuntimeFault    = "runtime_fault"
	reasonNotInstalled    = "not_installed"
	reasonNotADriver      = "not_a_driver"
)

type DriverView struct {
	PluginID string        `json:"plugin_id"`
	Version  string        `json:"version"`
	Spec     pc.DriverSpec `json:"spec"`
	State    DriverState   `json:"state"`
	Reason   string        `json:"reason"` // active 时为空
}

// driverFacts 是判定插件状态所需的全部事实，由调用方收集；判定函数本身不访问数据库。
// 名字沿用渠道驱动时期，插件接口等其他能力用同一张判定表。
type driverFacts struct {
	Installed  bool // 安装过且未卸载
	Enabled    bool
	Blocks     []port.BlockReason
	PackageOK  bool // 安装包能打开
	IdentityOK bool // 安装包的身份与权限与记录相符
	IsDriver   bool // 清单声明了 supply.adapter.v1（只有驱动列表、凭据表单用 classifyDriver 时看）
	License    pl.Reason
}

// classifyDriver 是渠道驱动视角的判定：没有声明 supply.adapter.v1 的插件阻断为 not_a_driver。
func classifyDriver(f driverFacts) (DriverState, string) {
	return classify(f, f.IsDriver)
}

// classifyPlugin 不看声明了哪些能力，只按安装、安装包、启停与授权判定；
// 调用方另行核对本次调用的能力（驱动操作看 supply.adapter.v1，插件接口看清单是否声明了该接口）。
// 受限（停用、授权到期）时放行哪些调用由租约按调用决定：驱动只放行查单与回调，接口只放行 webhook。
func classifyPlugin(f driverFacts) (DriverState, string) {
	return classify(f, true)
}

// classify 按状态判定表给出状态与原因；安全撤销优先于其他一切情形。capable 为假时阻断为 not_a_driver。
func classify(f driverFacts, capable bool) (DriverState, string) {
	switch {
	case f.License == pl.SafetyRevoked:
		return DriverBlocked, reasonSecurityRevoked
	case !f.Installed:
		return DriverBlocked, reasonNotInstalled
	case !f.PackageOK || slices.Contains(f.Blocks, port.BlockMissing):
		return DriverBlocked, reasonPackageMissing
	case !f.IdentityOK || slices.Contains(f.Blocks, port.BlockIncompatible) || f.License == pl.Incompatible:
		return DriverBlocked, reasonIncompatible
	case slices.Contains(f.Blocks, port.BlockRuntime):
		return DriverBlocked, reasonRuntimeFault
	case !capable:
		return DriverBlocked, reasonNotADriver
	case !f.Enabled:
		return DriverRestricted, reasonPluginDisabled
	case f.License == pl.Expired || f.License == pl.Revoked || f.License == pl.Missing || f.License == pl.NotYetValid:
		return DriverRestricted, string(f.License)
	case f.License != pl.Valid:
		return DriverBlocked, reasonIncompatible // 未知的授权原因按不兼容处理，失败即关闭
	}
	return DriverActive, ""
}

// driverDenial 把判定结果换成 Invoke 拒绝时的错误；active 返回 nil。
func driverDenial(state DriverState, reason string) error {
	switch {
	case state == DriverActive:
		return nil
	case state == DriverRestricted:
		return contractError(pc.Unavailable, reason)
	case reason == reasonSecurityRevoked:
		return contractError(pc.Forbidden, reason)
	}
	return contractError(pc.Incompatible, reason)
}

// errPackageUnreadable 安装包暂时读不出来（非确定性失败），调用方按暂时不可用处理。
var errPackageUnreadable = contractError(pc.Unavailable, "package unreadable")

// packageGone 报告读安装包的失败是否确定性的：契约错误（含包缺失与验签失败）与文件不存在。
// 上下文已结束，以及其余读取错误（如文件句柄耗尽），都可能下次就恢复，不算。
func packageGone(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ce *pc.Error
	return errors.As(err, &ce) || errors.Is(err, fs.ErrNotExist)
}

// inspectDriver 不持有 coordinator.mu 调用：读安装状态与安装包，只在计算授权时短暂加锁。
// 驱动与受限运行时的准备用它，每次都完整验签读包。
func (m *Manager) inspectDriver(ctx context.Context, id string) (driverFacts, port.Artifact, Status, error) {
	return m.inspect(ctx, id, false)
}

// inspect 同 inspectDriver；cached 为真时安装包按摘要取缓存（界面清单、界面文件、注入资格、接口声明，P14），
// 只有第一次读到某个摘要时验签读包。安装状态与授权每次都重新取。
func (m *Manager) inspect(ctx context.Context, id string, cached bool) (driverFacts, port.Artifact, Status, error) {
	var f driverFacts
	var a port.Artifact
	st, err := m.repo.status(ctx, id)
	if err != nil {
		return f, a, st, err
	}
	f.Installed = st.State.DesiredGeneration > 0 && !st.Uninstalled
	f.Enabled = st.State.DesiredEnabled
	f.Blocks = st.State.BlockReasons
	if !f.Installed {
		return f, a, st, nil
	}
	var opened port.Artifact
	if cached {
		var pkg *cachedPackage
		if pkg, err = m.pkgCache.get(ctx, m.packages, id, st.DesiredDigest); err == nil {
			opened = pkg.artifact
		}
	} else {
		var reader io.ReadCloser
		if opened, reader, err = m.packages.Open(ctx, st.DesiredDigest); err == nil {
			_ = reader.Close()
		}
	}
	if err != nil {
		if e := ctx.Err(); e != nil {
			return f, a, st, e
		}
		if packageGone(ctx, err) {
			return f, a, st, nil
		}
		return f, a, st, errPackageUnreadable
	}
	a = opened
	f.PackageOK = true
	f.IdentityOK = a.Manifest.ID == id && sameScopes(st.ApprovedScopes, a.Manifest.Scopes)
	f.IsDriver = a.Manifest.HasCapability(pc.CapabilitySupplyAdapter)
	m.coordinator.mu.Lock()
	f.License = m.licenseReason(a)
	m.coordinator.mu.Unlock()
	return f, a, st, nil
}

// driverDecisionLocked 用运行时自带的清单与内存里的授权状态判定，持有 coordinator.mu 时调用。
// 运行时是准备成功且已通过安装包校验的，所以安装、包、身份、阻塞原因都按正常处理。
// 不看能力：能力在取租约前由 Invoke / InvokeRoute 核对，这里只给出正常、受限或阻断。
func (m *Manager) driverDecisionLocked(rt port.PreparedRuntime, enabled bool) (DriverState, error) {
	a, ok := rt.(*artifactRuntime)
	if !ok {
		return DriverActive, nil // 测试或自定义适配器没有签名清单
	}
	state, reason := classifyPlugin(driverFacts{Installed: true, Enabled: enabled, PackageOK: true, IdentityOK: true,
		License: m.licenseReason(artifactOf(a))})
	return state, driverDenial(state, reason)
}

func artifactOf(a *artifactRuntime) port.Artifact {
	return port.Artifact{Manifest: a.manifest, Descriptor: pc.ArtifactDescriptor{ArchiveSHA256: a.digest}}
}

// restrictedRuntime 是 Coordinator.restrictedSource：锁外判定，状态允许时为受限操作现场准备运行时。
func (m *Manager) restrictedRuntime(ctx context.Context, id string, restricted bool) (port.PreparedRuntime, uint64, bool, error) {
	f, a, st, err := m.inspectDriver(ctx, id)
	if err != nil {
		return nil, 0, false, err
	}
	state, reason := classifyPlugin(f)
	if state == DriverBlocked || (state == DriverRestricted && !restricted) {
		return nil, 0, false, driverDenial(state, reason)
	}
	if !restricted || m.loader == nil {
		return nil, 0, false, contractError(pc.Unavailable, "runtime unavailable")
	}
	rt, err := m.loader.Prepare(ctx, a)
	if err != nil {
		return nil, 0, false, err
	}
	return rt, st.State.DesiredGeneration, f.Enabled, nil
}

// Invoke 每次调用取一次租约，结束即放。
func (m *Manager) Invoke(ctx context.Context, pluginID string, call pc.Call) (pc.Reply, error) {
	if m.coordinator.readOnly {
		return pc.Reply{}, contractError(pc.Unavailable, "single-process mode required")
	}
	manifest, err := m.invokeManifest(ctx, pluginID)
	if err != nil {
		return pc.Reply{}, err
	}
	if !manifest.HasCapability(call.Capability) {
		return pc.Reply{}, contractError(pc.Incompatible, reasonNotADriver)
	}
	if undeclaredOptional(manifest, call) {
		return pc.Reply{Error: &pc.CallError{Code: pc.CodeNotSupported}}, nil
	}
	l, err := m.coordinator.AcquireFor(ctx, pluginID, call)
	if err != nil {
		return pc.Reply{}, err
	}
	defer l.Release()
	return l.Invoke(ctx, call)
}

// undeclaredOptional 报告该调用是否是清单没有声明的驱动可选操作。
func undeclaredOptional(m pc.Manifest, call pc.Call) bool {
	if call.Capability != pc.CapabilitySupplyAdapter || m.Driver == nil {
		return false
	}
	optional := []string{pc.OpListCategories, pc.OpRefundOrder, pc.OpVerifyCallback}
	return slices.Contains(optional, call.Operation) && !slices.Contains(pc.DriverOperations(*m.Driver), call.Operation)
}

// invokeManifest 先取槽位里运行时的清单（锁内、只读内存），没有时在锁外打开安装包。
func (m *Manager) invokeManifest(ctx context.Context, id string) (pc.Manifest, error) {
	return m.manifestFor(ctx, id, false)
}

// manifestFor 同 invokeManifest；cached 为真时没有槽位就按摘要取缓存的安装包（插件接口用）。
func (m *Manager) manifestFor(ctx context.Context, id string, cached bool) (pc.Manifest, error) {
	c := m.coordinator
	c.mu.Lock()
	var rt port.PreparedRuntime
	if s := c.slots[id]; s != nil {
		rt = s.runtime
	} else if s = c.restricted[id]; s != nil && s.generation == c.observed[id] {
		rt = s.runtime
	}
	c.mu.Unlock()
	if a, ok := rt.(*artifactRuntime); ok {
		return a.manifest, nil
	}
	f, a, _, err := m.inspect(ctx, id, cached)
	if err != nil {
		return pc.Manifest{}, err
	}
	if state, reason := classifyPlugin(f); state == DriverBlocked {
		return pc.Manifest{}, driverDenial(state, reason)
	}
	return a.Manifest, nil
}

// DriverSpec 只看安装、安装包与清单，不看启停与授权：停用或授权到期的驱动仍要能显示凭据表单。
func (m *Manager) DriverSpec(ctx context.Context, pluginID string) (pc.DriverSpec, error) {
	f, a, _, err := m.inspectDriver(ctx, pluginID)
	switch {
	case err != nil:
		return pc.DriverSpec{}, err
	case !f.Installed:
		return pc.DriverSpec{}, driverDenial(DriverBlocked, reasonNotInstalled)
	case !f.PackageOK:
		return pc.DriverSpec{}, driverDenial(DriverBlocked, reasonPackageMissing)
	case !f.IsDriver || a.Manifest.Driver == nil:
		return pc.DriverSpec{}, driverDenial(DriverBlocked, reasonNotADriver)
	}
	return *a.Manifest.Driver, nil
}

// Drivers 列出所有已安装且清单声明了 supply.adapter.v1 的插件。安装包确定缺失的无法确认是否为驱动，
// 只在有渠道引用它时以“阻断、包缺失”列出；暂时读不出来的不列出。
func (m *Manager) Drivers(ctx context.Context) ([]DriverView, error) {
	ids, err := m.repo.installedIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := []DriverView{}
	for _, id := range ids {
		f, a, _, err := m.inspectDriver(ctx, id)
		if errors.Is(err, errPackageUnreadable) {
			continue // 某个插件的包暂时读不出来时只跳过它，与包缺失时一样
		}
		if err != nil {
			return nil, err
		}
		if f.Installed && !f.PackageOK {
			// 包缺失时无法从清单确认是否为驱动；有渠道在用时按驱动列出，让渠道页显示真实原因。
			inUse, err := m.repo.hasDriverConnections(ctx, id)
			if err != nil {
				return nil, err
			}
			if inUse {
				out = append(out, DriverView{PluginID: id, Spec: pc.DriverSpec{Credentials: []pc.CredentialField{}, Optional: []string{}}, State: DriverBlocked, Reason: reasonPackageMissing})
			}
			continue
		}
		if !f.Installed || !f.IsDriver || a.Manifest.Driver == nil {
			continue
		}
		state, reason := classifyDriver(f)
		out = append(out, DriverView{PluginID: id, Version: a.Manifest.Version, Spec: *a.Manifest.Driver, State: state, Reason: reason})
	}
	return out, nil
}
