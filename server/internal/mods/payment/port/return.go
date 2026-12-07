package port

import (
	"context"
	"strings"
)

type rechargeReturnContext struct{}

// DefaultRechargeReturnPath 是未指定或指定不合法时的充值回跳路径。
const DefaultRechargeReturnPath = "/member?tab=recharge"

// WithRechargeReturnPath 由调用方指定充值完成后的回跳路径（例如市场结账页回到原处）。
func WithRechargeReturnPath(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, rechargeReturnContext{}, path)
}

// RechargeReturnPath 返回调用方指定的回跳路径；只接受以 "/" 开头、不以 "//" 开头、
// 不含反斜杠与控制字符、长度不超过 1024 的同站相对路径，其余一律回落为默认值。
func RechargeReturnPath(ctx context.Context) string {
	path, _ := ctx.Value(rechargeReturnContext{}).(string)
	if path == "" || len(path) > 1024 || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsRune(path, '\\') {
		return DefaultRechargeReturnPath
	}
	for _, r := range path {
		if r <= ' ' || r == 0x7f {
			return DefaultRechargeReturnPath
		}
	}
	return path
}
