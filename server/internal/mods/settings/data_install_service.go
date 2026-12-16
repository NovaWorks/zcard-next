package settings

// 在线安装服务（Web /install 表单后端）：复用 Install()（单事务种子 + 管理员）。
// 首次安装须持有服务器安装码。安装完成后关闭全部安装 API。

import (
	"context"
	"time"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"

	"github.com/go-kratos/kratos/v3/errors"
	"google.golang.org/protobuf/types/known/emptypb"
)

// serverVersion 构建注入（http.server 同源 Version；链接期由 main 设置）。
var serverVersion = "dev"

// SetServerVersion 供启动链注入构建版本（cmd main 调用）。
func SetServerVersion(v string) { serverVersion = v }

// ServerVersion 当前构建版本（update 模块 status 面用——进程重启后自然为新值）。
func ServerVersion() string { return serverVersion }

// AdminInstallService 在线安装服务。
type AdminInstallService struct {
	adminv1.UnimplementedAdminInstallServiceServer
	data *data.Data
	webInstaller
}

// NewAdminInstallService 构造。
func NewAdminInstallService(d *data.Data) *AdminInstallService {
	return &AdminInstallService{data: d}
}

// GetInstallStatus only reports readiness before installation.
func (s *AdminInstallService) GetInstallStatus(ctx context.Context, _ *emptypb.Empty) (*adminv1.InstallStatusReply, error) {
	installed, err := s.WebInstalled(ctx)
	if err != nil {
		return nil, err
	}
	if installed {
		return nil, errors.NotFound("settings.INSTALL_CLOSED", "安装入口已关闭")
	}
	return &adminv1.InstallStatusReply{DatabaseOk: true, MigrationsOk: true}, nil
}

// PerformInstall consumes the server-local code on success.
// dialect=sqlite（或缺省）：当前库直装（零依赖体验不变）；
// dialect=mysql/postgres：校验连接（库不存在自动建）→ 写覆盖配置 + 待装凭据
// → 响应 restart_required 并自重启（新库迁移后补装完成；前端轮询至 installed）。
func (s *AdminInstallService) PerformInstall(ctx context.Context, req *adminv1.PerformInstallRequest) (*adminv1.InstallStatusReply, error) {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	if err := s.authorizeInstall(ctx); err != nil {
		return nil, err
	}
	admin := InstallInput{
		AdminUsername: req.GetAdminUsername(),
		AdminPassword: req.GetAdminPassword(),
		SiteName:      req.GetSiteName(),
		SiteURL:       req.GetSiteUrl(),
	}
	// 库切换分支：mysql/postgres → 校验 + 落盘 + 自重启（不在当前库安装）
	if d := req.GetDialect(); d == "mysql" || d == "postgres" {
		// 管理员入参先行校验（弱密码不落盘、不重启）
		if len(admin.AdminPassword) < 8 {
			return nil, errors.BadRequest("settings.WEAK_PASSWORD", "管理员密码至少 8 位")
		}
		sw := dbSwitchInput{
			Dialect: d, Host: req.GetDbHost(), Port: req.GetDbPort(),
			User: req.GetDbUser(), Password: req.GetDbPassword(), Name: req.GetDbName(),
			RedisAddr: req.GetRedisAddr(), RedisPassword: req.GetRedisPassword(),
		}
		if err := validateSwitch(ctx, sw); err != nil {
			return nil, errors.BadRequest("settings.DB_SWITCH_INVALID", "请检查数据库和 Redis 配置、连接和权限")
		}
		if err := writeSwitchFiles(sw, admin); err != nil {
			return nil, errors.InternalServer("settings.DB_SWITCH_FAILED", "写入安装配置失败，请检查目录权限")
		}
		s.finishWebInstall(true)
		scheduleSelfRestart(800 * time.Millisecond)
		return &adminv1.InstallStatusReply{Installed: false, RestartRequired: true,
			Dialect: d, Version: serverVersion, DatabaseOk: true, MigrationsOk: true}, nil
	}
	if err := Install(ctx, s.data, admin); err != nil {
		return nil, errors.BadRequest("settings.INSTALL_FAILED", "安装失败，请检查配置与数据库状态")
	}
	s.finishWebInstall(false)
	return &adminv1.InstallStatusReply{Installed: true, Dialect: string(s.data.Dialect), DatabaseOk: true, MigrationsOk: true}, nil
}

// TestInstallConnection 测试目标库/Redis 连通（向导「测试连接」；库不存在自动建）。
func (s *AdminInstallService) TestInstallConnection(ctx context.Context, req *adminv1.TestInstallConnectionRequest) (*adminv1.TestInstallConnectionReply, error) {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	if err := s.authorizeInstall(ctx); err != nil {
		return nil, err
	}
	if time.Since(s.lastTest) < time.Second {
		return nil, errors.New(429, "settings.INSTALL_RATE_LIMIT", "请稍后再测试连接")
	}
	s.lastTest = time.Now()

	sw := dbSwitchInput{
		Dialect: req.GetDialect(), Host: req.GetDbHost(), Port: req.GetDbPort(),
		User: req.GetDbUser(), Password: req.GetDbPassword(), Name: req.GetDbName(),
		RedisAddr: req.GetRedisAddr(), RedisPassword: req.GetRedisPassword(),
	}
	if err := validateSwitch(ctx, sw); err != nil {
		return &adminv1.TestInstallConnectionReply{Ok: false, Message: "请检查数据库和 Redis 配置、连接和权限"}, nil
	}
	return &adminv1.TestInstallConnectionReply{Ok: true, Message: "数据库与 Redis 连接成功"}, nil
}
