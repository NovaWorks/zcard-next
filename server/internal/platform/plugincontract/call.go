package plugincontract

import "encoding/json"

// Call 描述一次按能力和操作的调用，全部用 JSON 表达，不出现脚本引擎的概念。
type Call struct {
	Capability string          // 如 CapabilitySupplyAdapter
	Operation  string          // 如 OpCreateOrder
	BaseURL    string          // 出站白名单的来源；能力不需要出站时留空
	Context    json.RawMessage // 传给脚本的第一个参数
	Input      json.RawMessage // 传给脚本的第二个参数
	Secrets    []string        // 日志里要遮蔽的值
}

// CallError 是脚本用 host.fail 明确返回的错误。
type CallError struct {
	Code    string `json:"code"`
	Message string `json:"message"` // 由调用方（运行时）截断到 256 字符
}

// Reply 是一次调用的结果。
type Reply struct {
	Output       json.RawMessage // 成功时脚本返回值的 JSON
	Error        *CallError      // 脚本用 host.fail 明确返回的错误
	RequestsSent int             // 本次操作已发出的出站请求数；出错时同样有效
}

// CapabilityGlobal 返回能力对应的脚本全局对象名。
func CapabilityGlobal(capability string) (name string, ok bool) {
	switch capability {
	case CapabilitySupplyAdapter:
		return "driver", true
	case CapabilityHTTPRoute:
		return "routes", true
	}
	return "", false
}

// RestrictedOperation 报告该操作是否受限（在途订单只放行查单与回调校验）。
func RestrictedOperation(capability, operation string) bool {
	return capability == CapabilitySupplyAdapter && (operation == OpGetOrder || operation == OpVerifyCallback)
}
