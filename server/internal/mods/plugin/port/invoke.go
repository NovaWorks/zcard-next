package port

import (
	"context"

	"github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// InvokingRuntime 是支持“按能力和操作调用”的已准备运行时。
type InvokingRuntime interface {
	PreparedRuntime
	Invoke(context.Context, plugincontract.Call) (plugincontract.Reply, error)
}

// InvokingLease 固定一个代次直到 Release；Restricted 为真时只放行受限操作（查单、回调验签）。
type InvokingLease interface {
	Generation() uint64
	Restricted() bool
	Invoke(context.Context, plugincontract.Call) (plugincontract.Reply, error)
	Release()
}
