package updater

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ProtectPluginHost 在新宿主对外服务前记录配置目录（<bin>.plugin-host 标记）。
// 此后所有替换路径（含自动回滚）在动文件前都经 checkPluginHost：库里有插件状态时
// 要求候选版本校验已装 v1 契约。标记随二进制备份保留，删除它不是受支持的降级方式。
func ProtectPluginHost(binaryPath, configDir string) error {
	configDir, err := filepath.Abs(configDir)
	if err != nil {
		return err
	}
	path := binaryPath + ".plugin-host"
	if old, e := os.ReadFile(path); e == nil && string(old) == configDir {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".plugin-host-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(configDir); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// PluginStateProbe 由宿主程序注入：按配置目录打开数据库，报告是否存在插件状态
// （已装插件、插件驱动渠道、插件购买要求）。为 nil 时守卫总是要求候选版本通过检查。
var pluginStateProbe func(ctx context.Context, configDir string) (bool, error)

// SetPluginStateProbe 注册插件状态探测函数（main 启动时调用一次）。
func SetPluginStateProbe(probe func(ctx context.Context, configDir string) (bool, error)) {
	pluginStateProbe = probe
}

// checkPluginHost 替换二进制（更新与回滚）前的插件宿主守卫。
// 有守卫标记且当前库存在插件状态时，候选版本必须通过 plugin-host-check；
// 库里没有插件状态时放行（包括回滚到不认识该子命令的 v1.2.144 及更早版本）。
// 探测失败（如数据库不可达）按存在插件状态处理，仍交给候选版本检查。
func checkPluginHost(binaryPath, candidate string) error {
	raw, err := os.ReadFile(binaryPath + ".plugin-host")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	configDir := string(raw)
	if !filepath.IsAbs(configDir) || strings.ContainsAny(configDir, "\r\n") {
		return fmt.Errorf("updater: invalid plugin host guard")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var probeErr error
	if pluginStateProbe != nil {
		active, err := pluginStateProbe(ctx, configDir)
		if err == nil && !active {
			return nil
		}
		probeErr = err
	}
	// 候选版本已由下载路径完成签名/哈希校验；其预检只读数据库与已签名的插件包，不迁移、不对外服务。
	cmd := exec.CommandContext(ctx, candidate, "plugin-host-check", "-conf", configDir)
	if err := cmd.Run(); err != nil {
		if probeErr != nil {
			return fmt.Errorf("updater: 无法确认当前库是否有插件状态（%v），且目标版本未通过 plugin-host-check（不支持插件宿主或与已装插件不兼容），为免绕过插件购买要求已拒绝替换；请恢复数据库连接后重试，或保留当前版本: %w", probeErr, err)
		}
		return fmt.Errorf("updater: 当前库存在插件状态（已装插件、插件渠道或插件购买要求），目标版本未通过 plugin-host-check（不支持插件宿主或与已装插件不兼容），替换会让这些限制失效，已拒绝；请先在后台停用并卸载插件、删除插件渠道与插件购买要求后再回滚，或保留当前版本: %w", err)
	}
	return nil
}
