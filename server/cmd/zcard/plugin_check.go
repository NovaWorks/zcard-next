package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin"
	"github.com/NovaWorks/zcard-next/server/internal/platform/instancepath"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginstorage"
)

// runPluginHostCheck 只读预检（替换二进制或容器镜像前使用）：检查已装插件能否被当前程序加载。
// 不迁移库结构、不执行插件、不生成密钥、不做对账。
func runPluginHostCheck(args []string) error {
	fs := flag.NewFlagSet("plugin-host-check", flag.ContinueOnError)
	dir := fs.String("conf", "configs", "已有实例的配置目录（省略时为程序真实目录/configs）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := instancepath.Apply(fs, dir); err != nil {
		return err
	}
	bc, err := loadBootstrap(*dir)
	if err != nil {
		return err
	}
	if bc.Data == nil {
		return fmt.Errorf("缺少数据库配置（data）")
	}
	root, err := pluginstorage.ResolveRoot(*dir, bc.Data.PluginDataDir)
	if err != nil {
		return err
	}
	bc.Data.PluginDataDir = root
	d, closeDB, err := data.NewData(bc.Data)
	if err != nil {
		return err
	}
	defer closeDB()
	plugin.BuildVersion = orDev(Version)
	p, err := plugin.ProvideFilePackages(bc.Data)
	if err != nil {
		return err
	}
	m := plugin.NewManager(plugin.NewRepo(d, plugin.NewCoordinator(), nil), p, nil)
	if err := m.CheckCoreCompatibility(context.Background()); err != nil {
		return err
	}
	fmt.Println("plugin-host-v1: compatible")
	return nil
}

// probePluginState 供二进制替换守卫调用（updater.SetPluginStateProbe）：按守卫标记记录的
// 配置目录只读打开数据库，报告是否存在插件状态。没有插件状态时守卫放行回滚到旧版本。
// 只查库，不加载插件包、不建目录；SQLite 库文件不存在时报错而不是新建空库。
func probePluginState(ctx context.Context, configDir string) (bool, error) {
	bc, err := loadBootstrap(configDir)
	if err != nil {
		return false, err
	}
	if bc.Data == nil {
		return false, fmt.Errorf("缺少数据库配置（data）")
	}
	if err := locateSQLite(bc.Data, configDir); err != nil {
		return false, err
	}
	d, closeDB, err := data.NewData(bc.Data)
	if err != nil {
		return false, err
	}
	defer closeDB()
	return pluginStateOf(ctx, d)
}

// pluginStateOf 与拆分部署检查同源的插件状态查询（见 Manager.HasPluginState）。
func pluginStateOf(ctx context.Context, d *data.Data) (bool, error) {
	return plugin.NewManager(plugin.NewRepo(d, plugin.NewCoordinator(), nil), nil, nil).HasPluginState(ctx)
}

// locateSQLite 解析 SQLite 相对路径：serve 以工作目录为基准（隐式 -conf 时即程序目录），
// 而 self-update 可能从任意目录执行，故工作目录下找不到时再按配置目录的上级（程序目录）找；
// 两处都没有则报错，避免驱动在错误位置新建空库。
func locateSQLite(c *conf.Data, configDir string) error {
	db := c.Database
	if db == nil || !strings.EqualFold(db.Driver, "sqlite") || !strings.HasPrefix(db.Source, "file:") {
		return nil
	}
	path, params, _ := strings.Cut(strings.TrimPrefix(db.Source, "file:"), "?")
	if path == "" || path == ":memory:" || filepath.IsAbs(path) {
		return nil
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	alt := filepath.Join(filepath.Dir(configDir), path)
	if _, err := os.Stat(alt); err != nil {
		return fmt.Errorf("找不到 SQLite 数据库文件 %s: %w", path, err)
	}
	db.Source = "file:" + alt
	if params != "" {
		db.Source += "?" + params
	}
	return nil
}
