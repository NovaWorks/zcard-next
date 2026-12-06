// 后台注入（ui:inject:admin，只有官方签名插件出现在清单的 inject 里，服务端已过滤）：
// 同源 import() 插件模块，调用导出的 mount(host)；挂载点由 plugin-slot.vue 渲染。
// 清单在本次页面加载内只取一次：插件停用、撤销后下次加载页面即不再注入。
import { shallowReactive } from "vue";
import { checkAuth } from "@/directives";
import { getAuthorization } from "@/service/request/shared";
import { fetchAdminPluginUI, pluginUIPath, type PluginUIPlugin } from "@/service/api/plugin";
import { callAdminRoute, type BridgeError } from "./route-call";

export interface SlotContext {
  slot: string;
  [key: string]: unknown;
}
export type SlotRender = (el: HTMLElement, ctx: SlotContext) => unknown;
export interface SlotEntry {
  pluginId: string;
  render: SlotRender;
}

// 挂载点 ID → 已注册的渲染函数（按注册顺序）。
export const slotRegistry = shallowReactive(new Map<string, SlotEntry[]>());

let loading: Promise<void> | undefined;

// 解析为同源地址；不同源（或解析失败）返回 null。
function sameOrigin(path: string): URL | null {
  try {
    const url = new URL(path, location.origin);
    return url.origin === location.origin ? url : null;
  } catch {
    return null;
  }
}

async function inject(p: PluginUIPlugin, entry: { target: string; entry: string }) {
  const targets = new Set(p.inject.map((i) => i.target));
  const host = {
    pluginId: p.plugin_id,
    // 只能挂到本插件声明过的后台挂载点。
    registerSlot(slot: string, render: SlotRender) {
      if (!targets.has(slot) || !slot.startsWith("admin.") || typeof render !== "function")
        throw new Error(`未声明的挂载点: ${slot}`);
      slotRegistry.set(slot, [
        ...(slotRegistry.get(slot) || []),
        { pluginId: p.plugin_id, render },
      ]);
    },
    // 以当前管理员身份调用宿主接口（只允许同源路径）。
    api(path: string, init: RequestInit = {}) {
      const url = typeof path === "string" && path.startsWith("/") ? sameOrigin(path) : null;
      if (!url) return Promise.reject(new Error("只允许同源路径"));
      const headers = new Headers(init.headers || {});
      const authorization = getAuthorization();
      if (authorization && !headers.has("Authorization"))
        headers.set("Authorization", authorization);
      return fetch(url, { ...init, headers, credentials: "same-origin" });
    },
    // 调用本插件的后台接口（POST）。
    call(route: string, body?: unknown) {
      let raw: string;
      try {
        raw = JSON.stringify(body === undefined ? null : body);
      } catch {
        return Promise.reject({
          code: "bridge.BAD_REQUEST",
          message: "请求体不能序列化为 JSON",
        } satisfies BridgeError);
      }
      return callAdminRoute(p.plugin_id, String(route), raw, "POST", {});
    },
  };
  const url = sameOrigin(pluginUIPath(p, entry.entry));
  if (!url || !url.pathname.startsWith("/plugin-ui/")) {
    console.error(`[zcard plugin ${p.plugin_id}] 注入模块地址不是同源 /plugin-ui/，已忽略`);
    return;
  }
  try {
    const mod = await import(/* @vite-ignore */ url.href);
    if (typeof mod.mount !== "function") throw new Error("模块没有导出 mount");
    await mod.mount(host);
  } catch (e) {
    console.error(`[zcard plugin ${p.plugin_id}] 注入失败`, e);
  }
}

/** 加载后台注入模块（每次页面加载只做一次；没有 plugin:use 时不加载）。 */
export function loadAdminInjects(): Promise<void> {
  if (!checkAuth("plugin:use")) return Promise.resolve();
  loading ??= (async () => {
    const { data, error } = await fetchAdminPluginUI();
    if (error || !data) {
      loading = undefined; // 清单暂不可用：下次打开挂载点时再试
      return;
    }
    await Promise.all(
      data.plugins.flatMap((p) =>
        (p.inject || []).filter((i) => i.target.startsWith("admin.")).map((i) => inject(p, i)),
      ),
    );
  })();
  return loading;
}
