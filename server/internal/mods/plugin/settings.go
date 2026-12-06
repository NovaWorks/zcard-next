package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	auditport "github.com/NovaWorks/zcard-next/server/internal/mods/audit/port"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// maxSettingValueBytes 是单个文本、敏感、下拉值的上限；32 个字段加密后仍放得进一行 plugin_data。
const maxSettingValueBytes = 1024

// SettingsError 是设置不合法（必填、类型、选项、长度、未知字段）时给管理员看的原因，不含提交的值。
type SettingsError struct{ Message string }

func (e *SettingsError) Error() string { return "invalid plugin settings: " + e.Message }

var (
	// errPluginNotInstalled：插件从未安装，或（读写设置时）已卸载。HTTP 层映射为 404。
	errPluginNotInstalled = errors.New("plugin not installed")
	// errConfigureFailed：onConfigure 失败但不是 host.reject（脚本出错、超时、排队满等），给管理员固定文案。
	errConfigureFailed = errors.New("plugin configure failed")
	// errPurgeInstalled：删除数据前必须先卸载（且卸载已完成对账）。HTTP 层映射为 409。
	errPurgeInstalled = errors.New("plugin must be uninstalled before purging data")
	// errPurgeBusy：还有调用没结束（退役中的运行时仍有租约）。HTTP 层映射为 409，稍后重试。
	errPurgeBusy = errors.New("plugin calls still draining")
)

// SettingsView 是后台设置页读到的内容：字段定义与当前值。敏感字段只给“是否已设置”，不给明文也不给密文。
type SettingsView struct {
	PluginID string         `json:"plugin_id"`
	Revision string         `json:"revision"` // 设置代次，每次保存加一；0 表示还没保存过
	Fields   []SettingValue `json:"fields"`
}

// SettingValue 是一个字段的定义（key/type/label/required/default/options）加当前值。
type SettingValue struct {
	pc.SettingField
	Value json.RawMessage `json:"value,omitempty"` // 普通字段：保存的值，没保存过时为默认值；敏感字段恒为空
	Set   bool            `json:"set"`             // 是否保存过值；敏感字段只看这一项
}

// decodedSettings 是解密后的设置，按（行 ID，代次）缓存在 Manager.settingsCache。
type decodedSettings struct {
	id       uint64
	revision int64
	values   map[string]json.RawMessage
	secrets  map[string]string
}

func settingsAAD(pluginID, key string) []byte {
	return []byte("plugin-settings\n" + pluginID + "\n" + key)
}

// loadSettings 读设置行；代次没变时用缓存的解密结果，变了（保存过、删除后重建）才重新解密。
// 解不开的敏感值（数据密钥换了）按未设置处理，只记日志、不报错（凭据降级为空，提示重填）。
func (m *Manager) loadSettings(ctx context.Context, pluginID string) (decodedSettings, error) {
	m.settingsCacheMu.Lock()
	gen := m.settingsGen
	m.settingsCacheMu.Unlock()
	s, err := m.repo.readSettings(ctx, pluginID)
	if err != nil {
		return decodedSettings{}, err
	}
	m.settingsCacheMu.Lock()
	c, ok := m.settingsCache[pluginID]
	m.settingsCacheMu.Unlock()
	if ok && c.id == s.ID && c.revision == s.Revision {
		return c, nil
	}
	d := decodedSettings{id: s.ID, revision: s.Revision, values: s.Values, secrets: map[string]string{}}
	for k, sealed := range s.Secrets {
		var plain []byte
		if m.bindingBox != nil {
			plain, err = m.bindingBox.Open(sealed, settingsAAD(pluginID, k))
		}
		if m.bindingBox == nil || err != nil {
			slog.Warn("plugin.settings_secret_unreadable", "plugin_id", pluginID, "key", k)
			continue
		}
		d.secrets[k] = string(plain)
	}
	m.settingsCacheMu.Lock()
	if m.settingsGen == gen { // 读的期间作废过（保存、删除）：不写回可能过时的结果
		m.settingsCache[pluginID] = d
	}
	m.settingsCacheMu.Unlock()
	return d, nil
}

// effectiveConfig 按清单字段生成交给脚本的设置：普通字段取保存的值，没保存过取默认值；敏感字段取明文；
// 清单里已经没有的键不给。secrets 是其中的敏感值（运行时据此遮蔽日志与出参）。
func effectiveConfig(fields []pc.SettingField, d decodedSettings) (json.RawMessage, []string) {
	cfg := map[string]json.RawMessage{}
	var secrets []string
	for _, f := range fields {
		if f.Type == pc.SettingSecret {
			if v, ok := d.secrets[f.Key]; ok {
				raw, _ := json.Marshal(v)
				cfg[f.Key] = raw
				secrets = append(secrets, v)
			}
			continue
		}
		if v, ok := d.values[f.Key]; ok {
			cfg[f.Key] = v
		} else if len(f.Default) > 0 {
			cfg[f.Key] = f.Default
		}
	}
	raw, _ := json.Marshal(cfg)
	return raw, secrets
}

// routeSettings 是接到插件接口上的 SettingsReader：用进程内缓存的设置（见 cachedRouteSettings），
// 正常路径不查库；缓存只在保存设置、删除数据、插件发布时作废。
func (m *Manager) routeSettings(ctx context.Context, pluginID string, fields []pc.SettingField) (json.RawMessage, []string, error) {
	d, err := m.cachedRouteSettings(ctx, pluginID)
	if err != nil {
		return nil, nil, err
	}
	cfg, secrets := effectiveConfig(fields, d)
	return cfg, secrets, nil
}

func settingsView(pluginID string, fields []pc.SettingField, d decodedSettings) SettingsView {
	v := SettingsView{PluginID: pluginID, Revision: strconv.FormatInt(d.revision, 10), Fields: make([]SettingValue, 0, len(fields))}
	for _, f := range fields {
		out := SettingValue{SettingField: f}
		if f.Type == pc.SettingSecret {
			_, out.Set = d.secrets[f.Key]
		} else if raw, ok := d.values[f.Key]; ok {
			out.Value, out.Set = raw, true
		} else {
			out.Value = f.Default
		}
		v.Fields = append(v.Fields, out)
	}
	return v
}

// Settings 返回插件的设置字段与当前值（敏感字段只给是否已设置）。停用、授权到期、安全撤销时也能看。
func (m *Manager) Settings(ctx context.Context, pluginID string) (SettingsView, error) {
	f, a, _, err := m.inspect(ctx, pluginID, true)
	if err != nil {
		return SettingsView{}, err
	}
	if !f.Installed {
		return SettingsView{}, errPluginNotInstalled
	}
	if !f.PackageOK {
		return SettingsView{}, driverDenial(DriverBlocked, reasonPackageMissing)
	}
	d, err := m.loadSettings(ctx, pluginID)
	if err != nil {
		return SettingsView{}, err
	}
	return settingsView(pluginID, a.Manifest.Settings, d), nil
}

// SaveSettings 校验并保存插件设置（values 是“字段键 → JSON 值”）：
//  1. 按字段类型校验：必填、数字、开关、下拉选项、长度；敏感字段留空或不提交表示不修改；普通字段不提交表示恢复默认值；
//  2. 调用插件的 onConfigure(新设置, {siteUrl, webhooks})：插件 host.reject 时返回 *pluginruntime.RejectError
//     （原因已遮蔽，可直接给管理员看），其他失败返回 errConfigureFailed；两种情况都不落库；
//  3. 成功后敏感字段加密、按代次写入，下一次插件接口调用就用新设置。
//
// 插件已启用时在当前运行时上调用 onConfigure；停用、授权到期时为本次准备一个运行时；准备不了
// （没有运行时后端或脚本无法加载）时直接保存、不调 onConfigure。安全撤销、安装包缺失时拒绝。
// 注意：onConfigure 里已经发生的外部调用（如登记回调地址）与 host.store 写入，在随后拒绝或失败时不会回滚，
// 插件应先校验、后产生副作用，或让副作用可以安全地重复执行。
func (m *Manager) SaveSettings(ctx context.Context, pluginID string, values map[string]json.RawMessage, a port.Actor) (SettingsView, error) {
	if m.coordinator.readOnly {
		return SettingsView{}, contractError(pc.Unavailable, "plugin configuration requires all mode")
	}
	m.settingsMu.Lock()
	defer m.settingsMu.Unlock()
	f, art, _, err := m.inspect(ctx, pluginID, true)
	if err != nil {
		return SettingsView{}, err
	}
	if !f.Installed {
		return SettingsView{}, errPluginNotInstalled
	}
	if state, reason := classifyPlugin(f); state == DriverBlocked {
		return SettingsView{}, driverDenial(state, reason)
	}
	fields := art.Manifest.Settings
	old, err := m.loadSettings(ctx, pluginID)
	if err != nil {
		return SettingsView{}, err
	}
	next := decodedSettings{revision: old.revision}
	if next.values, next.secrets, err = mergeSettings(fields, values, old.secrets); err != nil {
		return SettingsView{}, err
	}
	svc := pluginruntime.HostServices{SubsiteID: 0}
	svc.Config, svc.Secrets = effectiveConfig(fields, next)
	if m.records != nil {
		svc.Store = recordStoreAdapter{s: m.records, gate: m.routeDB}
	}
	if svc.SiteURL, err = m.repo.siteURL(ctx); err != nil {
		return SettingsView{}, err
	}
	svc.Webhooks = webhookURLs(svc.SiteURL, art.Manifest)
	// 能确定失败的准备（加密、序列化、大小）都放在 onConfigure 之前：onConfigure 的外部副作用不会回滚。
	payload := settingsPayload{Values: next.values, Secrets: map[string][]byte{}}
	for k, v := range next.secrets {
		if m.bindingBox == nil {
			return SettingsView{}, contractError(pc.Unavailable, "settings encryption unavailable")
		}
		if payload.Secrets[k], err = m.bindingBox.Seal([]byte(v), settingsAAD(pluginID, k)); err != nil {
			return SettingsView{}, err
		}
	}
	if err = m.configure(ctx, art, svc); err != nil {
		return SettingsView{}, err
	}
	next.revision, err = m.repo.writeSettings(ctx, pluginID, old.revision, payload)
	m.invalidateSettings(pluginID) // 写失败也作废：下一次插件接口调用重新读库
	if err != nil {
		return SettingsView{}, err
	}
	if m.repo.audit != nil {
		m.repo.audit.Security(ctx, auditport.SecurityEntry{ActorType: actorType(a), ActorID: a.AdminID, Action: "plugin.settings_saved",
			Metadata: map[string]any{"plugin_id": pluginID, "revision": next.revision}})
	}
	return settingsView(pluginID, fields, next), nil
}

// mergeSettings 按字段校验提交的值，与已保存的敏感值合并，返回要保存的普通值与敏感值明文。
func mergeSettings(fields []pc.SettingField, in map[string]json.RawMessage, oldSecrets map[string]string) (map[string]json.RawMessage, map[string]string, error) {
	if len(fields) == 0 {
		return nil, nil, &SettingsError{Message: "该插件没有设置项"}
	}
	for k := range in {
		if !slices.ContainsFunc(fields, func(f pc.SettingField) bool { return f.Key == k }) {
			return nil, nil, &SettingsError{Message: "包含插件没有声明的设置项"}
		}
	}
	values, secrets := map[string]json.RawMessage{}, map[string]string{}
	for _, f := range fields {
		bad := func(why string) error { return &SettingsError{Message: "「" + f.Label + "」" + why} }
		var v any
		raw, present := in[f.Key]
		if present {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if dec.Decode(&v) != nil {
				return nil, nil, bad("格式不正确")
			}
			present = v != nil // null 等同于没有提交
		}
		if f.Type == pc.SettingSecret {
			s, ok := v.(string)
			switch {
			case present && !ok:
				return nil, nil, bad("必须是文本")
			case present && len(s) > maxSettingValueBytes:
				return nil, nil, bad(fmt.Sprintf("不能超过 %d 字节", maxSettingValueBytes))
			case present && s != "":
				secrets[f.Key] = s
			case oldSecrets[f.Key] != "":
				secrets[f.Key] = oldSecrets[f.Key] // 留空表示不修改
			}
			if f.Required && secrets[f.Key] == "" {
				return nil, nil, bad("必填")
			}
			continue
		}
		if present {
			if why := checkSettingValue(f, v); why != "" {
				return nil, nil, bad(why)
			}
			values[f.Key], _ = json.Marshal(v)
		}
		effective, ok := values[f.Key]
		if !ok {
			effective = f.Default
		}
		if f.Required && (len(effective) == 0 || string(effective) == `""`) {
			return nil, nil, bad("必填")
		}
	}
	return values, secrets, nil
}

// checkSettingValue 校验普通字段的值与类型是否相符，返回不合法的原因；合法时为空。
func checkSettingValue(f pc.SettingField, v any) string {
	switch f.Type {
	case pc.SettingText:
		if s, ok := v.(string); !ok {
			return "必须是文本"
		} else if len(s) > maxSettingValueBytes {
			return fmt.Sprintf("不能超过 %d 字节", maxSettingValueBytes)
		}
	case pc.SettingNumber:
		if _, ok := v.(json.Number); !ok {
			return "必须是数字"
		}
	case pc.SettingSwitch:
		if _, ok := v.(bool); !ok {
			return "必须是开或关"
		}
	case pc.SettingSelect:
		s, ok := v.(string)
		if !ok || !slices.ContainsFunc(f.Options, func(o pc.SettingOption) bool { return o.Value == s }) {
			return "不是可选的值"
		}
	default:
		return "类型不受支持"
	}
	return ""
}

// webhookURLs 给出本插件各 webhook 接口的完整公网地址；没有站点地址时为空。
func webhookURLs(site string, m pc.Manifest) map[string]string {
	out := map[string]string{}
	if site == "" {
		return out
	}
	for _, r := range m.Routes {
		if r.Audience == pc.AudienceWebhook {
			out[r.ID] = site + "/api/v1/plugins/" + m.ID + "/routes/" + r.ID
		}
	}
	return out
}

// configure 在插件的运行时上调用 onConfigure：已发布的同一安装包的运行时优先，否则为本次准备一个、用完即关。
// 准备不了时返回 nil（直接保存）；上下文已结束时返回上下文错误。
func (m *Manager) configure(ctx context.Context, a port.Artifact, svc pluginruntime.HostServices) error {
	id, digest := a.Manifest.ID, a.Descriptor.ArchiveSHA256
	if l, err := m.coordinator.Acquire(ctx, id); err == nil {
		defer l.Release()
		if pinned, ok := l.(*lease); ok {
			if rt, ok := pinned.slot.runtime.(*artifactRuntime); ok && rt.digest == digest {
				return configureError(rt.Configure(ctx, svc))
			}
		}
	}
	if m.loader == nil {
		slog.Info("plugin.settings_saved_without_configure", "plugin_id", id, "reason", "runtime backend unavailable")
		return nil
	}
	prepared, err := m.loader.Prepare(ctx, a)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return e
		}
		slog.Warn("plugin.settings_saved_without_configure", "plugin_id", id, "reason", "runtime preparation failed", "err", err)
		return nil
	}
	defer prepared.Close()
	rt, ok := prepared.(*artifactRuntime)
	if !ok {
		return nil
	}
	return configureError(rt.Configure(ctx, svc))
}

// configureError 原样保留 host.reject 的原因，其余失败统一包成 errConfigureFailed。
func configureError(err error) error {
	var reject *pluginruntime.RejectError
	if err == nil || errors.As(err, &reject) {
		return err
	}
	return fmt.Errorf("%w: %v", errConfigureFailed, err)
}

// purgeHook 只给测试用：在删除开始前调用，用来在删除期间尝试别的操作。
var purgeHook func()

// PurgeData 删除已卸载插件的全部数据：所有分站的记录、计数器、用量行与插件设置（卸载默认保留数据）。
// 插件必须已卸载且卸载已完成对账，且没有仍在退役的运行时（RecordStore.Purge 要求插件不在运行）。
// 检查在协调锁内做并打上删除标记，删除在锁外做；删除期间该插件的安装、启用等生命周期操作返回冲突。
func (m *Manager) PurgeData(ctx context.Context, pluginID string, a port.Actor) error {
	if m.coordinator.readOnly {
		return contractError(pc.Unavailable, "plugin data purge requires all mode")
	}
	if len(pluginID) > 64 || !pluginIDPattern.MatchString(pluginID) {
		return errPluginNotInstalled
	}
	m.settingsMu.Lock()
	defer m.settingsMu.Unlock()
	cd := m.coordinator
	cd.mu.Lock()
	st, err := m.repo.status(ctx, pluginID)
	pending := cd.pending[pluginID]
	busy := cd.slots[pluginID] != nil || cd.restricted[pluginID] != nil || cd.draining > 0
	switch {
	case err != nil:
	case st.State.DesiredGeneration == 0:
		err = errPluginNotInstalled
	case !st.Uninstalled || pending || st.State.ReconciliationPending:
		err = errPurgeInstalled
	case busy:
		err = errPurgeBusy
	default:
		// 删除在锁外进行（可能很多行），期间用标记挡住该插件的生命周期操作（Operate 在锁内检查）。
		cd.purging[pluginID] = true
	}
	cd.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		cd.mu.Lock()
		delete(cd.purging, pluginID)
		cd.mu.Unlock()
	}()
	if purgeHook != nil {
		purgeHook()
	}
	if m.records != nil {
		if err = m.records.Purge(ctx, pluginID); err != nil {
			return err
		}
	}
	err = m.repo.deleteSettings(ctx, pluginID)
	m.invalidateSettings(pluginID)
	if err != nil {
		return err
	}
	if m.repo.audit != nil {
		m.repo.audit.Security(ctx, auditport.SecurityEntry{ActorType: actorType(a), ActorID: a.AdminID, Action: "plugin.data_purged",
			Metadata: map[string]any{"plugin_id": pluginID}})
	}
	return nil
}
