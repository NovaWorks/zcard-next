// Package port 只暴露稳定的实例标识，不暴露核心授权。
package port

import "context"

// InstanceIdentity 实例标识读取（插件授权绑定实例用）。
type InstanceIdentity interface {
	InstanceID(context.Context) (string, error)
}
