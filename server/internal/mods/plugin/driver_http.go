package plugin

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// driverImpactOrderLimit 是影响范围接口返回的未完结订单号上限。
const driverImpactOrderLimit = 1000

type driverImpact struct {
	Connections []DriverConnection `json:"connections"`
	Total       int                `json:"open_orders_total"`
	OrderIDs    []string           `json:"open_order_ids"`
	Truncated   bool               `json:"truncated"`
}

// RegisterDrivers 注册两条手写只读路由；必须先于生成的路由注册，否则 /plugins/drivers 会被带路径参数的路由截走。
func (s *AdminPluginService) RegisterDrivers(srv *khttp.Server) {
	r := srv.Route("/")
	r.GET("/api/v1/admin/plugins/drivers", func(c khttp.Context) error {
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminPluginService/ListPluginDrivers")
		out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
			if _, err := s.authorize(ctx, "supply:read", false, false); err != nil {
				return nil, err
			}
			drivers, err := s.manager.Drivers(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"drivers": drivers}, nil
		})(c, nil)
		if err != nil {
			return err
		}
		return c.Result(http.StatusOK, out)
	})
	r.GET("/api/v1/admin/plugins/{id}/driver-impact", func(c khttp.Context) error {
		khttp.SetOperation(c, "/zcard.api.admin.v1.AdminPluginService/GetPluginDriverImpact")
		id := c.Vars().Get("id")
		out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
			if _, err := s.authorize(ctx, "plugin:manage", true, false); err != nil {
				return nil, err
			}
			return s.driverImpact(ctx, id)
		})(c, nil)
		if err != nil {
			return err
		}
		return c.Result(http.StatusOK, out)
	})
}

func (s *AdminPluginService) driverImpact(ctx context.Context, pluginID string) (driverImpact, error) {
	conns, err := s.manager.repo.driverConnections(ctx, pluginID)
	if err != nil {
		return driverImpact{}, errors.InternalServer("plugin.DRIVER_IMPACT", "查询渠道影响范围失败")
	}
	total, ids, err := s.manager.repo.openDriverOrders(ctx, pluginID, driverImpactOrderLimit)
	if err != nil {
		return driverImpact{}, errors.InternalServer("plugin.DRIVER_IMPACT", "查询渠道影响范围失败")
	}
	out := driverImpact{Connections: conns, Total: total, OrderIDs: make([]string, 0, len(ids)), Truncated: total > len(ids)}
	for _, id := range ids {
		out.OrderIDs = append(out.OrderIDs, strconv.FormatUint(id, 10))
	}
	return out, nil
}
