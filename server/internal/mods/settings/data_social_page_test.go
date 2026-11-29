package settings

import (
	"context"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func TestServicePageRouteCannotBeOverwrittenByGenericSettings(t *testing.T) {
	d, svc, _ := i18nTestData(t)
	ctx := context.Background()
	d.Client.Setting.Create().SetGroup(data.SocialPageRouteGroup).SetKey("claimed-service").SetValue([]byte(`42`)).ExecX(ctx)
	_, err := svc.UpdateSetting(ctx, &adminv1.UpdateSettingRequest{Group: "site", Key: "admin_path", ValueJson: `"/claimed-service/private"`})
	if kerrors.Reason(err) != "settings.INVALID_VALUE" {
		t.Fatal("private admin path shadowed a service page", err)
	}
	_, err = svc.UpdateSetting(ctx, &adminv1.UpdateSettingRequest{Group: data.SocialPageRouteGroup, Key: "claimed-service", ValueJson: `99`})
	if kerrors.Reason(err) != "settings.INVALID_KEY" {
		t.Fatal("generic settings changed route ownership", err)
	}
}
