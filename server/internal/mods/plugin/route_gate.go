package plugin

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// 插件接口不得挤占下单的数据库连接（终审 F2 / 缺陷 D3）：
//   - 被拒绝的请求（限流、排队已满、未声明接口、鉴权失败、受限状态）在碰数据库之前返回：
//     先在内存里限流、占排队名额（routeAdmitter），再看插件状态；插件状态与清单只在没有正常运行时的插件上
//     需要查库，结果按协调器的发布代次与短时限缓存（routeView）；设置在进程内缓存（routeSettings）。
//   - 插件接口路径上所有查库（host.store 与冷启动时的设置、插件状态）共用一个全局名额（routeDBGate），
//     上限是连接池上限的一半，下单与渠道驱动始终留有另一半连接。

// routeDBGate 是插件接口占用数据库连接的名额。等不到名额时按调用方的上下文（插件接口的总时限）返回。
type routeDBGate chan struct{}

// newRouteDBGate 取连接池上限的一半（向下取整、至少 1）；连接池不限（0）时按 data.DefaultMaxOpenConns 算。
func newRouteDBGate(maxOpen int) routeDBGate {
	if maxOpen <= 0 {
		maxOpen = data.DefaultMaxOpenConns
	}
	return make(routeDBGate, max(1, maxOpen/2))
}

// errRouteDBBusy：等不到插件接口的数据库名额（总时限内），HTTP 层映射为 503 ROUTE_BUSY。
var errRouteDBBusy = contractError(pc.Unavailable, "route database admission timeout")

// do 占一个名额执行 fn；g 为 nil（没有数据库）时直接执行。
func (g routeDBGate) do(ctx context.Context, fn func() error) error {
	if g == nil {
		return fn()
	}
	select {
	case g <- struct{}{}:
	case <-ctx.Done():
		return errRouteDBBusy
	}
	defer func() { <-g }()
	return fn()
}

// routeDBWait 是插件接口在执行脚本之前（读设置、查插件状态）等数据库名额的上限，同插件接口的总时限。
var routeDBWait = pluginruntime.DefaultRouteLimits().Total

// routeAdmitter 由运行时后端（RuntimeLoader）实现：在查库之前占插件接口的排队名额。
type routeAdmitter interface {
	AdmitRoute(ctx context.Context) (context.Context, func(), error)
}

// AdmitRoute 把插件接口的排队名额交给引擎。
func (l *RuntimeLoader) AdmitRoute(ctx context.Context) (context.Context, func(), error) {
	return l.engine.AdmitRoute(ctx)
}

// admitRoute 在任何查库之前占插件接口的排队名额；运行时后端不支持时（测试替身）不占。
func (m *Manager) admitRoute(ctx context.Context) (context.Context, func(), error) {
	if a, ok := m.loader.(routeAdmitter); ok {
		return a.AdmitRoute(ctx)
	}
	return ctx, func() {}, nil
}

// routeViewTTL 是没有正常运行时的插件在插件接口路径上的判定结果（清单或拒绝原因）的缓存时长。
// 生命周期变化（发布）时立刻作废；其余在数据库里直接变化的状态（授权、撤销列表）最多晚这么久生效。
const routeViewTTL = 2 * time.Second

// routeView 缓存插件接口路径上需要查库的判定：manifest 是 manifestFor 的结果，lease 是取租约被拒的原因
// （按是否受限操作分开）。只缓存确定的结果（清单、*pc.Error 拒绝），数据库出错、上下文结束不缓存。
type routeView struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]routeViewEntry
}

type routeViewEntry struct {
	epoch    uint64
	expires  time.Time
	manifest pc.Manifest
	ui       UIManifest // 界面清单缓存（Manager.uiView）用
	err      error
}

func newRouteView(ttl time.Duration) *routeView {
	return &routeView{ttl: ttl, entries: map[string]routeViewEntry{}}
}

func (v *routeView) get(key string, epoch uint64) (routeViewEntry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok := v.entries[key]
	if !ok || e.epoch != epoch || time.Now().After(e.expires) {
		return routeViewEntry{}, false
	}
	return e, true
}

// put 只在查库期间协调器没有发布过新代次时写入（epoch 是查库前读到的代次）。
func (v *routeView) put(key string, epoch, current uint64, e routeViewEntry) {
	if epoch != current {
		return
	}
	e.epoch, e.expires = epoch, time.Now().Add(v.ttl)
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.entries) >= 1024 { // 插件 ID 来自请求地址：表满就整表重置，键数有界
		v.entries = map[string]routeViewEntry{}
	}
	v.entries[key] = e
}

// cacheable 报告判定结果是否可以缓存：成功，或宿主给出的确定拒绝（未安装、插件状态、清单问题）。
func cacheable(err error) bool {
	var ce *pc.Error
	return err == nil || errors.Is(err, ErrRouteNotFound) || errors.As(err, &ce) && err != errRouteDBBusy && err != errPackageUnreadable
}

// routeManifest 是插件接口路径上的 manifestFor：有运行时（正常或受限槽位）时只读内存；
// 否则先看缓存，再在数据库名额内查插件状态与安装包。
func (m *Manager) routeManifest(ctx context.Context, id string) (pc.Manifest, error) {
	c := m.coordinator
	c.mu.Lock()
	var rt port.PreparedRuntime
	if s := c.slots[id]; s != nil {
		rt = s.runtime
	} else if s = c.restricted[id]; s != nil && s.generation == c.observed[id] {
		rt = s.runtime
	}
	epoch := c.epoch
	c.mu.Unlock()
	if a, ok := rt.(*artifactRuntime); ok {
		return a.manifest, nil
	}
	key := "manifest\n" + id
	if e, ok := m.routeView.get(key, epoch); ok {
		return e.manifest, e.err
	}
	var manifest pc.Manifest
	err := m.routeDB.waitDo(ctx, func(ctx context.Context) (err error) {
		manifest, err = m.manifestFor(ctx, id, true)
		return err
	})
	if cacheable(err) {
		m.routeView.put(key, epoch, c.currentEpoch(), routeViewEntry{manifest: manifest, err: err})
	}
	return manifest, err
}

// routeLease 是插件接口路径上的取租约：已有运行时的判定只在内存里做；没有时先看缓存的拒绝原因，
// 再在数据库名额内走协调器的慢路径（查状态、必要时为 webhook 现场准备受限运行时）。
func (m *Manager) routeLease(ctx context.Context, id string, restricted bool) (*lease, error) {
	c := m.coordinator
	c.mu.Lock()
	l, done, err := c.reuseLocked(id, restricted)
	epoch := c.epoch
	c.mu.Unlock()
	if done {
		return l, err
	}
	key := "lease\n" + id
	if restricted {
		key += "\nrestricted"
	}
	if e, ok := m.routeView.get(key, epoch); ok {
		return nil, e.err
	}
	err = m.routeDB.waitDo(ctx, func(ctx context.Context) (err error) {
		l, err = c.acquire(ctx, id, restricted)
		return err
	})
	if err != nil && cacheable(err) {
		m.routeView.put(key, epoch, c.currentEpoch(), routeViewEntry{err: err})
	}
	return l, err
}

// waitDo 在插件接口执行脚本之前占数据库名额执行 fn：等待上限 routeDBWait，计入请求时限。
func (g routeDBGate) waitDo(ctx context.Context, fn func(ctx context.Context) error) error {
	wctx, cancel := context.WithTimeout(ctx, routeDBWait)
	defer cancel()
	return g.do(wctx, func() error { return fn(ctx) })
}

// cachedRouteSettings 返回进程内缓存的设置；没有时在数据库名额内读一次并缓存。
// 缓存只在保存设置、删除数据、插件发布（安装、升级、卸载、启停）时作废，正常路径零查询。
func (m *Manager) cachedRouteSettings(ctx context.Context, pluginID string) (decodedSettings, error) {
	m.settingsCacheMu.Lock()
	d, ok := m.settingsCache[pluginID]
	m.settingsCacheMu.Unlock()
	if ok {
		return d, nil
	}
	err := m.routeDB.waitDo(ctx, func(ctx context.Context) (err error) {
		d, err = m.loadSettings(ctx, pluginID)
		return err
	})
	return d, err
}

// invalidateSettings 作废一个插件的设置缓存；代次加一，让作废前开始的读取不再写回旧值。
func (m *Manager) invalidateSettings(pluginID string) {
	m.settingsCacheMu.Lock()
	m.settingsGen++
	delete(m.settingsCache, pluginID)
	m.settingsCacheMu.Unlock()
}
