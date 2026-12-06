package plugin

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"syscall"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// failingLoader 在 err 非空时让准备固定失败，其余照常。
type failingLoader struct {
	inner port.RuntimeLoader
	err   error
}

func (l *failingLoader) Prepare(ctx context.Context, a port.Artifact) (port.PreparedRuntime, error) {
	if l.err != nil {
		return nil, l.err
	}
	return l.inner.Prepare(ctx, a)
}

// restartDriver 安装并启用一个驱动，再用同一数据库与安装包目录模拟重启，返回重启后（尚未对账）的管理器。
func restartDriver(t *testing.T, ctx context.Context, d *data.Data, prefix string) (*Manager, *FilePackages, string) {
	t.Helper()
	root := t.TempDir()
	p, key := driverPackagesAt(t, root)
	id := uniqueDriverID(prefix)
	installDriver(t, ctx, newDriverManager(d, p), signedDriverPackage(t, key, id, "0.1.0", okDriverScript))
	p2, _ := driverPackagesAt(t, root)
	return newDriverManager(d, p2), p2, id
}

// assertRecovered 断言后台重试之后插件已发布、不再待对账、没有残留的阻断原因，且下单可用。
func assertRecovered(t *testing.T, ctx context.Context, m *Manager, id string) {
	t.Helper()
	m.retryPendingRecovery(ctx)
	st, err := m.Status(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.ReconciliationPending || st.State.ObservedGeneration != st.State.DesiredGeneration || len(st.State.BlockReasons) != 0 {
		t.Fatalf("后台重试后应已恢复: %+v", st.State)
	}
	mustInvoke(t, ctx, m, id, pc.OpCreateOrder)
}

// 启动对账时安装包暂时读不出来（如文件句柄耗尽）：不记成包缺失（那会让在途单在下一次查单时立刻转人工），
// 查单按暂时不可用处理；读包恢复后由后台重试发布，不必重启。
func TestRecoveryTransientPackageReadIsRetried(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		m, p, id := restartDriver(t, ctx, d, "rr")
		m.packages = &openFailPackages{FilePackages: p, err: fmt.Errorf("open plugin root: %w", syscall.EMFILE)}
		if err := m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := m.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(st.State.BlockReasons, port.BlockMissing) || !st.State.ReconciliationPending {
			t.Fatalf("瞬时读包失败不应记成包缺失，应留在待对账: %+v", st.State)
		}
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Unavailable, "package unreadable")
		m.packages = p
		assertRecovered(t, ctx, m, id)
	})
}

// 启动对账时运行时没准备好：同一个安装包发布前已经准备成功过，恢复时的失败按瞬时处理，不记成运行时故障；
// 下单按暂时不可用处理，后台重试成功后恢复。
func TestRecoveryPrepareFailureIsRetried(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		m, _, id := restartDriver(t, ctx, d, "rp")
		loader := &failingLoader{inner: m.loader, err: contractError(pc.Unavailable, "driver admission timeout")}
		m.loader = loader
		if err := m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := m.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(st.State.BlockReasons, port.BlockRuntime) || !st.State.ReconciliationPending {
			t.Fatalf("恢复时准备失败不应记成运行时故障，应留在待对账: %+v", st.State)
		}
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpCreateOrder))
		wantContractError(t, err, pc.Unavailable, "")
		loader.err = nil
		assertRecovered(t, ctx, m, id)
	})
}

// 运行时真的坏了（后台重试连续失败满 recoveryFaultRetries 轮）：记成运行时故障，驱动按阻断处理、在途单转人工，
// 不必等查单兜底的 24 小时；之后一旦准备成功，故障原因随确认清除。
func TestRecoveryPersistentPrepareFailureBecomesRuntimeFault(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		m, _, id := restartDriver(t, ctx, d, "rf")
		loader := &failingLoader{inner: m.loader, err: contractError(pc.Unavailable, "script compilation failed")}
		m.loader = loader
		if err := m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		blocked := func() bool {
			st, err := m.Status(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return slices.Contains(st.State.BlockReasons, port.BlockRuntime)
		}
		for i := 1; i < recoveryFaultRetries; i++ {
			m.retryPendingRecovery(ctx)
			if blocked() {
				t.Fatalf("第 %d 轮重试失败就记成了运行时故障", i)
			}
		}
		m.retryPendingRecovery(ctx)
		if !blocked() {
			t.Fatalf("连续 %d 轮重试失败应记成运行时故障", recoveryFaultRetries)
		}
		_, err := m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "runtime_fault")
		loader.err = nil
		assertRecovered(t, ctx, m, id)
	})
}

// 安装包确实不见了（文件不存在）：照旧记成包缺失、按阻断处理；包放回来后后台重试自动恢复并清掉阻断原因，不必重启。
func TestRecoveryMissingPackageClearsWhenRestored(t *testing.T) {
	eachDriverDatabase(t, func(t *testing.T, d *data.Data, ctx context.Context, _ string) {
		m, p, id := restartDriver(t, ctx, d, "rm")
		m.packages = &openFailPackages{FilePackages: p, err: fmt.Errorf("read archive: %w", fs.ErrNotExist)}
		if err := m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := m.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(st.State.BlockReasons, port.BlockMissing) {
			t.Fatalf("文件不存在应记成包缺失: %+v", st.State)
		}
		_, err = m.Invoke(ctx, id, supplyCall(pc.OpGetOrder))
		wantContractError(t, err, pc.Incompatible, "package_missing")
		m.packages = p
		assertRecovered(t, ctx, m, id)
	})
}
