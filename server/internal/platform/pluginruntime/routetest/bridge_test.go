package routetest_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/dop251/goja"
)

// fakeWindow 给 zcard-bridge.js 一个最小的浏览器环境（全局对象充当 window）：parent.postMessage 记下发出的消息，
// deliver 模拟宿主回消息。
const fakeWindow = `
var window = this;
var posted = [], listeners = [], logged = [];
var console = { error: function (e) { logged.push(String(e)); } };
var parent = { postMessage: function (m, origin) { posted.push({ m: JSON.parse(JSON.stringify(m)), origin: origin }); } };
function addEventListener(type, fn) { if (type === 'message') listeners.push(fn); }
function deliver(data, source) { listeners.forEach(function (fn) { fn({ source: source === undefined ? parent : source, data: data }); }); }
function reply(id, ok, payload) {
  var m = { proto: 'zcard-bridge', v: 1, kind: 'response', id: id, ok: ok };
  if (ok) m.result = payload; else m.error = payload;
  deliver(m);
}
var settled = {};
function track(name, p) { p.then(function (r) { settled[name] = { ok: true, value: r }; }, function (e) { settled[name] = { ok: false, code: e.code, message: e.message, status: e.status, isError: e instanceof Error }; }); }
`

func bridgeVM(t *testing.T) *goja.Runtime {
	t.Helper()
	src, err := os.ReadFile(examples + "sdk/zcard-bridge.js")
	if err != nil {
		t.Fatal(err)
	}
	vm := goja.New()
	if _, err = vm.RunString(fakeWindow); err != nil {
		t.Fatal(err)
	}
	if _, err = vm.RunScript("zcard-bridge.js", string(src)); err != nil {
		t.Fatal(err)
	}
	return vm
}

// run 执行一段脚本并返回最后一个表达式的 JSON 文本（Promise 回调在每次 RunString 结束时执行）。
func run(t *testing.T, vm *goja.Runtime, code string) string {
	t.Helper()
	v, err := vm.RunString(code)
	if err != nil {
		t.Fatalf("%s: %v", code, err)
	}
	if v == nil || goja.IsUndefined(v) {
		return ""
	}
	out, err := vm.RunString("JSON.stringify")
	if err != nil {
		t.Fatal(err)
	}
	fn, _ := goja.AssertFunction(out)
	s, err := fn(goja.Undefined(), v)
	if err != nil {
		t.Fatal(err)
	}
	return s.String()
}

func expect(t *testing.T, vm *goja.Runtime, code, want string) {
	t.Helper()
	if got := run(t, vm, code); got != want {
		t.Fatalf("%s\n得到 %s\n期望 %s", code, got, want)
	}
}

// 请求的信封与各方法的参数逐字符合 BRIDGE_PROTOCOL.md。
func TestBridgeRequests(t *testing.T) {
	vm := bridgeVM(t)
	run(t, vm, `track('call', ZcardBridge.call('send', {text: '你好'}));
track('get', ZcardBridge.call('history', null, {method: 'GET', query: {after: '0'}}));
track('nobody', ZcardBridge.call('ping'));
ZcardBridge.context(); ZcardBridge.resize({height: 600}); ZcardBridge.setBadge(3); ZcardBridge.close();
ZcardBridge.toast('已保存', 'success'); ZcardBridge.toast('提示');`)
	expect(t, vm, `posted.map(function (p) { return p.origin; }).join(',')`, `"*,*,*,*,*,*,*,*,*"`)
	expect(t, vm, `posted.map(function (p) { return p.m; })`, `[`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r1","method":"call","params":{"route":"send","body":{"text":"你好"}}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r2","method":"call","params":{"route":"history","method":"GET","query":{"after":"0"},"body":null}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r3","method":"call","params":{"route":"ping"}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r4","method":"context"},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r5","method":"resize","params":{"height":600}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r6","method":"setBadge","params":{"count":3}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r7","method":"close"},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r8","method":"toast","params":{"message":"已保存","type":"success"}},`+
		`{"proto":"zcard-bridge","v":1,"kind":"request","id":"r9","method":"toast","params":{"message":"提示"}}]`)

	// 成功给 result；失败给带 code、message、status 的 Error；没有 result 时为 null。
	run(t, vm, `reply('r1', true, {sent: 1});
reply('r2', false, {code: 'plugin.ROUTE_REJECTED', message: '太长了', status: 422});
reply('r3', true);`)
	expect(t, vm, `settled`, `{"call":{"ok":true,"value":{"sent":1}},"get":{"ok":false,"code":"plugin.ROUTE_REJECTED","message":"太长了","status":422,"isError":true},"nobody":{"ok":true,"value":null}}`)

	// 宿主自己的错误没有 status；坏的错误对象按 bridge.BAD_RESPONSE。
	run(t, vm, `track('net', ZcardBridge.call('send')); track('bad', ZcardBridge.call('send'));`)
	run(t, vm, `reply('r10', false, {code: 'bridge.NETWORK', message: '请求超时'}); reply('r11', false, null);`)
	expect(t, vm, `[settled.net, settled.bad]`, `[{"ok":false,"code":"bridge.NETWORK","message":"请求超时","isError":true},{"ok":false,"code":"bridge.BAD_RESPONSE","message":"bridge.BAD_RESPONSE","isError":true}]`)
}

// 只处理来自 window.parent、proto 与 v 都匹配的消息；每个请求只结算一次；未知 ID 忽略。
func TestBridgeIgnoresForeignMessages(t *testing.T) {
	vm := bridgeVM(t)
	run(t, vm, `track('a', ZcardBridge.call('send'));`)
	run(t, vm, `var other = {};
deliver({proto: 'zcard-bridge', v: 1, kind: 'response', id: 'r1', ok: true, result: 'forged'}, other);
deliver({proto: 'other', v: 1, kind: 'response', id: 'r1', ok: true, result: 'proto'});
deliver({proto: 'zcard-bridge', v: 2, kind: 'response', id: 'r1', ok: true, result: 'v2'});
deliver('text'); deliver(null);
reply('r99', true, 'unknown');`)
	expect(t, vm, `settled.a === undefined`, `true`)
	run(t, vm, `reply('r1', true, 'real'); reply('r1', true, 'again');`)
	expect(t, vm, `settled.a`, `{"ok":true,"value":"real"}`)
}

// 事件：按名字分发，不认识的事件与 Object 原型上的名字都忽略；处理函数抛错不影响别的处理函数；可以取消订阅。
func TestBridgeEvents(t *testing.T) {
	vm := bridgeVM(t)
	run(t, vm, `var seen = [];
var off = ZcardBridge.on('visibility', function (d) { seen.push(['a', d.visible]); });
ZcardBridge.on('visibility', function () { throw new Error('boom'); });
ZcardBridge.on('visibility', function (d) { seen.push(['b', d.visible]); });
function event(name, data) { deliver({proto: 'zcard-bridge', v: 1, kind: 'event', event: name, data: data}); }
event('visibility', {visible: false}); event('unknown', {}); event('constructor', {}); event('__proto__', {});
off(); event('visibility', {visible: true});`)
	expect(t, vm, `seen`, `[["a",false],["b",false],["b",true]]`)
	expect(t, vm, `logged.length`, `2`)
}

// 页面不在宿主 iframe 里时立即失败，不发消息。
func TestBridgeNotEmbedded(t *testing.T) {
	vm := bridgeVM(t)
	run(t, vm, `window.parent = window; track('x', ZcardBridge.context());`)
	expect(t, vm, `[settled.x.code, posted.length]`, `["bridge.NOT_EMBEDDED",0]`)
}

// 骨架与示例插件里的副本必须与 SDK 原件逐字节相同（插件把 SDK 复制进 ui/）。
func TestBridgeCopiesMatch(t *testing.T) {
	want, err := os.ReadFile(examples + "sdk/zcard-bridge.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sdk/ui-skeleton/ui/zcard-bridge.js", "telegram-support/ui/zcard-bridge.js"} {
		got, err := os.ReadFile(examples + name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s 与 sdk/zcard-bridge.js 不一致，请重新复制", name)
		}
	}
}
