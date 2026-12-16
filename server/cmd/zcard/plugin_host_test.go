package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin"
	"github.com/NovaWorks/zcard-next/server/internal/mods/settings"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginstorage"
	"github.com/NovaWorks/zcard-next/server/internal/server"
)

// splitModeInstance 按 serve 的启动顺序准备一个 SQLite 实例：引导配置 → 插件目录解析 → 迁移 → wire 装配。
type splitModeInstance struct {
	bc   *conf.Bootstrap
	root string
	db   *data.Data
	deps *appDeps
}

func newSplitModeInstance(t *testing.T, mode string) *splitModeInstance {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir) // Keep web installation state in the disposable instance.
	confDir := filepath.Join(dir, "configs")
	if _, err := ensureBootstrapConfig(confDir); err != nil {
		t.Fatal(err)
	}
	bc, err := loadBootstrap(confDir)
	if err != nil {
		t.Fatal(err)
	}
	// 引导配置的库路径相对工作目录，测试改到临时目录，避免写进源码树。
	bc.Data.Database.Source = "file:" + filepath.Join(dir, "zcard.db")
	root, err := pluginstorage.ResolveRoot(confDir, bc.Data.PluginDataDir)
	if err != nil {
		t.Fatal(err)
	}
	bc.Data.PluginDataDir = root
	ctx := context.Background()
	if err := applyMigrationsIfEnabled(ctx, bc); err != nil {
		t.Fatal(err)
	}

	oldMode, oldSplit := appMode, plugin.SplitMode
	appMode, plugin.SplitMode = mode, mode != string(server.ModeAll)
	t.Cleanup(func() { appMode, plugin.SplitMode = oldMode, oldSplit })

	deps, cleanup, err := wireApp(bc.Server, bc.Data, bc.Security, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, closeDB, err := data.NewData(bc.Data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeDB)
	return &splitModeInstance{bc: bc, root: root, db: d, deps: deps}
}

// 拆分部署（api/worker）不运行插件：库里有插件渠道或插件购买限制时必须拒绝启动，并提示改用单进程部署。
func TestServeSplitModeRejectsPluginState(t *testing.T) {
	for _, mode := range []string{string(server.ModeAPI), string(server.ModeWorker)} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			inst := newSplitModeInstance(t, mode)

			// 没有插件渠道、没有插件要求：拆分部署照常启动。
			closeHost, err := startPluginHost(ctx, inst.deps.Plugins, mode, inst.root)
			if err != nil {
				t.Fatalf("无插件状态的拆分部署不应报错: %v", err)
			}
			closeHost()

			conn := inst.db.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:demo-driver").
				SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
			_, err = startPluginHost(ctx, inst.deps.Plugins, mode, inst.root)
			if err == nil || !strings.Contains(err.Error(), "需要改用单进程部署") || !strings.Contains(err.Error(), "plugin drivers") {
				t.Fatalf("插件渠道下拆分部署应拒绝启动并说明需要单进程部署，得到: %v", err)
			}
			inst.db.Client.SupplyConnection.DeleteOneID(conn.ID).ExecX(ctx)

			req := inst.db.Client.PluginRequirement.Create().SetID(1).SetPluginID("demo-gate").SetSubsiteID(0).
				SetProductID(1).SetRequired(true).SaveX(ctx)
			_, err = startPluginHost(ctx, inst.deps.Plugins, mode, inst.root)
			if err == nil || !strings.Contains(err.Error(), "需要改用单进程部署") || !strings.Contains(err.Error(), "plugin requirements") {
				t.Fatalf("插件购买限制下拆分部署应拒绝启动并说明需要单进程部署，得到: %v", err)
			}
			inst.db.Client.PluginRequirement.DeleteOneID(req.ID).ExecX(ctx)

			closeHost, err = startPluginHost(ctx, inst.deps.Plugins, mode, inst.root)
			if err != nil {
				t.Fatalf("清掉插件状态后拆分部署不应报错: %v", err)
			}
			closeHost()
		})
	}
}

// 经过 serve 的真实启动路径：-mode api 且库里有插件渠道时，runServe 必须在 app.Run 之前拒绝启动。
func TestRunServeAPIModeRejectsPluginDriverConnection(t *testing.T) {
	dir := t.TempDir()
	confDir := filepath.Join(dir, "configs")
	if _, err := ensureBootstrapConfig(confDir); err != nil {
		t.Fatal(err)
	}
	// 引导配置的库路径相对工作目录，改成临时目录下的绝对路径。
	path := filepath.Join(confDir, "config.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "zcard.db")
	patched := strings.Replace(string(raw), "source: file:data/zcard.db", "source: file:"+db, 1)
	if patched == string(raw) {
		t.Fatal("引导配置模板的库路径已变化，需同步本用例")
	}
	if err := os.WriteFile(path, []byte(patched), 0o600); err != nil {
		t.Fatal(err)
	}

	oldMode, oldSplit, oldBuild := appMode, plugin.SplitMode, plugin.BuildVersion
	t.Cleanup(func() {
		appMode, plugin.SplitMode, plugin.BuildVersion = oldMode, oldSplit, oldBuild
		settings.SetConfDir("configs")
	})

	ctx := context.Background()
	bc, err := loadBootstrap(confDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrationsIfEnabled(ctx, bc); err != nil {
		t.Fatal(err)
	}
	d, closeDB, err := data.NewData(bc.Data)
	if err != nil {
		t.Fatal(err)
	}
	d.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:demo-driver").
		SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
	closeDB()

	err = runServe([]string{"-conf", confDir, "-mode", "api"})
	if err == nil || !strings.Contains(err.Error(), "需要改用单进程部署") {
		t.Fatalf("api 模式下有插件渠道时 serve 应拒绝启动并说明需要单进程部署，得到: %v", err)
	}
	if appMode != string(server.ModeAPI) || !plugin.SplitMode {
		t.Fatalf("serve 未按 -mode api 进入拆分部署: appMode=%s split=%v", appMode, plugin.SplitMode)
	}
}

// 回滚守卫的插件状态探测：按标记里的配置目录打开库（SQLite 相对路径在工作目录找不到时按程序目录找），
// 已装插件（未卸载）、插件渠道、必需的插件购买要求任一存在即为有插件状态。
func TestProbePluginStateForRollbackGuard(t *testing.T) {
	dir := t.TempDir()
	confDir := filepath.Join(dir, "configs")
	if _, err := ensureBootstrapConfig(confDir); err != nil {
		t.Fatal(err)
	}
	bc, err := loadBootstrap(confDir)
	if err != nil {
		t.Fatal(err)
	}
	if bc.Data.Database.Source != "file:data/zcard.db" {
		t.Fatalf("引导配置模板的库路径已变化，需同步本用例: %s", bc.Data.Database.Source)
	}
	// 迁移写到程序目录（配置目录上级）下的 data/zcard.db；测试工作目录下没有这个文件。
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	bc.Data.Database.Source = "file:" + filepath.Join(dir, "data", "zcard.db")
	ctx := context.Background()
	if err := applyMigrationsIfEnabled(ctx, bc); err != nil {
		t.Fatal(err)
	}
	d, closeDB, err := data.NewData(bc.Data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeDB)

	expect := func(want bool, why string) {
		t.Helper()
		got, err := probePluginState(ctx, confDir)
		if err != nil || got != want {
			t.Fatalf("%s：期望插件状态 %v，得到 %v（%v）", why, want, got, err)
		}
	}
	expect(false, "新库")

	p := d.Client.InstalledPlugin.Create().SetID(1).SetPluginID("demo-gate").SaveX(ctx)
	expect(true, "已装插件")
	d.Client.InstalledPlugin.UpdateOneID(p.ID).SetUninstalled(true).ExecX(ctx)
	expect(false, "插件已卸载")

	conn := d.Client.SupplyConnection.Create().SetName("插件渠道").SetDriver("plugin:demo-driver").
		SetBaseURL("https://upstream.example").SetCredentials([]byte("{}")).SaveX(ctx)
	expect(true, "插件渠道")
	d.Client.SupplyConnection.DeleteOneID(conn.ID).ExecX(ctx)

	req := d.Client.PluginRequirement.Create().SetID(1).SetPluginID("demo-gate").SetSubsiteID(0).
		SetProductID(1).SetRequired(true).SaveX(ctx)
	expect(true, "插件购买要求")
	d.Client.PluginRequirement.DeleteOneID(req.ID).ExecX(ctx)
	expect(false, "清掉插件状态")

	// 库文件不存在时报错，不得新建空库。
	missing := filepath.Join(t.TempDir(), "configs")
	if _, err := ensureBootstrapConfig(missing); err != nil {
		t.Fatal(err)
	}
	if _, err := probePluginState(ctx, missing); err == nil {
		t.Fatal("库文件不存在时探测应报错")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(missing), "data", "zcard.db")); !os.IsNotExist(err) {
		t.Fatal("探测不得新建空库")
	}
}
