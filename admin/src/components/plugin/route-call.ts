// 以当前管理员身份调用插件的后台接口（后台页面通道与后台注入共用）。
// 错误形状与前台宿主一致：{code, message, status?}，code 为服务端 reason 或 bridge.* 宿主错误码。
//
// 故意不用共用的 request：它把 401 当作会话过期去续期、再 401 就登出（并轮换刷新令牌）。
// 插件接口的响应不能触发这些（裁定 R24）：这里的 401 只作为错误交给插件页面（bridge.HTTP_401 或服务端 reason），
// 后台登录态由管理员自己的下一次请求按正常流程处理。服务端也不允许插件回复 401/407。
import { getAuthorization } from "@/service/request/shared";
import { getServiceBaseURL } from "@/utils/service";
import { adminPluginRoutePath } from "@/service/api/plugin";

export interface BridgeError {
  code: string;
  message: string;
  status?: number;
}

// 超时：比服务端 30 秒请求时限多 5 秒；超时与网络错误一样报 bridge.NETWORK，不让页面的 call 永远挂起。
const TIMEOUT_MS = 35_000;

const isHttpProxy = import.meta.env.DEV && import.meta.env.VITE_HTTP_PROXY === "Y";
const { baseURL } = getServiceBaseURL(import.meta.env, isHttpProxy);

function parse(text: string, status: number): unknown {
  if (text === "") return null;
  try {
    return JSON.parse(text);
  } catch {
    throw { code: "bridge.BAD_RESPONSE", message: "服务返回的不是 JSON", status } satisfies BridgeError;
  }
}

export async function callAdminRoute(
  pluginId: string,
  route: string,
  body: string | null,
  method: "GET" | "POST",
  query: Record<string, string>,
): Promise<unknown> {
  const url = new URL(`${baseURL || ""}${adminPluginRoutePath(pluginId, route)}`, location.origin);
  for (const [k, v] of Object.entries(query)) url.searchParams.append(k, v);
  const headers: Record<string, string> = {};
  const authorization = getAuthorization();
  if (authorization) headers.Authorization = authorization;
  if (method === "POST") headers["Content-Type"] = "application/json";
  let res: Response, text: string;
  try {
    res = await fetch(url, {
      method,
      headers,
      body: method === "POST" ? body : undefined,
      credentials: "same-origin",
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    text = await res.text();
  } catch (e) {
    const timeout = e instanceof DOMException && e.name === "TimeoutError";
    throw { code: "bridge.NETWORK", message: timeout ? "请求超时" : "网络错误" } satisfies BridgeError;
  }
  const out = parse(text, res.status);
  if (res.ok) return out;
  const err = out as { reason?: unknown; message?: unknown } | null;
  const reason = err && typeof err.reason === "string" ? err.reason : "";
  throw {
    code: reason || `bridge.HTTP_${res.status}`,
    message: err && typeof err.message === "string" ? err.message : "请求失败",
    status: res.status,
  } satisfies BridgeError;
}
