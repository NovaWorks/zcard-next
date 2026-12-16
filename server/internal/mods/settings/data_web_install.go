package settings

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
)

type webInstaller struct {
	closed     atomic.Bool
	installMu  sync.Mutex
	restarting bool
	token      string
	lastTest   time.Time
}

// A failed query never proves a database is fresh. An existing administrator
// also seals the web wizard if the installation marker was lost.
func (s *AdminInstallService) WebInstalled(ctx context.Context) (bool, error) {
	if s.closed.Load() {
		return true, nil
	}
	c := data.Client(ctx, s.data)
	installed, err := InstallationState(ctx, s.data)
	if err == nil && !installed {
		installed, err = c.AdminUser.Query().Exist(ctx)
	}
	if err != nil {
		return false, errors.ServiceUnavailable("settings.INSTALL_STATE_UNAVAILABLE", "暂时无法确认安装状态")
	}
	if installed {
		s.closed.Store(true)
	}
	return installed, nil
}

const installTokenPath = "data/.install-token"

// PrepareWebInstall is called once before the HTTP listener starts. Never
// read an old token back from disk. Keep it out of URLs, logs and API replies.
func (s *AdminInstallService) PrepareWebInstall(ctx context.Context) bool {
	installed, err := s.WebInstalled(ctx)
	if err != nil {
		slog.Error("无法确认安装状态，网页安装已关闭")
		return false
	}
	if installed {
		removeInstallToken()
		return false
	}
	if err := s.createInstallToken(); err != nil {
		slog.Error("无法写入安装码，网页安装已关闭")
		return false
	}
	slog.Info("首次网页安装需要服务器本地安装码", "file", installTokenPath)
	return true
}

func (s *AdminInstallService) createInstallToken() error {
	dir := filepath.Dir(installTokenPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	value := hex.EncodeToString(b[:])
	file, err := os.CreateTemp(dir, ".install-code-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(value + "\n")
	if err := file.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	if err := os.Rename(file.Name(), installTokenPath); err != nil {
		return err
	}
	s.token = value
	return nil
}

func removeInstallToken() {
	if err := os.Remove(installTokenPath); err != nil && !os.IsNotExist(err) {
		slog.Warn("请手动移除过期安装码文件", "file", installTokenPath)
	}
}

// Called under installMu before validating any network, file or DB options.
func (s *AdminInstallService) authorizeInstall(ctx context.Context) error {
	installed, err := s.WebInstalled(ctx)
	if err != nil {
		return err
	}
	if installed {
		return errors.NotFound("settings.INSTALL_CLOSED", "安装入口已关闭")
	}
	if s.restarting {
		return errors.Conflict("settings.INSTALL_IN_PROGRESS", "安装已提交，正在重启")
	}
	tr, ok := transport.FromServerContext(ctx)
	if !ok || s.token == "" || subtle.ConstantTimeCompare([]byte(s.token), []byte(tr.RequestHeader().Get("X-ZCard-Install-Token"))) != 1 {
		return errors.Forbidden("settings.INSTALL_TOKEN_REQUIRED", "请核对服务器 data/.install-token 中的安装码")
	}
	return nil
}

func (s *AdminInstallService) finishWebInstall(restarting bool) {
	s.restarting = restarting
	s.token = ""
	if !restarting {
		s.closed.Store(true)
	}
	removeInstallToken()
	slog.Info("网页安装已提交，安装码已失效", "restart", restarting)
}
