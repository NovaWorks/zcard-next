package settings

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/setting"
	"github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
)

type installTransport struct {
	transport.Transporter
	token string
}
type installHeader struct {
	transport.Header
	token string
}

func (t installTransport) RequestHeader() transport.Header { return installHeader{token: t.token} }
func (h installHeader) Get(key string) string {
	if key == "X-ZCard-Install-Token" {
		return h.token
	}
	return ""
}
func installContext(token string) context.Context {
	return transport.NewServerContext(context.Background(), installTransport{token: token})
}

func TestWebInstallLifecycle(t *testing.T) {
	t.Chdir(t.TempDir())
	d, _, _ := i18nTestData(t)
	ctx := context.Background()
	s := NewAdminInstallService(d)
	if !s.PrepareWebInstall(ctx) {
		t.Fatal("fresh installation disabled")
	}
	info, err := os.Stat(installTokenPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("installation code permissions")
	}
	b, err := os.ReadFile(installTokenPath)
	token := strings.TrimSpace(string(b))
	if err != nil || len(token) != 64 {
		t.Fatal("missing installation code")
	}
	req := &adminv1.PerformInstallRequest{AdminUsername: "local-admin", AdminPassword: "local-test-password", Dialect: "sqlite"}
	for _, bad := range []context.Context{ctx, installContext(""), installContext("incorrect")} {
		if _, err := s.TestInstallConnection(bad, nil); errors.Code(err) != 403 {
			t.Fatal(err)
		}
		if _, err := s.PerformInstall(bad, req); errors.Code(err) != 403 {
			t.Fatal(err)
		}
	}
	s = NewAdminInstallService(d)
	if !s.PrepareWebInstall(ctx) || s.token == token {
		t.Fatal("installation code not rotated on restart")
	}
	if _, err := s.TestInstallConnection(installContext(token), nil); errors.Code(err) != 403 {
		t.Fatal("old code accepted")
	}
	auth := installContext(s.token)
	reply, err := s.TestInstallConnection(auth, &adminv1.TestInstallConnectionRequest{})
	if err != nil || reply.Ok || strings.Contains(reply.Message, "不能为空") {
		t.Fatal("raw validation error returned", err)
	}
	if _, err := s.TestInstallConnection(auth, nil); errors.Code(err) != 429 {
		t.Fatal("missing connection throttle", err)
	}
	var wg sync.WaitGroup
	result := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.PerformInstall(auth, req)
			if err == nil {
				result <- 200
			} else {
				result <- errors.Code(err)
			}
		}()
	}
	wg.Wait()
	if a, b := <-result, <-result; !((a == 200 && b == 404) || (b == 200 && a == 404)) {
		t.Fatal(a, b)
	}
	if _, err := os.Stat(installTokenPath); !os.IsNotExist(err) {
		t.Fatal("code retained")
	}
	if d.Client.AdminUser.Query().CountX(ctx) != 1 {
		t.Fatal("unexpected administrator count")
	}
	for _, svc := range []*AdminInstallService{s, NewAdminInstallService(d)} {
		if svc.PrepareWebInstall(ctx) {
			t.Fatal("installer reopened")
		}
		if _, err := svc.GetInstallStatus(auth, nil); errors.Code(err) != 404 {
			t.Fatal(err)
		}
		if _, err := svc.PerformInstall(auth, req); errors.Code(err) != 404 {
			t.Fatal(err)
		}
		if _, err := svc.TestInstallConnection(auth, nil); errors.Code(err) != 404 {
			t.Fatal(err)
		}
	}
	d.Client.Setting.Delete().Where(setting.Group("ops"), setting.Key("installed_at")).ExecX(ctx)
	if NewAdminInstallService(d).PrepareWebInstall(ctx) {
		t.Fatal("installer reopened with existing admin")
	}
	if err := d.DB.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.WebInstalled(ctx); !ok || err != nil {
		t.Fatal("lost closed state")
	}
}

func TestWebInstallDatabaseFailure(t *testing.T) {
	t.Chdir(t.TempDir())
	d, _, _ := i18nTestData(t)
	if err := d.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s := NewAdminInstallService(d)
	ctx := context.Background()
	if s.PrepareWebInstall(ctx) {
		t.Fatal("unknown state opened installer")
	}
	if _, err := s.GetInstallStatus(ctx, nil); errors.Code(err) != 503 {
		t.Fatal(err)
	}
	if _, err := s.PerformInstall(ctx, nil); errors.Code(err) != 503 {
		t.Fatal(err)
	}
	if _, err := s.TestInstallConnection(ctx, nil); errors.Code(err) != 503 {
		t.Fatal(err)
	}
	if _, err := os.Stat(installTokenPath); !os.IsNotExist(err) {
		t.Fatal("code created on failure")
	}
}
