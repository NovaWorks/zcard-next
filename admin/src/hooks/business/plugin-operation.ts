import { computed, ref } from "vue";
import { $t } from "@/locales";
import { useAuthStore } from "@/store/modules/auth";
import {
  fetchPluginOperation,
  fetchPlugins,
  type PluginOperation,
  type PluginStatus,
} from "@/service/api/plugin";
import { errorReason } from "@/components/plugin/schema";

export interface PluginOperationOptions {
  // 页面上其他面板（市场、许可、账户）忙碌时不刷新插件列表。
  blocked?: () => boolean;
  // 插件列表加载成功后的页面专属加载（如渠道驱动影响范围），仍计入 loading。
  afterLoad?: () => Promise<void>;
}

// 插件列表与进行中的插件操作：操作 ID 存在 sessionStorage，刷新页面或换页后仍能查询结果。
// 插件页与插件详情页共用，键名不能改，否则换页后找不到进行中的操作。
export function usePluginOperation(options: PluginOperationOptions = {}) {
  const auth = useAuthStore();
  const plugins = ref<PluginStatus[]>([]);
  const managementAllowed = ref(false);
  const loading = ref(false),
    busy = ref(false),
    loadError = ref(false),
    loaded = ref(false);
  const message = ref("");
  const pending = ref("");
  const outcome = ref<PluginOperation>();
  const storageKey = computed(
    () => `zcard.plugin.operation:${location.host}:${auth.userInfo.userId}`,
  );
  function persistPending(id: string) {
    pending.value = id;
    try {
      if (id) sessionStorage.setItem(storageKey.value, id);
      else sessionStorage.removeItem(storageKey.value);
    } catch {
      /* The operation ID is also visible and copyable. */
    }
  }
  // 挂载时读回上次未完成的操作 ID。
  function restorePending() {
    try {
      pending.value = sessionStorage.getItem(storageKey.value) || "";
    } catch {
      /* Storage can be unavailable. */
    }
  }
  function resultMessage(result: PluginOperation) {
    outcome.value = result;
    if (result.phase === "reconciled" || result.phase === "failed") {
      persistPending("");
      message.value = $t(
        result.phase === "failed"
          ? "plugin.operationFailed"
          : "plugin.operationDone",
      );
    } else message.value = $t("plugin.unknown");
  }
  async function refresh() {
    if (loading.value || busy.value || options.blocked?.()) return;
    loading.value = true;
    try {
      const result = await fetchPlugins();
      if (result.error || !result.data) {
        loadError.value = true;
        return;
      }
      plugins.value = result.data.plugins || [];
      managementAllowed.value = result.data.instance_management_allowed;
      loadError.value = false;
      loaded.value = true;
      await options.afterLoad?.();
    } finally {
      loading.value = false;
    }
  }
  async function queryOperation() {
    if (!pending.value || busy.value) return;
    busy.value = true;
    const result = await fetchPluginOperation(pending.value);
    busy.value = false;
    if (result.error || !result.data)
      message.value = $t(
        errorReason(result.error) === "plugin.OPERATION_NOT_FOUND"
          ? "plugin.notFoundOperation"
          : "plugin.unknown",
      );
    else resultMessage(result.data);
    await refresh();
  }
  return {
    plugins,
    managementAllowed,
    pending,
    outcome,
    message,
    refresh,
    persistPending,
    queryOperation,
    restorePending,
    resultMessage,
    loading,
    busy,
    loadError,
    loaded,
  };
}
