package pluginruntime

import (
	"math"

	"github.com/dop251/goja"
)

// 宿主抛给脚本的错误码，挂在 Error 对象的 hostCode 属性上。
const (
	hostDestinationDenied = "HOST_DESTINATION_DENIED"
	hostRequestInvalid    = "HOST_REQUEST_INVALID"
	hostRequestLimit      = "HOST_REQUEST_LIMIT"
	hostResponseTooLarge  = "HOST_RESPONSE_TOO_LARGE"
	hostBadEncoding       = "HOST_BAD_ENCODING"
	hostTimeout           = "HOST_TIMEOUT"
	hostNetwork           = "HOST_NETWORK"
)

// hostError 由宿主函数 panic 抛出，经 wrap 转成脚本里的 Error。
// message 只用固定文本：不带请求头、请求体、URL、凭据或底层错误原文。
type hostError struct{ code, message string }

func throwHost(code, message string) { panic(&hostError{code: code, message: message}) }

// wrap 是所有宿主函数的唯一入口：探测期间调用即让探测失败，其余同 guard。
// 宿主函数的计算时间照常计入脚本预算；只有 host.http.request 在等待网络时暂停计时（见 fetch）。
func (s *hostState) wrap(fn func(goja.FunctionCall) goja.Value) func(goja.FunctionCall) goja.Value {
	guarded := s.guard(fn)
	return func(call goja.FunctionCall) goja.Value {
		if s.probe {
			s.halt(reasonInit)
			return goja.Undefined()
		}
		return guarded(call)
	}
}

// guard 把 Go 侧的 panic 一律转成抛给脚本的错误；脚本异常与中断原样交还给 goja。
func (s *hostState) guard(fn func(goja.FunctionCall) goja.Value) func(goja.FunctionCall) goja.Value {
	return func(call goja.FunctionCall) goja.Value {
		defer func() {
			x := recover()
			switch x.(type) {
			case nil:
				return
			case goja.Value, *goja.Exception, *goja.InterruptedError:
				panic(x) // 已是脚本可见的异常或中断，原样交还给 goja
			}
			he, ok := x.(*hostError)
			if !ok {
				he = &hostError{code: hostRequestInvalid, message: "host function failed"}
			}
			panic(s.jsError(he))
		}()
		return fn(call)
	}
}

// define 给 obj 挂一个经 wrap 包装的宿主函数。
func (s *hostState) define(obj *goja.Object, name string, fn func(goja.FunctionCall) goja.Value) {
	_ = obj.Set(name, s.wrap(fn))
}

// jsError 用插件脚本运行前捕获的 Error 构造器生成带 hostCode 的错误对象。
func (s *hostState) jsError(he *hostError) *goja.Object {
	o, err := s.vm.New(s.errorCtor, s.vm.ToValue(he.message))
	if err != nil {
		o = s.vm.NewObject()
		_ = o.Set("message", he.message)
	}
	_ = o.Set("hostCode", he.code)
	return o
}

// argText 只接受字符串原始值。对象（含 String 包装对象）一律拒绝，
// 以免在预算暂停期间回调脚本的 toString、getter 或 Proxy。
func argText(v goja.Value) string {
	if _, isObj := v.(*goja.Object); isObj || !goja.IsString(v) {
		throwHost(hostRequestInvalid, "argument must be a string")
	}
	return v.String()
}

// optText 在参数缺省（undefined）时返回 def。
func optText(v goja.Value, def string) string {
	if goja.IsUndefined(v) {
		return def
	}
	return argText(v)
}

// argInt 只接受整数值的数字原始值，范围 [lo, hi]。
func argInt(v goja.Value, lo, hi int64) int64 {
	var n int64
	ok := goja.IsNumber(v)
	if ok {
		switch x := v.Export().(type) {
		case int64:
			n = x
		case float64:
			ok = x == math.Trunc(x) && math.Abs(x) <= 1<<53
			n = int64(x)
		default:
			ok = false
		}
	}
	if !ok || n < lo || n > hi {
		throwHost(hostRequestInvalid, "argument out of range")
	}
	return n
}
