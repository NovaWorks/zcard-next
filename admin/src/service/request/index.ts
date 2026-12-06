import type { AxiosResponse } from "axios";
import { createFlatRequest } from "@sa/axios";
import { useAuthStore } from "@/store/modules/auth";
import { getServiceBaseURL } from "@/utils/service";
import { getAuthorization, handleExpiredRequest, showErrorMsg } from "./shared";
import type { RequestInstanceState } from "./type";
import { suppressUpdateRestartError } from "./update-restart";
import { authResponseStatus, createSessionRecovery } from "./session-recovery";

const isHttpProxy = import.meta.env.DEV && import.meta.env.VITE_HTTP_PROXY === "Y";
const { baseURL } = getServiceBaseURL(import.meta.env, isHttpProxy);
const recoverSession = createSessionRecovery({
  authorization: getAuthorization,
  refresh: () => handleExpiredRequest(request.state),
  logout: () => useAuthStore().resetStore(),
});

/**
 * Kratos 后端请求客户端：
 * - 成功：HTTP 2xx，响应体为 proto JSON（snake_case）
 * - 失败：HTTP 4xx/5xx，响应体 { code, reason, message }
 * - 401：尝试 refresh，失败则登出
 */
export const request = createFlatRequest<App.Service.Response<any>, any, RequestInstanceState>(
  {
    baseURL,
    validateStatus: authResponseStatus,
    headers: { "Content-Type": "application/json" },
  },
  {
    defaultState: {
      errMsgStack: [],
      refreshTokenPromise: null,
    } as RequestInstanceState,
    transform(response: AxiosResponse) {
      return response.data as any;
    },
    async onRequest(config) {
      const Authorization = getAuthorization();
      if (Authorization) {
        Object.assign(config.headers, { Authorization });
      }
      // Kratos 要求 POST/PUT/PATCH 必须带 JSON body：axios 对无 data 请求会移除
      // Content-Type → 后端 400 CODEC（unregister Content-Type）。统一补空对象。
      const method = (config.method || "").toLowerCase();
      if (["post", "put", "patch"].includes(method) && config.data == null) {
        config.data = {};
      }
      return config;
    },
    isBackendSuccess(response) {
      return response.status >= 200 && response.status < 300;
    },
    async onBackendFail(response: any, instance: any) {
      // 插件市场账号过期独立于本地管理员会话，不触发刷新或登出
      if (response.status === 401 && String(response.data?.reason || "").startsWith("market.")) return null;
      return recoverSession(response, instance);
    },
    onError(err: any) {
      if (
        err.config?.silentError &&
        (err.response?.status !== 401 ||
          String(err.response?.data?.reason || "").startsWith("market."))
      )
        return;
      if (suppressUpdateRestartError(err)) return;
      // Closing an import preview intentionally aborts its in-flight quotes.
      if (err.code === "ERR_CANCELED" && err.config?.params?.quote_code
        && /^\/api\/v1\/admin\/supply\/connections\/\d+\/preview$/.test(err.config?.url || "")) return;
      const msg = err.response?.data?.message || err.message || "网络异常";
      showErrorMsg(request.state as RequestInstanceState, msg);
    },
  },
);
