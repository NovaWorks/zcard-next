// 以当前管理员身份调用插件的后台接口（后台页面通道与后台注入共用）。
// 错误形状与前台宿主一致：{code, message, status?}，code 为服务端 reason 或 bridge.* 宿主错误码。
import { invokeAdminPluginRoute } from "@/service/api/plugin";

export interface BridgeError {
  code: string;
  message: string;
  status?: number;
}

function parse(text: unknown, status: number): unknown {
  if (text === "" || text === undefined || text === null) return null;
  try {
    return JSON.parse(String(text));
  } catch {
    throw {
      code: "bridge.BAD_RESPONSE",
      message: "服务返回的不是 JSON",
      status,
    } satisfies BridgeError;
  }
}

export async function callAdminRoute(
  pluginId: string,
  route: string,
  body: string | null,
  method: "GET" | "POST",
  query: Record<string, string>,
): Promise<unknown> {
  const { data, error, response } = await invokeAdminPluginRoute(
    pluginId,
    route,
    method,
    body,
    query,
  );
  if (!error) return parse(data, response?.status ?? 200);
  const res = (error as { response?: { status: number; data?: unknown } }).response;
  if (!res) throw { code: "bridge.NETWORK", message: "网络错误" } satisfies BridgeError;
  const out = parse(res.data, res.status) as { reason?: unknown; message?: unknown } | null;
  const reason = out && typeof out.reason === "string" ? out.reason : "";
  throw {
    code: reason || `bridge.HTTP_${res.status}`,
    message: out && typeof out.message === "string" ? out.message : "请求失败",
    status: res.status,
  } satisfies BridgeError;
}
