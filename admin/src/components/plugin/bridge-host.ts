/* 后台插件页面的沙箱通道宿主（协议见 examples/plugins/sdk/BRIDGE_PROTOCOL.md，zcard-bridge v1）。
 * 与前台宿主 server/web/pluginui/bridge-host.js 的检查、错误码逐条一致：
 *   - 只认绑定的这个 iframe（event.source === frame.contentWindow），不看 origin；
 *   - 插件与页面在创建时绑定，消息里不接受插件 ID；
 *   - call 只代发本页面 bridge 列表里的接口；
 *   - 回复只发给该 iframe，消息里从不放令牌；
 *   - 页面自己跳转后（iframe 第二次 load，新文档的 event.source 不变）断开通道，交给使用方（navigated）重建。
 */
import type { BridgeError } from "./route-call";

export interface BridgeHostOptions {
  frame: HTMLIFrameElement;
  bridge: string[];
  call: (
    route: string,
    body: string | null,
    method: "GET" | "POST",
    query: Record<string, string>,
  ) => Promise<unknown>;
  context: () => unknown;
  resize: (width?: number, height?: number) => { width: number; height: number };
  setBadge: (count: number) => void;
  close: () => void;
  toast: (message: string, type: "info" | "success" | "error") => void;
  /** 页面离开入口（iframe 第二次 load）、通道已断开后调用。 */
  navigated?: () => void;
}

const PROTO = "zcard-bridge";
const MAX_BODY = 256 * 1024;
const MAX_INFLIGHT = 16;

type Params = Record<string, unknown>;

const fail = (code: string, message: string): BridgeError => ({ code, message });
const isInt = (n: unknown): n is number => typeof n === "number" && Number.isInteger(n);
const plain = (v: unknown): v is Params => v !== null && typeof v === "object" && !Array.isArray(v);

export function createBridgeHost(o: BridgeHostOptions) {
  const allowed = new Set(o.bridge);
  let inflight = 0;
  let loads = 0;
  let disposed = false;

  function post(msg: Params) {
    if (disposed) return;
    // 沙箱页面是不透明来源，只能用 "*"；消息里从不放令牌。
    o.frame.contentWindow?.postMessage({ ...msg, proto: PROTO, v: 1 }, "*");
  }

  function handle(method: unknown, p: Params): unknown {
    switch (method) {
      case "call": {
        if (typeof p.route !== "string") throw fail("bridge.BAD_REQUEST", "缺少接口 ID");
        if (!allowed.has(p.route)) throw fail("bridge.ROUTE_NOT_ALLOWED", "该接口不属于当前页面");
        const verb = p.method === undefined ? "POST" : p.method;
        if (verb !== "POST" && verb !== "GET")
          throw fail("bridge.BAD_REQUEST", "只支持 POST 或 GET");
        const query = p.query === undefined ? {} : p.query;
        if (!plain(query)) throw fail("bridge.BAD_REQUEST", "query 必须是对象");
        if (Object.values(query).some((v) => typeof v !== "string"))
          throw fail("bridge.BAD_REQUEST", "query 的值必须是字符串");
        let body: string | null = null;
        if (verb === "POST") {
          try {
            body = JSON.stringify(p.body === undefined ? null : p.body);
          } catch {
            throw fail("bridge.BAD_REQUEST", "请求体不能序列化为 JSON");
          }
          if (new Blob([body]).size > MAX_BODY) throw fail("bridge.BAD_REQUEST", "请求体过大");
        }
        if (inflight >= MAX_INFLIGHT) throw fail("bridge.BUSY", "请求过多，请稍后再试");
        inflight++;
        return o
          .call(p.route, body, verb, query as Record<string, string>)
          .finally(() => inflight--);
      }
      case "context":
        return o.context();
      case "resize":
        if (
          (p.width !== undefined && !isInt(p.width)) ||
          (p.height !== undefined && !isInt(p.height))
        )
          throw fail("bridge.BAD_REQUEST", "尺寸必须是整数");
        return o.resize(p.width as number | undefined, p.height as number | undefined);
      case "setBadge":
        if (!isInt(p.count) || p.count < 0) throw fail("bridge.BAD_REQUEST", "角标必须是非负整数");
        o.setBadge(p.count);
        return null;
      case "close":
        o.close();
        return null;
      case "toast": {
        if (typeof p.message !== "string") throw fail("bridge.BAD_REQUEST", "缺少提示内容");
        const type = p.type === undefined ? "info" : p.type;
        if (type !== "info" && type !== "success" && type !== "error")
          throw fail("bridge.BAD_REQUEST", "提示类型不对");
        o.toast(p.message.slice(0, 200), type);
        return null;
      }
      default:
        throw fail("bridge.UNKNOWN_METHOD", "没有这个方法");
    }
  }

  function onMessage(ev: MessageEvent) {
    const w = o.frame.contentWindow;
    if (disposed || !w || ev.source !== w) return;
    const m = ev.data;
    if (!plain(m) || m.proto !== PROTO || m.kind !== "request") return;
    if (typeof m.id !== "string" || m.id === "" || m.id.length > 64) return;
    const id = m.id;
    const reply = (ok: boolean, value: unknown) => {
      const msg: Params = { kind: "response", id, ok };
      if (ok) msg.result = value === undefined ? null : value;
      else
        msg.error =
          plain(value) && typeof value.code === "string"
            ? value
            : fail("bridge.NETWORK", "请求失败");
      post(msg);
    };
    if (m.v !== 1) return reply(false, fail("bridge.UNSUPPORTED_VERSION", "通道协议版本不受支持"));
    const params = m.params === undefined ? {} : m.params;
    if (!plain(params)) return reply(false, fail("bridge.BAD_REQUEST", "params 必须是对象"));
    let result: unknown;
    try {
      result = handle(m.method, params);
    } catch (e) {
      return reply(false, e);
    }
    Promise.resolve(result).then(
      (r) => reply(true, r),
      (e) => reply(false, e),
    );
  }

  function dispose() {
    disposed = true;
    window.removeEventListener("message", onMessage);
    o.frame.removeEventListener("load", onLoad);
  }
  // 第一次 load 是入口页面；之后再 load 说明页面已离开入口：断开通道，交给使用方重建。
  function onLoad() {
    if (++loads < 2) return;
    dispose();
    o.navigated?.();
  }

  window.addEventListener("message", onMessage);
  o.frame.addEventListener("load", onLoad);
  return {
    emit: (event: string, data: unknown) => post({ kind: "event", event, data }),
    dispose,
  };
}
