package order

import (
	"context"
	"encoding/json"

	"github.com/go-kratos/kratos/v3/errors"
)

func (uc *OrderUsecase) requireGuestCheckout(ctx context.Context, userID uint64) error {
	if userID != 0 || uc.Settings == nil {
		return nil
	}
	raw, err := uc.Settings.GetJSON(ctx, "trade", "guest_checkout")
	if err != nil {
		return errors.ServiceUnavailable("order.GUEST_CHECKOUT_CONFIG_UNAVAILABLE", "交易设置暂时无法读取，请稍后重试")
	}
	if len(raw) == 0 {
		return nil
	}
	var enabled *bool
	if err := json.Unmarshal(raw, &enabled); err != nil || enabled == nil {
		return errors.ServiceUnavailable("order.GUEST_CHECKOUT_CONFIG_UNAVAILABLE", "交易设置暂时无法读取，请稍后重试")
	}
	if !*enabled {
		return errors.Unauthorized("order.GUEST_CHECKOUT_DISABLED", "请登录后购买")
	}
	return nil
}
