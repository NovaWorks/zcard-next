package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/NovaWorks/zcard-next/server/internal/mods/plugin/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// 插件设置与删除数据的权限点（authz/permissions.go 里登记）。
const (
	permPluginUse       = "plugin:use"       // 读设置（也覆盖后台插件接口与界面清单）
	permPluginConfigure = "plugin:configure" // 保存设置（裁定 R18：默认只有超管，不授予运营与客服）
	permPluginManage    = "plugin:manage"    // 删除已卸载插件的数据（主站实例超管）
)

// settingsRequest 是 PUT .../settings 的请求体：{"values": {字段键: JSON 值}}。
type settingsRequest struct {
	Values map[string]json.RawMessage `json:"values"`
}

// RegisterSettings 注册插件设置与删除数据的手写路由（plugin.proto 冻结）；必须先于生成的路由注册。
//
//	GET  /api/v1/admin/plugins/{pluginId}/settings    plugin:use       → SettingsView
//	PUT  /api/v1/admin/plugins/{pluginId}/settings    plugin:configure → SettingsView
//	POST /api/v1/admin/plugins/{pluginId}/data/purge  plugin:manage（主站实例超管）→ {"plugin_id","purged":true}
//
// 设置全站一份，只在主站读写。审计只记路径、操作者与结果，不记请求体（audit 过滤器按路径跳过）。
func (s *AdminPluginService) RegisterSettings(srv *khttp.Server) {
	r := srv.Route("/")
	handle := func(op string, fn func(ctx context.Context, c khttp.Context, id string) (any, error)) khttp.HandlerFunc {
		return func(c khttp.Context) error {
			khttp.SetOperation(c, op)
			id := c.Vars().Get("pluginId")
			out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
				return fn(ctx, c, id)
			})(c, nil)
			if err != nil {
				return err
			}
			return c.Result(http.StatusOK, out)
		}
	}
	r.GET("/api/v1/admin/plugins/{pluginId}/settings", handle("/zcard.api.admin.v1.AdminPluginService/GetPluginSettings", func(ctx context.Context, _ khttp.Context, id string) (any, error) {
		if _, err := s.mainSiteActor(ctx, permPluginUse); err != nil {
			return nil, err
		}
		v, err := s.manager.Settings(ctx, id)
		if err != nil {
			return nil, settingsAPIError(id, err)
		}
		return v, nil
	}))
	r.PUT("/api/v1/admin/plugins/{pluginId}/settings", handle("/zcard.api.admin.v1.AdminPluginService/SavePluginSettings", func(ctx context.Context, c khttp.Context, id string) (any, error) {
		a, err := s.mainSiteActor(ctx, permPluginConfigure)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(http.MaxBytesReader(c.Response(), c.Request().Body, pc.MaxJSONBytes))
		if err != nil {
			return nil, errors.New(413, "plugin.SETTINGS_TOO_LARGE", "设置内容超过大小限制")
		}
		var in settingsRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&in); err != nil {
			return nil, errors.BadRequest("plugin.SETTINGS_INVALID", "设置请求格式不正确")
		}
		v, err := s.manager.SaveSettings(ctx, id, in.Values, a)
		if err != nil {
			return nil, settingsAPIError(id, err)
		}
		return v, nil
	}))
	r.POST("/api/v1/admin/plugins/{pluginId}/data/purge", handle("/zcard.api.admin.v1.AdminPluginService/PurgePluginData", func(ctx context.Context, _ khttp.Context, id string) (any, error) {
		a, err := s.authorize(ctx, permPluginManage, true, false)
		if err != nil {
			return nil, err
		}
		if err = s.manager.PurgeData(ctx, id, a); err != nil {
			return nil, settingsAPIError(id, err)
		}
		return map[string]any{"plugin_id": id, "purged": true}, nil
	}))
}

// mainSiteActor 鉴权并要求主站：插件设置全站一份（设计决定 2），分站管理员不能读写。
func (s *AdminPluginService) mainSiteActor(ctx context.Context, permission string) (port.Actor, error) {
	a, err := s.authorize(ctx, permission, false, false)
	if err != nil {
		return a, err
	}
	if a.SubsiteID != 0 {
		return a, errors.Forbidden("plugin.MAIN_SITE_ONLY", "插件设置只在主站管理")
	}
	return a, nil
}

// settingsAPIError 把设置与删数据的错误换成给后台看的错误：校验原因与插件 host.reject 的原因（已遮蔽）原样给出，
// 其余一律固定文案，不带内部错误原文。
func settingsAPIError(pluginID string, err error) error {
	var invalid *SettingsError
	var reject *pluginruntime.RejectError
	var ce *pc.Error
	switch {
	case stderrors.As(err, &invalid):
		return errors.BadRequest("plugin.SETTINGS_INVALID", invalid.Message)
	case stderrors.As(err, &reject):
		return errors.New(422, "plugin.SETTINGS_REJECTED", reject.Message)
	case stderrors.Is(err, errConfigureFailed):
		return errors.New(422, "plugin.CONFIGURE_FAILED", "插件未能完成设置校验，请稍后重试")
	case stderrors.Is(err, errPluginNotInstalled):
		return errors.NotFound("plugin.NOT_FOUND", "插件未安装")
	case stderrors.Is(err, errPurgeInstalled):
		return errors.Conflict("plugin.NOT_UNINSTALLED", "请先卸载插件，再删除插件数据")
	case stderrors.Is(err, errPurgeBusy):
		return errors.Conflict("plugin.PURGE_BUSY", "插件仍有调用未结束，请稍后重试")
	case stderrors.As(err, &ce):
		return apiError(err)
	}
	slog.Warn("plugin.settings_request_failed", "plugin_id", pluginID, "err", err)
	return errors.InternalServer("plugin.SETTINGS_FAILED", "插件设置操作失败，请稍后重试")
}
