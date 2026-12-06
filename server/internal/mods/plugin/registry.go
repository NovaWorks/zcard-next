package plugin

import (
	"context"
	"sync"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

type runtimeSlot struct {
	runtime    port.PreparedRuntime
	generation uint64
	refs       int
	retired    bool
	enabled    bool // 仅受限槽位使用：准备时插件是否处于启用状态
}

// Coordinator serializes lifecycle and rule writes. Purchases pin leases before
// entering product transactions, so rule saves never reverse the lock order.
type Coordinator struct {
	licenseCheck func(port.PreparedRuntime) bool
	// driverDecision 用内存里的清单与授权状态判定一个已准备的运行时，持有 mu 时调用，不得访问数据库或文件。
	driverDecision func(rt port.PreparedRuntime, enabled bool) (DriverState, error)
	// restrictedSource 在不持有 mu 时调用：查状态、读包、判定，必要时准备一个受限运行时。
	// 返回准备所依据的代次与启用状态；restricted 为假时只负责给出拒绝原因。
	restrictedSource func(ctx context.Context, id string, restricted bool) (rt port.PreparedRuntime, generation uint64, enabled bool, err error)
	mu               sync.Mutex
	readOnly         bool
	draining         int
	slots            map[string]*runtimeSlot
	// restricted 存放停用或重启后为查单、回调现场准备的运行时，按代次复用，代次变化时随 publishLocked 退役。
	restricted map[string]*runtimeSlot
	pending    map[string]bool
	observed   map[string]uint64
	// recoveryFailures 记后台重试对账时运行时准备连续失败的轮数，只在内存里，重启清零。
	recoveryFailures map[string]int
	// purging 标记正在删除数据的插件：期间拒绝该插件的生命周期操作（重新安装等），免得新数据被一并删掉。
	purging map[string]bool
	// epoch 每次发布、授权或撤销列表变化时加一；按它作废查库得来的判定缓存（Manager.routeView、uiView）。
	epoch uint64
}

// currentEpoch 返回当前的发布代次。
func (c *Coordinator) currentEpoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch
}

func NewCoordinator() *Coordinator {
	return &Coordinator{slots: map[string]*runtimeSlot{}, restricted: map[string]*runtimeSlot{}, pending: map[string]bool{}, observed: map[string]uint64{}, recoveryFailures: map[string]int{}, purging: map[string]bool{}}
}
func (c *Coordinator) Acquire(ctx context.Context, id string) (port.RuntimeLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := c.slots[id]
	if slot == nil {
		return nil, contractError(pc.Unavailable, "runtime unavailable")
	}
	if c.licenseCheck != nil && !c.licenseCheck(slot.runtime) {
		return nil, contractError(pc.Unavailable, "plugin entitlement unavailable")
	}
	slot.refs++
	return &lease{owner: c, slot: slot}, nil
}

// AcquireFor 为一次按能力的调用取租约。持有 mu 期间只做内存判断；需要现场准备受限运行时时，
// 先放锁准备，再加锁复核代次后发布。发出受限租约前的最后一步总是在锁内重新判定授权。
func (c *Coordinator) AcquireFor(ctx context.Context, id string, call pc.Call) (port.InvokingLease, error) {
	l, err := c.acquire(ctx, id, pc.RestrictedOperation(call.Capability, call.Operation))
	if err != nil {
		return nil, err
	}
	return l, nil
}

// acquire 取一次调用的租约。restricted 表示本次调用在停用、授权到期时仍可放行
// （驱动的查单与回调、webhook 接口），由调用方按能力与清单算好；租约上会按调用再核对一次。
func (c *Coordinator) acquire(ctx context.Context, id string, restricted bool) (*lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	l, done, err := c.reuseLocked(id, restricted)
	c.mu.Unlock()
	if done {
		return l, err
	}
	if c.restrictedSource == nil {
		return nil, contractError(pc.Unavailable, "runtime unavailable")
	}
	rt, generation, enabled, err := c.restrictedSource(ctx, id, restricted)
	if err != nil {
		return nil, err
	}
	var closeLater []port.PreparedRuntime
	c.mu.Lock()
	defer func() {
		c.mu.Unlock()
		for _, v := range closeLater {
			_ = v.Close()
		}
	}()
	if c.observed[id] != generation {
		closeLater = append(closeLater, rt)
		return nil, contractError(pc.Unavailable, "generation changed")
	}
	// 准备期间正常槽位出现，或别的调用已填好同代次的受限运行时：用现成的。
	if l, done, err = c.reuseLocked(id, restricted); done {
		closeLater = append(closeLater, rt)
		return l, err
	}
	if old := c.restricted[id]; old != nil {
		delete(c.restricted, id)
		if v := c.retireLocked(old); v != nil {
			closeLater = append(closeLater, v)
		}
	}
	slot := &runtimeSlot{runtime: rt, generation: generation, enabled: enabled}
	if state, e := c.decideLocked(slot.runtime, enabled); state == DriverBlocked {
		err = e
		closeLater = append(closeLater, rt)
		return nil, err
	}
	c.restricted[id] = slot
	slot.refs++
	return &lease{owner: c, slot: slot, restricted: true}, nil
}

// reuseLocked 尝试用已有运行时发租约；done 为假表示需要走锁外慢路径。
func (c *Coordinator) reuseLocked(id string, restricted bool) (*lease, bool, error) {
	if slot := c.slots[id]; slot != nil {
		if c.licenseCheck == nil || c.licenseCheck(slot.runtime) {
			slot.refs++
			return &lease{owner: c, slot: slot}, true, nil
		}
		// 正常槽位存在但授权失效：受限操作复用这个运行时，其余操作按判定拒绝。
		state, err := c.decideLocked(slot.runtime, true)
		if !restricted {
			if err == nil {
				err = contractError(pc.Unavailable, "plugin entitlement unavailable")
			}
			return nil, true, err
		}
		if state == DriverBlocked {
			return nil, true, err
		}
		slot.refs++
		return &lease{owner: c, slot: slot, restricted: true}, true, nil
	}
	if !restricted {
		return nil, false, nil
	}
	slot := c.restricted[id]
	if slot == nil || slot.generation != c.observed[id] {
		return nil, false, nil
	}
	if state, err := c.decideLocked(slot.runtime, slot.enabled); state == DriverBlocked {
		return nil, true, err
	}
	slot.refs++
	return &lease{owner: c, slot: slot, restricted: true}, true, nil
}

func (c *Coordinator) decideLocked(rt port.PreparedRuntime, enabled bool) (DriverState, error) {
	if c.driverDecision == nil {
		return DriverActive, nil
	}
	return c.driverDecision(rt, enabled)
}

type lease struct {
	owner      *Coordinator
	slot       *runtimeSlot
	restricted bool
	once       sync.Once
}

func (l *lease) Generation() uint64 { return l.slot.generation }
func (l *lease) Restricted() bool   { return l.restricted }
func (l *lease) Evaluate(ctx context.Context, in pc.Input) (pc.Decision, error) {
	return l.slot.runtime.Evaluate(ctx, in)
}

// Invoke 在受限租约上再检查一次操作，不是受限操作直接拒绝，不执行脚本。
func (l *lease) Invoke(ctx context.Context, call pc.Call) (pc.Reply, error) {
	if l.restricted && !pc.RestrictedOperation(call.Capability, call.Operation) {
		return pc.Reply{}, contractError(pc.Unavailable, "operation restricted")
	}
	rt, ok := l.slot.runtime.(port.InvokingRuntime)
	if !ok {
		return pc.Reply{}, contractError(pc.Unavailable, "capability not prepared")
	}
	return rt.Invoke(ctx, call)
}
func (l *lease) Release() {
	l.once.Do(func() {
		l.owner.mu.Lock()
		l.slot.refs--
		closeNow := l.slot.refs == 0 && l.slot.retired
		if closeNow {
			l.owner.draining--
		}
		l.owner.mu.Unlock()
		if closeNow {
			_ = l.slot.runtime.Close()
		}
	})
}

// retireLocked 让槽位退役：仍有引用时计入 draining，等最后一个租约释放时关闭；
// 没有引用时返回运行时，由调用方在锁外关闭。
func (c *Coordinator) retireLocked(slot *runtimeSlot) port.PreparedRuntime {
	slot.retired = true
	if slot.refs > 0 {
		c.draining++
		return nil
	}
	return slot.runtime
}

// publishLocked returns a drained old runtime for closing outside the lock.
// 正常槽位换代时，同一插件的受限运行时一并退役；它没有引用时在锁内直接关闭
// （运行时的 Close 只是置一个标志，不做慢操作），以保持返回值与现有调用方一致。
func (c *Coordinator) publishLocked(id string, generation uint64, rt port.PreparedRuntime) port.PreparedRuntime {
	c.observed[id] = generation
	c.epoch++
	if r := c.restricted[id]; r != nil {
		delete(c.restricted, id)
		if v := c.retireLocked(r); v != nil {
			_ = v.Close()
		}
	}
	old := c.slots[id]
	delete(c.slots, id)
	if rt != nil {
		c.slots[id] = &runtimeSlot{runtime: rt, generation: generation}
	}
	if old != nil {
		return c.retireLocked(old)
	}
	return nil
}

var _ port.RegistrySnapshot = (*Coordinator)(nil)
var _ port.InvokingLease = (*lease)(nil)
