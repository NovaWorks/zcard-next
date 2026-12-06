package pluginruntime

import (
	"errors"

	"github.com/dop251/goja"
)

// installRouteHost 装配插件接口与 onConfigure 才有的宿主函数：host.reject、host.config、host.store。
func (s *hostState) installRouteHost(vm *goja.Runtime, host *goja.Object, stringify goja.Value) error {
	s.define(host, "reject", func(call goja.FunctionCall) goja.Value {
		msg, ok := call.Argument(0).Export().(string)
		if !ok {
			s.halt(reasonFailed)
			return goja.Undefined()
		}
		s.mu.Lock()
		if s.reject == nil {
			// 原因会展示给管理员或作为接口的出错原因：先遮蔽凭据与敏感设置再截断。
			s.reject = &RejectError{Message: truncateRunes(redact(msg, s.call.Secrets), maxFailMessageRunes)}
		}
		s.mu.Unlock()
		s.halt(reasonReject)
		return goja.Undefined()
	})
	config := vm.NewObject()
	s.define(config, "get", func(call goja.FunctionCall) goja.Value {
		raw, ok := s.config[argText(call.Argument(0))]
		if !ok {
			return goja.Null()
		}
		v, err := s.jsonParse(goja.Undefined(), vm.ToValue(string(raw)))
		if err != nil {
			var ie *goja.InterruptedError
			if errors.As(err, &ie) {
				panic(ie)
			}
			throwHost(hostBadEncoding, "invalid config value")
		}
		return v
	})
	store := vm.NewObject()
	if err := s.installStore(store, stringify); err != nil {
		return err
	}
	if err := host.Set("config", config); err != nil {
		return err
	}
	return host.Set("store", store)
}
