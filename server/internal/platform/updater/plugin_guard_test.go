package updater

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPluginHostReplacementGuard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture executable")
	}
	t.Setenv("ZCARD_CONTAINER", "0")
	dir := t.TempDir()
	bin := filepath.Join(dir, "zcard")
	next := filepath.Join(dir, "zcard.new")
	write := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write(bin, "current")
	if err := ProtectPluginHost(bin, dir); err != nil {
		t.Fatal(err)
	}
	write(next, "#!/bin/sh\nexit 2\n")
	if err := ApplyFile(bin, "v1.2.89", "v1.3.0", next); err == nil {
		t.Fatal("legacy core accepted")
	}
	if b, _ := os.ReadFile(bin); string(b) != "current" {
		t.Fatal("rejected update touched current")
	}
	write(filepath.Join(dir, prevName), "#!/bin/sh\nexit 2\n")
	if err := Rollback(bin); err == nil {
		t.Fatal("legacy rollback accepted")
	}
	if b, _ := os.ReadFile(bin); string(b) != "current" {
		t.Fatal("rejected rollback touched current")
	}
	write(next, "#!/bin/sh\n[ \"$1\" = plugin-host-check ] && [ \"$2\" = -conf ] && [ -d \"$3\" ]\n")
	if err := ApplyFile(bin, "v1.2.89", "v1.3.0", next); err != nil {
		t.Fatal(err)
	}
}

// legacyCore 模拟 v1.2.144 及更早版本：不认识 plugin-host-check，按未知子命令 exit 2。
const legacyCore = "#!/bin/sh\necho \"未知子命令: \\\"$1\\\"\" >&2\nexit 2\n"

// withPluginState 注入插件状态探测结果，测试结束恢复。
func withPluginState(t *testing.T, active bool, probeErr error) *[]string {
	t.Helper()
	old := pluginStateProbe
	var seen []string
	SetPluginStateProbe(func(_ context.Context, dir string) (bool, error) {
		seen = append(seen, dir)
		return active, probeErr
	})
	t.Cleanup(func() { pluginStateProbe = old })
	return &seen
}

// 首个带插件宿主的版本写了守卫标记后，回滚到不认识 plugin-host-check 的旧版本：
// 库里没有插件状态时放行（显式回滚与健康门超时自动回滚），有插件状态或无法确认时拦截。
func TestPluginHostGuardRollbackToLegacyCore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture executable")
	}
	t.Setenv("ZCARD_CONTAINER", "0")
	// 准备：current=旧版本，ApplyFile 换上新宿主（pending），新宿主 serve 写守卫标记。
	setup := func(t *testing.T) (dir, bin string) {
		t.Helper()
		dir = t.TempDir()
		bin = filepath.Join(dir, "zcard")
		if err := os.WriteFile(bin, []byte(legacyCore), 0o755); err != nil {
			t.Fatal(err)
		}
		next := filepath.Join(dir, newName)
		if err := os.WriteFile(next, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := ApplyFile(bin, "v1.2.144", "v1.3.0", next); err != nil {
			t.Fatal(err)
		}
		if err := ProtectPluginHost(bin, dir); err != nil {
			t.Fatal(err)
		}
		return dir, bin
	}

	t.Run("无插件状态时显式回滚放行", func(t *testing.T) {
		dir, bin := setup(t)
		seen := withPluginState(t, false, nil)
		if err := Rollback(bin); err != nil {
			t.Fatalf("无插件状态应允许回滚到旧版本: %v", err)
		}
		if got := readFile(t, bin); got != legacyCore {
			t.Fatalf("回滚后应为旧版本: %q", got)
		}
		if len(*seen) != 1 || (*seen)[0] != dir {
			t.Fatalf("探测应按标记里的配置目录执行: %v", *seen)
		}
	})

	t.Run("无插件状态时健康门超时自动回滚放行", func(t *testing.T) {
		_, bin := setup(t)
		withPluginState(t, false, nil)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		if err := HealthGate(context.Background(), srv.URL, bin, time.Second); err == nil {
			t.Fatal("健康门应超时")
		}
		if !RollbackOnBootFailure(bin) {
			t.Fatal("健康门超时后自动回滚不应被守卫拒绝")
		}
		if got := readFile(t, bin); got != legacyCore {
			t.Fatalf("自动回滚后应为旧版本: %q", got)
		}
	})

	t.Run("有插件状态时拦截并说明原因", func(t *testing.T) {
		_, bin := setup(t)
		withPluginState(t, true, nil)
		err := Rollback(bin)
		if err == nil || !strings.Contains(err.Error(), "当前库存在插件状态") || !strings.Contains(err.Error(), "卸载插件") {
			t.Fatalf("有插件状态时应拒绝回滚并说明原因，得到: %v", err)
		}
		if RollbackOnBootFailure(bin) {
			t.Fatal("有插件状态时自动回滚也应被拦截")
		}
		if got := readFile(t, bin); got == legacyCore {
			t.Fatal("被拒绝的回滚不得改动 current")
		}
	})

	t.Run("无法确认插件状态时拦截", func(t *testing.T) {
		_, bin := setup(t)
		withPluginState(t, false, errors.New("dial tcp: connection refused"))
		if err := Rollback(bin); err == nil || !strings.Contains(err.Error(), "无法确认当前库是否有插件状态") {
			t.Fatalf("探测失败时应按有插件状态处理，得到: %v", err)
		}
	})

	t.Run("有插件状态但候选版本通过检查时放行", func(t *testing.T) {
		dir, bin := setup(t)
		withPluginState(t, true, nil)
		ok := "#!/bin/sh\n[ \"$1\" = plugin-host-check ] && [ \"$2\" = -conf ] && [ -d \"$3\" ]\n"
		if err := os.WriteFile(filepath.Join(dir, prevName), []byte(ok), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Rollback(bin); err != nil {
			t.Fatalf("候选版本通过 plugin-host-check 应允许回滚: %v", err)
		}
	})
}
