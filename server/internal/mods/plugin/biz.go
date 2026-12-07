package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	ma "github.com/NovaWorks/zcard-next/server/internal/platform/marketaccount"
	"io"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"sync"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginstorage"
)

var operationPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type Command struct {
	OperationID        string     `json:"operation_id"`
	PluginID           string     `json:"plugin_id"`
	Action             string     `json:"action"`
	TargetDigest       string     `json:"target_digest"`
	ExpectedGeneration uint64     `json:"expected_generation,string"`
	ApprovedScopes     []string   `json:"approved_scopes"`
	Actor              port.Actor `json:"actor"`
	ConfirmPaid        bool       `json:"confirm_paid,omitempty"`
}
type Operation struct {
	Command          Command    `json:"command"`
	TargetGeneration uint64     `json:"target_generation,string"`
	Phase            port.Phase `json:"phase"`
	FailureCode      string     `json:"failure_code"`
}
type Status struct {
	State          port.State `json:"state"`
	DesiredDigest  string     `json:"desired_digest"`
	ObservedDigest string     `json:"observed_digest"`
	ApprovedScopes []string   `json:"approved_scopes"`
	Uninstalled    bool       `json:"uninstalled"`
}
type Manager struct {
	officialProfile *ma.PublicProfile
	repo            *Repo
	packages        port.PackageStore
	loader          port.RuntimeLoader
	coordinator     *Coordinator
	licensing       *licensePolicy
	bindingBox      *crypto.Box
	records         *RecordStore // 插件接口的 host.store 后端
	// settingsReader 给插件接口提供当前设置与敏感值；有数据库时接上设置存储（routeSettings），nil 时设置为空。
	settingsReader SettingsReader
	// pkgCache 按安装包摘要缓存读包结果（界面清单、界面文件、注入资格、接口声明，P14）。
	pkgCache *packageCache
	// settingsMu 串行化设置保存与数据删除（单进程部署）。
	settingsMu sync.Mutex
	// settingsCache 按（行 ID，代次）缓存解密后的设置，键是插件 ID。
	settingsCacheMu sync.Mutex
	settingsCache   map[string]decodedSettings
	settingsGen     uint64 // 每次作废设置缓存加一（持有 settingsCacheMu），作废前开始的读取不写回
	// routeDB 是插件接口占用数据库连接的名额（连接池上限的一半）；没有数据库时为 nil。
	routeDB routeDBGate
	// routeView 缓存插件接口路径上需要查库的判定（没有正常运行时的插件的清单与拒绝原因）。
	routeView *routeView
	// uiView 缓存前台、后台界面清单（uiManifestTTL）。
	uiView *routeView
	// acquisitionWorker 推进获取意向，由后台服务构造时接上；授权同步循环每轮同步后调用。
	acquisitionWorker func(context.Context)
}

func NewManager(repo *Repo, packages port.PackageStore, loader port.RuntimeLoader) *Manager {
	m := &Manager{repo: repo, packages: packages, loader: loader, coordinator: repo.coordinator,
		pkgCache: newPackageCache(), settingsCache: map[string]decodedSettings{}, routeView: newRouteView(routeViewTTL), uiView: newRouteView(uiManifestTTL)}
	if repo.data != nil {
		m.records = NewRecordStore(repo.data)
		m.settingsReader = m.routeSettings
		m.routeDB = newRouteDBGate(repo.data.DB.Stats().MaxOpenConnections)
	}
	repo.coordinator.licenseCheck = m.runtimeLicenseOK
	repo.coordinator.driverDecision = m.driverDecisionLocked
	repo.coordinator.restrictedSource = m.restrictedRuntime
	return m
}
func validateCommand(c Command) error {
	if !operationPattern.MatchString(c.OperationID) || len(c.PluginID) > 64 || !pluginIDPattern.MatchString(c.PluginID) || c.ExpectedGeneration >= math.MaxInt64 {
		return contractError(pc.InvalidContract, "invalid operation identity or generation")
	}
	if (c.Actor.AdminID == 0 && !c.Actor.LocalOperator) || !c.Actor.ScopeVerified || !c.Actor.InstanceAdmin || c.Actor.SubsiteID != 0 {
		return contractError(pc.Forbidden, "instance administrator required")
	}
	switch c.Action {
	case "import", "enable", "upgrade", "rollback":
		if !digestPattern.MatchString(c.TargetDigest) {
			return contractError(pc.InvalidContract, "target digest required")
		}
	case "disable", "uninstall":
		if c.TargetDigest != "" {
			return contractError(pc.InvalidContract, "disable/uninstall has no target digest")
		}
	default:
		return contractError(pc.InvalidContract, "unknown lifecycle action")
	}
	return nil
}
func (m *Manager) Import(ctx context.Context, c Command, descriptor, signature []byte, archive io.Reader) (Operation, error) {
	if m.coordinator.readOnly {
		return Operation{}, contractError(pc.Unavailable, "plugin imports require single-process all mode")
	}
	if err := validateCommand(c); err != nil {
		return Operation{}, err
	}
	if c.Action != "import" && c.Action != "upgrade" && c.Action != "rollback" {
		return Operation{}, contractError(pc.InvalidContract, "upload action must be import, upgrade or rollback")
	}
	if err := m.prunePackages(ctx, c.TargetDigest); err != nil {
		return Operation{}, err
	}
	a, err := m.packages.Stage(ctx, descriptor, signature, archive)
	if err != nil {
		return Operation{}, err
	}
	if a.Manifest.ID != c.PluginID || a.Descriptor.ArchiveSHA256 != c.TargetDigest {
		return Operation{}, contractError(pc.InvalidContract, "import identity mismatch")
	}
	return m.Operate(ctx, c)
}
func commandHash(c Command) string {
	c.ApprovedScopes = slices.Clone(c.ApprovedScopes)
	slices.Sort(c.ApprovedScopes)
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (m *Manager) Operate(ctx context.Context, c Command) (Operation, error) {
	if m.coordinator.readOnly {
		return Operation{}, contractError(pc.Unavailable, "plugin lifecycle requires single-process all mode")
	}
	if err := validateCommand(c); err != nil {
		return Operation{}, err
	}
	cd := m.coordinator
	cd.mu.Lock()
	var closeOld port.PreparedRuntime
	defer func() {
		cd.mu.Unlock()
		if closeOld != nil {
			_ = closeOld.Close()
		}
	}()
	if cd.purging[c.PluginID] {
		return Operation{}, contractError(pc.Conflict, "plugin data is being purged")
	}
	op, existing, err := m.repo.begin(ctx, c, commandHash(c))
	if err != nil {
		return Operation{}, err
	}
	if existing && op.Phase != port.PhasePreparing {
		if op.Phase == port.PhaseReady || op.Phase == port.PhasePublished {
			return m.reconcileLocked(ctx, c.PluginID)
		}
		if op.FailureCode != "" {
			return op, contractError(pc.ErrorCode(op.FailureCode), "previous operation failed")
		}
		return op, nil
	}
	fail := func(e error) (Operation, error) {
		code := pc.Unavailable
		var ce *pc.Error
		if errors.As(e, &ce) {
			code = ce.Code
		}
		op.Phase = port.PhaseFailed
		op.FailureCode = string(code)
		if saveErr := m.repo.fail(ctx, op); saveErr != nil {
			return op, fmt.Errorf("operation failure persistence: %w", saveErr)
		}
		return op, e
	}
	old, err := m.repo.status(ctx, c.PluginID)
	if err != nil {
		return fail(err)
	}
	if old.State.DesiredGeneration != c.ExpectedGeneration || ((cd.pending[c.PluginID] || old.State.ReconciliationPending) && c.Action != "disable" && c.Action != "uninstall") {
		return fail(contractError(pc.Conflict, "generation changed or reconciliation pending"))
	}
	if c.Action == "import" && old.State.DesiredGeneration > 0 && !old.Uninstalled {
		return fail(contractError(pc.Conflict, "use upgrade for an installed plugin"))
	}
	if c.Action != "import" && (old.State.DesiredGeneration == 0 || old.Uninstalled) {
		return fail(contractError(pc.Unavailable, "plugin is not installed"))
	}
	desired := old.State.DesiredEnabled
	sha := c.TargetDigest
	switch c.Action {
	case "import":
		desired = false
	case "enable":
		desired = true
	case "disable", "uninstall":
		desired = false
		sha = old.DesiredDigest
	}
	if desired {
		for _, reason := range old.State.BlockReasons {
			if reason == port.BlockExpired || reason == port.BlockRevoked {
				return fail(contractError(pc.Unavailable, "entitlement is blocked"))
			}
		}
	}
	var prepared port.PreparedRuntime
	if c.Action != "disable" && c.Action != "uninstall" {
		a, reader, e := m.packages.Open(ctx, sha)
		if e != nil {
			return fail(e)
		}
		_ = reader.Close()
		if a.Manifest.ID != c.PluginID {
			return fail(contractError(pc.InvalidContract, "artifact belongs to another plugin"))
		}
		if reason := m.licenseReason(a); reason != "" {
			return fail(contractError(pc.Unavailable, string(reason)))
		}
		// 新装与升级再判一次官方签名（包可能是在别的构建里暂存的）；启用、回滚已装过的版本不拦，只失去注入资格。
		if (c.Action == "import" || c.Action == "upgrade") && declaresInject(a.Manifest) && !m.officialSigned(a) {
			return fail(contractError(pc.Forbidden, officialSignatureRequired))
		}
		if a.Manifest.Entitlement.Mode == "paid" && sha != old.DesiredDigest && !c.ConfirmPaid {
			return fail(contractError(pc.Forbidden, "explicit paid artifact confirmation required"))
		}
		if !sameScopes(c.ApprovedScopes, a.Manifest.Scopes) {
			return fail(contractError(pc.Forbidden, "explicit signed scopes approval required"))
		}
		if c.Action == "enable" && sha != old.DesiredDigest {
			return fail(contractError(pc.Conflict, "enable must reference installed artifact"))
		}
		if desired {
			if m.loader == nil {
				return fail(contractError(pc.Unavailable, "runtime backend not available"))
			}
			prepared, err = m.loader.Prepare(ctx, a)
			if err != nil {
				return fail(err)
			}
		}
	}
	if c.Action == "uninstall" {
		total, _, e := m.repo.openDriverOrders(ctx, c.PluginID, 1)
		if e != nil {
			return fail(e)
		}
		if total > 0 {
			return fail(contractError(pc.Conflict, "open procurement orders use this driver"))
		}
	}
	op.TargetGeneration = c.ExpectedGeneration + 1
	op.Command.TargetDigest = sha
	op.Phase = port.PhaseReady
	if err = m.repo.intent(ctx, op, desired, c.Action == "uninstall"); err != nil {
		if prepared != nil {
			_ = prepared.Close()
		}
		return fail(err)
	}
	cd.pending[c.PluginID] = true
	closeOld = cd.publishLocked(c.PluginID, op.TargetGeneration, prepared)
	m.invalidateSettings(c.PluginID)
	op.Phase = port.PhasePublished
	if err = m.repo.confirm(ctx, op); err != nil {
		return op, contractError(pc.Unavailable, "target published; persistence reconciliation pending")
	}
	delete(cd.pending, c.PluginID)
	op.Phase = port.PhaseReconciled
	return op, nil
}
func sameScopes(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
func (m *Manager) Status(ctx context.Context, id string) (Status, error) {
	m.coordinator.mu.Lock()
	defer m.coordinator.mu.Unlock()
	s, err := m.repo.status(ctx, id)
	if err != nil {
		return s, err
	}
	if slot := m.coordinator.slots[id]; slot != nil {
		if a, ok := slot.runtime.(*artifactRuntime); ok {
			if reason := m.licenseReason(port.Artifact{Manifest: a.manifest, Descriptor: pc.ArtifactDescriptor{ArchiveSHA256: a.digest}}); reason != "" {
				s.State.BlockReasons = append(s.State.BlockReasons, port.BlockReason(reason))
			}
		}
		if health, ok := slot.runtime.(interface{ Faulted() bool }); ok && health.Faulted() {
			s.State.BlockReasons = append(s.State.BlockReasons, port.BlockRuntime)
		}
	}
	gen, published := m.coordinator.observed[id]
	s.State.ObservedGeneration = gen
	s.ObservedDigest = ""
	if published && gen == s.State.DesiredGeneration {
		s.ObservedDigest = s.DesiredDigest
	}
	s.State.ReconciliationPending = s.State.ReconciliationPending || m.coordinator.pending[id]
	if s.State.ReconciliationPending && published && gen == s.State.DesiredGeneration {
		s.State.Phase = port.PhasePublished
	}
	return s, nil
}

// Reconcile is called before the server accepts requests, or to finish a timed
// out operation. Missing artifacts/runtime retain durable requirements.
func (m *Manager) Reconcile(ctx context.Context) error {
	m.coordinator.mu.Lock()
	defer m.coordinator.mu.Unlock()
	ids, err := m.repo.installedIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = m.reconcileLocked(ctx, id); err != nil {
			var ce *pc.Error
			if !errors.As(err, &ce) {
				return err
			}
		}
	}
	return nil
}

// errEntitlementBlocked 是授权到期或被撤销的已启用插件对账时的结果；它会一直待对账，后台重试时不记日志。
var errEntitlementBlocked = contractError(pc.Unavailable, "entitlement is blocked")

// retryPendingRecovery 重试没完成的对账：启动时安装包暂时读不出来、运行时没准备好，或确实缺失的包已经放回。
// 由后台任务周期调用；成功后插件照常发布，确定性的阻断原因在确认时一并清除，不必重启。
// 运行时准备连续失败满 recoveryFaultRetries 轮（后台每 5 分钟一轮）就不再当作瞬时故障，记成运行时故障：
// 驱动按阻断处理、在途单转人工。之后仍会重试，一旦准备成功，故障原因在确认时清除。
func (m *Manager) retryPendingRecovery(ctx context.Context) {
	cd := m.coordinator
	cd.mu.Lock()
	defer cd.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(cd.pending)) {
		_, err := m.reconcileLocked(ctx, id)
		if err == nil {
			delete(cd.recoveryFailures, id)
			slog.Info("plugin.recovery_retry_succeeded", "plugin_id", id)
			continue
		}
		if errors.Is(err, errRecoveryPrepare) {
			if cd.recoveryFailures[id]++; cd.recoveryFailures[id] >= recoveryFaultRetries {
				if e := m.repo.block(ctx, id, string(port.BlockRuntime)); e != nil {
					slog.Warn("plugin.recovery_fault_persist_failed", "plugin_id", id, "err", e)
				}
			}
		}
		if !errors.Is(err, errEntitlementBlocked) {
			slog.Warn("plugin.recovery_retry_failed", "plugin_id", id, "failures", cd.recoveryFailures[id], "err", err)
		}
	}
}

// recoveryFaultRetries 见 retryPendingRecovery。
const recoveryFaultRetries = 3

// errRecoveryPrepare 是恢复时运行时准备失败的结果；单次失败按瞬时处理，连续失败由 retryPendingRecovery 记成故障。
var errRecoveryPrepare = contractError(pc.Unavailable, "runtime failed during recovery")

func (m *Manager) reconcileLocked(ctx context.Context, id string) (Operation, error) {
	state, err := m.repo.status(ctx, id)
	if err != nil {
		return Operation{}, err
	}
	op, err := m.repo.operation(ctx, state.State.OperationID)
	if err != nil {
		return op, err
	}
	if slot := m.coordinator.slots[id]; slot != nil && slot.generation == state.State.DesiredGeneration {
		if err = m.repo.confirm(ctx, op); err != nil {
			return op, err
		}
		delete(m.coordinator.pending, id)
		op.Phase = port.PhaseReconciled
		return op, nil
	}
	var rt port.PreparedRuntime
	m.coordinator.pending[id] = true
	if state.State.DesiredEnabled {
		for _, reason := range state.State.BlockReasons {
			if reason == port.BlockExpired || reason == port.BlockRevoked {
				return op, errEntitlementBlocked
			}
		}
	}
	if !state.Uninstalled {
		a, reader, e := m.packages.Open(ctx, state.DesiredDigest)
		if e != nil {
			// 瞬时的读包失败（如文件句柄耗尽）不记成包缺失：驱动会因此被判为阻断，在途单下一次查单就转人工。
			// 留在待对账里，由后台重试（retryPendingRecovery）。
			if !packageGone(ctx, e) {
				return op, contractError(pc.Unavailable, "artifact temporarily unreadable during recovery")
			}
			if saveErr := m.repo.block(ctx, id, string(port.BlockMissing)); saveErr != nil {
				return op, saveErr
			}
			return op, contractError(pc.Unavailable, "artifact unavailable during recovery")
		}
		_ = reader.Close()
		if a.Manifest.ID != id || !sameScopes(state.ApprovedScopes, a.Manifest.Scopes) {
			if e := m.repo.block(ctx, id, string(port.BlockIncompatible)); e != nil {
				return op, e
			}
			return op, contractError(pc.Unavailable, "stored identity or scopes are incompatible")
		}
		if state.State.DesiredEnabled {
			if m.loader == nil {
				if saveErr := m.repo.block(ctx, id, string(port.BlockRuntime)); saveErr != nil {
					return op, saveErr
				}
				return op, contractError(pc.Unavailable, "runtime unavailable during recovery")
			}
			rt, err = m.loader.Prepare(ctx, a)
			if err != nil {
				// 同一个安装包发布前已经准备成功过，恢复时的失败（排队超时、上下文结束、读包出错）多半是瞬时的，
				// 不立刻记成运行时故障（那会让在途单立刻转人工）；留在待对账里由后台重试，期间驱动按暂时不可用处理，
				// 连续失败才记成故障（见 retryPendingRecovery）。
				return op, errRecoveryPrepare
			}
		}
	}
	if old := m.coordinator.publishLocked(id, state.State.DesiredGeneration, rt); old != nil {
		_ = old.Close()
	}
	m.invalidateSettings(id)
	op.TargetGeneration = state.State.DesiredGeneration
	op.Phase = port.PhasePublished
	if err = m.repo.confirm(ctx, op); err != nil {
		return op, err
	}
	delete(m.coordinator.pending, id)
	op.Phase = port.PhaseReconciled
	return op, nil
}

// InitializeStorage must run with the instance lock held, before serving.
func (m *Manager) InitializeStorage(ctx context.Context, root string) error {
	if err := m.applyOfficialOrigin(ctx); err != nil {
		return err
	}
	if err := m.loadLicensing(ctx); err != nil {
		return err
	}
	used, err := m.repo.hasOrderFingerprints(ctx)
	if err != nil {
		return err
	}
	if _, err = pluginstorage.EnsureKey(root, !used); err != nil {
		return err
	}
	return m.Reconcile(ctx)
}

// ValidateSplitMode prevents a process without the plugin runtime from silently
// bypassing durable restrictions. Unrestricted existing split deployments work.
func (m *Manager) ValidateSplitMode(ctx context.Context) error {
	required, err := m.repo.hasRequirements(ctx)
	if err != nil {
		return err
	}
	if required {
		return fmt.Errorf("active plugin requirements require single-process all mode")
	}
	drivers, err := m.repo.hasPluginDriverConnections(ctx)
	if err != nil {
		return err
	}
	if drivers {
		return fmt.Errorf("supply connections using plugin drivers require single-process all mode")
	}
	return nil
}

// HasPluginState 报告库里是否存在需要插件宿主才能正确处理的状态：未卸载的已装插件、
// 插件驱动的供货渠道、必需的插件购买要求。查询与拆分部署检查同源；二进制回滚守卫据此
// 决定是否要求候选版本通过 plugin-host-check（无插件状态时可回滚到不认识该子命令的旧版本）。
func (m *Manager) HasPluginState(ctx context.Context) (bool, error) {
	if active, err := m.repo.hasActivePlugins(ctx); err != nil || active {
		return active, err
	}
	if required, err := m.repo.hasRequirements(ctx); err != nil || required {
		return required, err
	}
	return m.repo.hasPluginDriverConnections(ctx)
}

func (m *Manager) prunePackages(ctx context.Context, incoming string) error {
	store, ok := m.packages.(*FilePackages)
	if !ok {
		return nil
	}
	c := m.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.draining > 0 {
		return nil
	}
	for _, slot := range c.slots {
		if slot.refs > 0 {
			return nil
		}
	}
	protected := map[string]bool{incoming: true}
	ids, err := m.repo.installedIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s, e := m.repo.status(ctx, id)
		if e != nil {
			return e
		}
		protected[s.DesiredDigest] = true
		protected[s.ObservedDigest] = true
	}
	return store.Prune(ctx, protected)
}

// ValidateServing refuses active rules without a purchase backend. The P2
// provider wires the real loader and every new-order entry enforces requirements.
func (m *Manager) ValidateServing(ctx context.Context) error {
	if m.loader != nil {
		return nil
	}
	required, err := m.repo.hasRequirements(ctx)
	if err != nil {
		return err
	}
	if required {
		return fmt.Errorf("active plugin rules require the P2 purchase backend; restore a compatible host")
	}
	return nil
}
