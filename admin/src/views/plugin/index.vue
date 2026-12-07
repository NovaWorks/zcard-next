<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref } from "vue";
import { NCheckbox } from "naive-ui";
import { onBeforeRouteLeave, useRoute, useRouter } from "vue-router";
import { $t } from "@/locales";
import { checkAuth } from "@/directives";
import { useAuthStore } from "@/store/modules/auth";
import { request } from "@/service/request";
import {
  fetchAdminPluginUI,
  fetchInjectEligibility,
  fetchPlugins,
  fetchPluginDrivers,
  fetchPluginSettings,
  fetchPluginDriverImpact,
  fetchPluginImpact,
  fetchPluginOperation,
  importPlugin,
  inspectPlugin,
  operatePlugin,
  purgePluginData,
  type PluginCommand,
  type PluginDriver,
  type PluginDriverImpact,
  type PluginFiles,
  type PluginImpact,
  type PluginInjectEligibility,
  type PluginOperation,
  type PluginPackage,
  type PluginStatus,
  type PluginUIPage,
  type PluginUIPlugin,
} from "@/service/api/plugin";
import { driverReasonText } from "@/views/channel/components/plugin-drivers";
import MarketAccount from "@/components/plugin/market-account.vue";
import PluginEntitlements from "@/components/plugin/plugin-entitlements.vue";
import MarketSettings from "@/components/plugin/market-settings.vue";
import MarketUpdates from "@/components/plugin/market-updates.vue";
import MarketCatalog from "@/components/plugin/market-catalog.vue";
import ProductExtensions from "@/components/plugin/product-extensions.vue";
import PluginSettings from "@/components/plugin/plugin-settings.vue";
import ScopeWarnings from "@/components/plugin/scope-warnings.vue";
import { errorReason } from "@/components/plugin/schema";
import { scopeLines } from "@/components/plugin/scopes";

defineOptions({ name: "PluginManagement" });
const route = useRoute(),
  router = useRouter();
const loading = ref(false),
  busy = ref(false),
  loadError = ref(false),
  loaded = ref(false),
  managementAllowed = ref(false);
// 市场标签只给能管理插件的人：首次加载完成前按权限码预判，之后以 canManage 为准。
const marketVisible = computed(
  () =>
    checkAuth("plugin:manage") &&
    !loadError.value &&
    (managementAllowed.value || !loaded.value),
);
const tab = computed(() => {
  const requested = String(route.query.tab);
  if (
    ["installed", "account", "updates", "settings"].includes(requested) ||
    (requested === "market" && marketVisible.value)
  )
    return requested;
  // 没有插件管理权限的人（如运营、客服）默认看已安装列表，插件页面入口在那里。
  return marketVisible.value ? "market" : "installed";
});
function tabKey(event: KeyboardEvent, value: string) {
  const tabs = ["market", "installed", "account", "updates", "settings"].filter(
    (name) => name !== "market" || marketVisible.value,
  );
  let next = value;
  if (event.key === "ArrowRight")
    next = tabs[(tabs.indexOf(value) + 1) % tabs.length];
  else if (event.key === "ArrowLeft")
    next = tabs[(tabs.indexOf(value) + tabs.length - 1) % tabs.length];
  else if (!["Enter", " "].includes(event.key)) return;
  event.preventDefault();
  selectTab(next);
  document.getElementById(`plugin-tab-${next}`)?.focus();
}
function selectTab(value: string) {
  void router.replace({ query: { ...route.query, tab: value } });
}
const marketCatalog = ref<InstanceType<typeof MarketCatalog>>();
const marketRevision = ref(0);
const advanced = ref(false);
const marketAccountId = ref("");
const auth = useAuthStore();
const plugins = ref<PluginStatus[]>([]);
const drivers = ref<PluginDriver[]>([]);
const driverImpactView = ref<{ id: string; reason: string; data: PluginDriverImpact }>();
// 每个插件的渠道影响范围（接口不读安装包，对非驱动返回空列表），包缺失时也能取到。
const driverImpacts = ref<Record<string, PluginDriverImpact>>({});
const impacts = ref<Record<string, PluginImpact>>({});
const marketBusy = ref(false);
const licenseBusy = ref(false);
const accountBusy = ref(false);
const message = ref("");
const storageKey = computed(
  () => `zcard.plugin.operation:${location.host}:${auth.userInfo.userId}`,
);
const pending = ref("");
const outcome = ref<PluginOperation>();
const canManage = computed(
  () =>
    managementAllowed.value && checkAuth("plugin:manage") && !loadError.value,
);
const canEditProduct = computed(
  () => checkAuth("plugin:read") && checkAuth("catalog:write"),
);
const uploadOpen = ref(false),
  selected = ref<Partial<PluginFiles>>({}),
  preview = ref<PluginPackage>(),
  approved = ref(false);
const uploadAction = ref<"import" | "upgrade" | "rollback">("import");
const uploadTarget = ref<PluginStatus>();
const preparedCommand = ref<PluginCommand>();
const product = ref<{ id: string; is_locked?: boolean; name?: string }>();
const panel = ref<InstanceType<typeof ProductExtensions>>();
const productBusy = ref(false);
const impactView = ref<{ id: string; data: PluginImpact }>();
// 插件后台页面（需要 plugin:use）与声明式设置（需要 plugin:configure）；没有权限时不请求、不显示入口。
const canUse = computed(() => checkAuth("plugin:use"));
const canConfigure = computed(() => checkAuth("plugin:configure"));
const uiPlugins = ref<PluginUIPlugin[]>([]);
const settingsPlugins = ref<Record<string, boolean>>({});
const settingsFor = ref<string>();
const settingsBusy = ref(false);
const purgeResult = ref<{ ok: boolean; text: string }>();
const pagesOf = (row: PluginStatus) =>
  canUse.value
    ? (uiPlugins.value.find((p) => p.plugin_id === row.plugin_id)?.pages || []).filter(
        (p) => p.mount === "admin.page",
      )
    : [];
function openPage(row: PluginStatus, page: PluginUIPage) {
  void router.push({ name: "plugin-page", params: { pluginId: row.plugin_id, pageId: page.id } });
}
// 注入资格：声明了注入但当前不注入的插件，在已安装列表里说明原因（终审 F4）；取不到时不显示。
const injectInfo = ref<Record<string, PluginInjectEligibility>>({});
async function loadInjectEligibility() {
  const result = await fetchInjectEligibility();
  injectInfo.value = Object.fromEntries(
    (result.data?.plugins || []).map((p) => [p.plugin_id, p]),
  );
}
// 不注入的原因：需要官方签名时单独说明；插件状态类原因（停用、授权、撤销）只在插件看起来正常启用时提示，
// 否则状态标签已经说明了。
function injectNotice(row: PluginStatus) {
  const info = injectInfo.value[row.plugin_id];
  if (!info || info.eligible || row.uninstalled) return "";
  if (info.reason === "official_signature_required") return $t("plugin.injectOfficialRequired");
  if (!row.desired_enabled || row.block_reasons?.length) return "";
  return $t("plugin.injectUnavailable", { reason: reasonText(info.reason) });
}
async function loadPluginPages() {
  if (!canUse.value) {
    uiPlugins.value = [];
    return;
  }
  const result = await fetchAdminPluginUI();
  uiPlugins.value = result.data?.plugins || [];
}
// 只有声明了设置字段的插件才显示“设置”（需要 plugin:use 与 plugin:configure）。
// 列表与界面清单都不带“是否有设置”，只能读设置接口：结果按“插件@安装包摘要”缓存（设置字段只随安装包变），
// 逐个读、不阻塞列表刷新；分站上服务端回 MAIN_SITE_ONLY，第一次遇到就停止，本页不再请求。
const settingsKnown = new Map<string, boolean>();
let settingsMainSiteOnly = false;
function loadSettingsFlags() {
  const rows = plugins.value.filter((row) => !row.uninstalled);
  const key = (row: PluginStatus) => `${row.plugin_id}@${row.desired_digest}`;
  if (!canUse.value || !canConfigure.value || settingsMainSiteOnly) {
    settingsPlugins.value = {};
    return;
  }
  void (async () => {
    for (const row of rows) {
      if (settingsKnown.has(key(row))) continue;
      const result = await fetchPluginSettings(row.plugin_id);
      if (errorReason(result.error) === "plugin.MAIN_SITE_ONLY") {
        settingsMainSiteOnly = true;
        settingsPlugins.value = {};
        return;
      }
      if (!result.error) settingsKnown.set(key(row), Boolean(result.data?.fields?.length));
    }
    settingsPlugins.value = Object.fromEntries(rows.map((row) => [row.plugin_id, settingsKnown.get(key(row)) === true]));
  })();
}
// 删除已卸载插件的数据（设置与记录）；结果与卸载结果分开报告。
async function purgeData(id: string) {
  busy.value = true;
  const result = await purgePluginData(id);
  busy.value = false;
  const data = (result.error as { response?: { data?: { message?: string } } } | null)?.response
    ?.data;
  purgeResult.value = result.error
    ? { ok: false, text: $t("plugin.purgeFailed", { reason: data?.message || $t("plugin.unknown") }) }
    : { ok: true, text: $t("plugin.purgeDone") };
}
function confirmPurge(row: PluginStatus) {
  if (busy.value || loading.value || !canManage.value) return;
  window.$dialog?.warning({
    title: $t("plugin.purgeAction"),
    content: $t("plugin.purgeConfirm", { id: row.plugin_id }),
    positiveText: $t("plugin.confirm"),
    negativeText: $t("plugin.cancel"),
    onPositiveClick: async () => {
      purgeResult.value = undefined;
      await purgeData(row.plugin_id);
      await refresh();
    },
  });
}
function persistPending(id: string) {
  pending.value = id;
  try {
    if (id) sessionStorage.setItem(storageKey.value, id);
    else sessionStorage.removeItem(storageKey.value);
  } catch {
    /* The operation ID is also visible and copyable. */
  }
}
function stateText(row: PluginStatus) {
  if (row.reconciliation_pending) return $t("plugin.pending");
  if (row.uninstalled) return $t("plugin.uninstalled");
  if (
    row.block_reasons?.length ||
    !row.runtime_available ||
    row.phase === "failed"
  )
    return $t("plugin.failed");
  return row.desired_enabled ? $t("plugin.active") : $t("plugin.disabled");
}
function reasonText(reason: string) {
  const names: Record<string, App.I18n.I18nKey> = {
    package_missing: "plugin.packageMissing",
    runtime_fault: "plugin.runtimeFault",
    incompatible: "plugin.packageIncompatible",
    entitlement_missing: "plugin.licenseMissing",
    entitlement_not_yet_valid: "plugin.licenseNotYetValid",
    entitlement_incompatible: "plugin.licenseIncompatible",
    security_revoked: "plugin.securityRevoked",
    entitlement_expired: "plugin.expired",
    entitlement_revoked: "plugin.revoked",
  };
  return names[reason] ? $t(names[reason]) : reason;
}
async function refresh() {
  if (
    loading.value ||
    busy.value ||
    marketBusy.value ||
    accountBusy.value ||
    licenseBusy.value
  )
    return;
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
    loadSettingsFlags();
    await Promise.all([loadPluginPages(), loadInjectEligibility()]);
    impacts.value = {};
    driverImpacts.value = {};
    // 渠道驱动列表只用于补充提示，取不到时按空处理。
    const driverResult = managementAllowed.value ? await fetchPluginDrivers() : undefined;
    drivers.value = driverResult?.data?.drivers || [];
    if (managementAllowed.value)
      await Promise.all(
        plugins.value.map(async (row) => {
          const [response, driverImpact] = await Promise.all([
            fetchPluginImpact(row.plugin_id),
            fetchPluginDriverImpact(row.plugin_id),
          ]);
          if (!response.error && response.data)
            impacts.value[row.plugin_id] = response.data;
          if (!driverImpact.error && driverImpact.data)
            driverImpacts.value[row.plugin_id] = driverImpact.data;
        }),
      );
  } finally {
    loading.value = false;
  }
}
const driverOf = (id: string) => drivers.value.find((d) => d.plugin_id === id);
// 不执行驱动的阻断原因（安全撤销、包缺失、不兼容、加载失败）；驱动列表里没有它（包缺失、列表取不到）时看插件自身的阻断原因。
const blockingReasons = ["security_revoked", "package_missing", "incompatible", "runtime_fault"];
function driverBlockReason(row: PluginStatus): string {
  const driver = driverOf(row.plugin_id);
  if (driver?.state === "blocked") return driver.reason;
  if (row.block_reasons?.includes("security_revoked")) return "security_revoked";
  if (driver) return "";
  return blockingReasons.find((reason) => row.block_reasons?.includes(reason)) ?? "";
}
// 处于阻断状态且有渠道在用的驱动，在途订单需要人工处理，提供影响范围入口；影响范围取不到时按驱动列表判断。
const driverNeedsManual = (row: PluginStatus) => {
  if (!driverBlockReason(row)) return false;
  const impact = driverImpacts.value[row.plugin_id];
  return impact ? impact.connections.length > 0 : !!driverOf(row.plugin_id);
};
async function viewDriverImpact(row: PluginStatus) {
  const result = await fetchPluginDriverImpact(row.plugin_id);
  if (result.error || !result.data) {
    message.value = $t("plugin.driverImpactFailed");
    return;
  }
  driverImpacts.value[row.plugin_id] = result.data;
  driverImpactView.value = { id: row.plugin_id, reason: driverBlockReason(row), data: result.data };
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
function clearOperation() {
  if (busy.value || loading.value || loadError.value) return;
  window.$dialog?.warning({
    title: $t("plugin.clearOperation"),
    content: $t("plugin.clearWarning"),
    positiveText: $t("plugin.confirm"),
    negativeText: $t("plugin.cancel"),
    onPositiveClick: () => {
      persistPending("");
      message.value = "";
    },
  });
}
async function apply(command: PluginCommand, files?: PluginFiles) {
  if (
    busy.value ||
    marketBusy.value ||
    accountBusy.value ||
    licenseBusy.value ||
    pending.value ||
    !canManage.value
  )
    return;
  busy.value = true;
  persistPending(command.operation_id);
  const result = files
    ? await importPlugin(command, files)
    : await operatePlugin(command);
  busy.value = false;
  if (result.error || !result.data) {
    message.value = $t("plugin.unknown");
    await queryOperation();
    return undefined;
  }
  resultMessage(result.data);
  await refresh();
  return result.data;
}
async function confirmOperation(command: PluginCommand, files?: PluginFiles) {
  if (
    busy.value ||
    marketBusy.value ||
    accountBusy.value ||
    licenseBusy.value ||
    pending.value ||
    !canManage.value
  )
    return;
  busy.value = true;
  const result = await fetchPluginImpact(command.plugin_id);
  busy.value = false;
  if (result.error || !result.data) {
    message.value = $t("plugin.impactFailed");
    return;
  }
  impacts.value[command.plugin_id] = result.data;
  const stopping = ["disable", "uninstall"].includes(command.action);
  const description = stopping ? "plugin.impactWarning" : "plugin.switchWarning";
  let text = `${command.plugin_id} · ${$t(`plugin.${command.action}`)}\n${$t("plugin.affected")}: ${result.data.affected_total}\n${$t(description)}`;
  // 渠道驱动：停用与卸载前显示渠道数和未完结订单数。不依赖驱动列表（包缺失的驱动不一定在列表里），
  // 有渠道在用或在驱动列表里就显示。取不到时只在确认框里说明、不拦截：停用是安全动作，卸载另有服务端的未完结订单保护。
  if (stopping) {
    const driverImpact = await fetchPluginDriverImpact(command.plugin_id);
    if (driverImpact.error || !driverImpact.data) {
      text += `\n${$t("plugin.driverImpactUnavailable")}`;
    } else {
      driverImpacts.value[command.plugin_id] = driverImpact.data;
      if (driverImpact.data.connections.length || driverOf(command.plugin_id))
        text += `\n${$t("plugin.driverImpactCounts", { connections: driverImpact.data.connections.length, orders: driverImpact.data.open_orders_total })}`;
    }
  }
  // 启用、升级等会授予权限的操作，逐条列出权限说明；注入界面与会员信息另行醒目提示。
  const scopes = stopping ? [] : scopeLines(command.approved_scopes);
  // 卸载时可勾选“同时删除插件数据”：卸载成功后再调用删除接口。
  const purge = ref(false);
  window.$dialog?.warning({
    title: $t("plugin.confirmAction"),
    content: () =>
      h("div", { style: "white-space: pre-line" }, [
        text,
        stopping ? null : h(ScopeWarnings, { scopes: command.approved_scopes }),
        command.action === "uninstall"
          ? h("div", { class: "mt-12px" }, [
              h(
                NCheckbox,
                {
                  checked: purge.value,
                  "onUpdate:checked": (value: boolean) => (purge.value = value),
                },
                () => $t("plugin.purgeWithUninstall"),
              ),
              h("div", { style: "opacity: .7" }, $t("plugin.purgeHint")),
            ])
          : null,
        scopes.length
          ? h("div", [
              h("div", `${$t("plugin.scopes")}:`),
              h(
                "ul",
                { class: "scope-list", style: "margin: 4px 0; padding-left: 20px" },
                scopes.map((item) =>
                  h("li", { key: item.code }, [h("code", item.code), item.text ? ` · ${item.text}` : ""]),
                ),
              ),
            ])
          : null,
      ]),
    positiveText: $t("plugin.confirm"),
    negativeText: $t("plugin.cancel"),
    onPositiveClick: async () => {
      uploadOpen.value = false;
      purgeResult.value = undefined;
      const done = await apply(command, files);
      if (purge.value && done && done.phase !== "failed") {
        await purgeData(command.plugin_id);
        await refresh();
      }
    },
  });
}
function operate(
  row: PluginStatus,
  action: "enable" | "disable" | "uninstall",
) {
  void confirmOperation({
    plugin_id: row.plugin_id,
    action,
    operation_id: crypto.randomUUID(),
    target_digest: action === "enable" ? row.desired_digest : "",
    expected_generation: row.desired_generation,
    approved_scopes: row.approved_scopes || [],
  });
}
function openUpload(
  row?: PluginStatus,
  action: "import" | "upgrade" | "rollback" = "import",
) {
  selected.value = {};
  preview.value = undefined;
  preparedCommand.value = undefined;
  approved.value = false;
  uploadAction.value = action;
  uploadTarget.value = row;
  uploadOpen.value = true;
  message.value = "";
}
function pick(name: keyof PluginFiles, event: Event) {
  selected.value[name] = (event.target as HTMLInputElement).files?.[0];
  preview.value = undefined;
  preparedCommand.value = undefined;
  approved.value = false;
}
async function verify() {
  if (
    busy.value ||
    marketBusy.value ||
    accountBusy.value ||
    licenseBusy.value ||
    !canManage.value
  )
    return;
  const files = selected.value;
  if (
    !files.descriptor ||
    files.descriptor.size > 65536 ||
    files.signature?.size !== 64 ||
    !files.archive ||
    files.archive.size > 8 * 1024 * 1024
  ) {
    message.value = $t("plugin.badFiles");
    return;
  }
  busy.value = true;
  preview.value = undefined;
  approved.value = false;
  try {
    const descriptor = JSON.parse(await files.descriptor.text());
    if (
      typeof descriptor.pluginId !== "string" ||
      typeof descriptor.archiveSHA256 !== "string" ||
      (uploadTarget.value &&
        descriptor.pluginId !== uploadTarget.value.plugin_id)
    )
      throw Error("identity");
    const installed = plugins.value.find(
      (row) => row.plugin_id === descriptor.pluginId,
    );
    if (uploadAction.value === "import" && installed && !installed.uninstalled)
      throw Error("already installed");
    const command: PluginCommand = {
      plugin_id: descriptor.pluginId,
      operation_id: crypto.randomUUID(),
      action: uploadAction.value,
      expected_generation: installed?.desired_generation || "0",
      target_digest: descriptor.archiveSHA256,
      approved_scopes: [],
    };
    const result = await inspectPlugin(command, files as PluginFiles);
    if (result.error || !result.data) throw Error("verify");
    preview.value = result.data;
    preparedCommand.value = {
      ...command,
      approved_scopes: result.data.scopes || [],
    };
    message.value = "";
  } catch {
    message.value = $t("plugin.verifyFailed");
  } finally {
    busy.value = false;
  }
}
const newScopes = (scopes?: string[]) =>
  (scopes ?? []).filter((s) => !uploadTarget.value?.approved_scopes?.includes(s));
async function viewImpact(row: PluginStatus) {
  const result = await fetchPluginImpact(row.plugin_id);
  if (result.error || !result.data) {
    message.value = $t("plugin.impactFailed");
    return;
  }
  impactView.value = { id: row.plugin_id, data: result.data };
}
async function openProduct(id: string) {
  if (productBusy.value || !(await discardProduct())) return;
  productBusy.value = true;
  const result = await request<{
    id: string;
    name: string;
    is_locked: boolean;
  }>({
    url: `/api/v1/admin/products/${encodeURIComponent(id)}`,
    silentError: true,
  });
  productBusy.value = false;
  if (result.error || !result.data) {
    message.value = $t("plugin.loadFailed");
    return;
  }
  product.value = { ...result.data, id }; // Preserve the exact ID from the host requirement API.
}
async function discardProduct() {
  if (panel.value?.saving) return false;
  if (!panel.value?.hasPending) return true;
  return new Promise<boolean>((resolve) =>
    window.$dialog?.warning({
      title: $t("plugin.discardTitle"),
      content: $t("plugin.discard"),
      positiveText: $t("plugin.confirm"),
      negativeText: $t("plugin.cancel"),
      onPositiveClick: () => resolve(true),
      onNegativeClick: () => resolve(false),
      onClose: () => resolve(false),
      onEsc: () => resolve(false),
      onMaskClick: () => resolve(false),
    }),
  );
}
async function closeProduct() {
  if (await discardProduct()) product.value = undefined;
}
onBeforeRouteLeave(
  async () =>
    !busy.value &&
    !marketBusy.value &&
    !accountBusy.value &&
    !licenseBusy.value &&
    (await discardProduct()),
);
function beforeUnload(event: BeforeUnloadEvent) {
  if (
    busy.value ||
    marketBusy.value ||
    accountBusy.value ||
    licenseBusy.value ||
    panel.value?.hasPending ||
    panel.value?.saving
  ) {
    event.preventDefault();
    event.returnValue = "";
  }
}
onMounted(() => {
  try {
    pending.value = sessionStorage.getItem(storageKey.value) || "";
  } catch {
    /* Storage can be unavailable. */
  }
  void refresh();
  if (pending.value) void queryOperation();
  window.addEventListener("focus", refresh);
  window.addEventListener("beforeunload", beforeUnload);
});
onBeforeUnmount(() => {
  window.removeEventListener("focus", refresh);
  window.removeEventListener("beforeunload", beforeUnload);
});
</script>

<template>
  <div class="plugin-page">
    <header class="market-heading">
      <div>
        <h1>{{ $t("plugin.marketTitle") }}</h1>
        <p>{{ $t("plugin.workspaceIntro") }}</p>
      </div>
      <div id="plugin-account-slot" class="market-account-slot" />
    </header>
    <div class="market-navigation">
      <NTabs
        role="tablist"
        :value="tab"
        type="line"
        :aria-label="$t('plugin.title')"
        @update:value="selectTab"
      >
        <NTab
          v-if="marketVisible"
          name="market"
          id="plugin-tab-market"
          role="tab"
          :tabindex="tab === 'market' ? 0 : -1"
          :aria-selected="tab === 'market'"
          @keydown="tabKey($event, 'market')"
          >{{ $t("plugin.marketTitle") }}</NTab
        >
        <NTab
          name="installed"
          id="plugin-tab-installed"
          role="tab"
          :tabindex="tab === 'installed' ? 0 : -1"
          :aria-selected="tab === 'installed'"
          @keydown="tabKey($event, 'installed')"
          >{{ $t("plugin.installedTab") }}</NTab
        >
        <NTab
          name="account"
          id="plugin-tab-account"
          role="tab"
          :tabindex="tab === 'account' ? 0 : -1"
          :aria-selected="tab === 'account'"
          @keydown="tabKey($event, 'account')"
          >{{ $t("plugin.accountTab") }}</NTab
        >
        <NTab
          v-for="name in ['updates', 'settings']"
          :key="name"
          :name="name"
          :id="`plugin-tab-${name}`"
          role="tab"
          :tabindex="tab === name ? 0 : -1"
          :aria-selected="tab === name"
          @keydown="tabKey($event, name)"
          >{{
            $t(name === "updates" ? "plugin.updatesTab" : "plugin.settingsTab")
          }}</NTab
        >
      </NTabs>
      <NSpace :wrap="false" class="market-tools">
        <NButton
          quaternary
          :disabled="busy"
          :loading="loading"
          @click="refresh"
          >{{ $t("plugin.refresh") }}</NButton
        >
        <NButton
          quaternary
          :disabled="!canManage"
          @click="advanced = !advanced"
          >{{ $t("plugin.advanced") }}</NButton
        >
      </NSpace>
    </div>
    <NAlert v-if="!managementAllowed && !loading" type="info">{{
      $t("plugin.readonly")
    }}</NAlert>

    <section v-if="advanced && canManage" :aria-label="$t('plugin.advanced')">
      <NCard :title="$t('plugin.advanced')">
        <NButton
          :disabled="busy || marketBusy || licenseBusy || loading || !!pending"
          @click="openUpload()"
          >{{ $t("plugin.upload") }}</NButton
        >
      </NCard>
      <PluginEntitlements
        :disabled="busy || loading || !!pending || marketBusy || accountBusy"
        @busy="(value) => (licenseBusy = value)"
        @updated="refresh"
      />
    </section>
    <MarketAccount
      v-if="canManage"
      v-show="tab === 'account'"
      :disabled="busy || loading || !!pending || marketBusy || licenseBusy"
      @account="(value) => (marketAccountId = value)"
      @navigate="selectTab('account')"
      @busy="(value) => (accountBusy = value)"
      @updated="refresh"
    />
    <MarketSettings
      v-if="canManage && tab === 'settings'"
      :disabled="
        busy || loading || !!pending || marketBusy || licenseBusy || accountBusy
      "
      @busy="(value) => (accountBusy = value)"
      @saved="marketRevision++"
    />
    <MarketUpdates
      v-if="canManage && tab === 'updates'"
      :disabled="
        busy || loading || !!pending || marketBusy || licenseBusy || accountBusy
      "
      @busy="(value) => (accountBusy = value)"
      @detail="
        (id) => {
          selectTab('market');
          marketCatalog?.showDetail(id);
        }
      "
    />
    <MarketCatalog
      ref="marketCatalog"
      :key="marketRevision"
      v-if="canManage"
      v-show="tab === 'market'"
      :active="tab === 'market'"
      :advanced="advanced"
      :account-id="marketAccountId"
      @account="selectTab('account')"
      :plugins="plugins"
      :disabled="busy || loading || !!pending || licenseBusy || accountBusy"
      @busy="(value) => (marketBusy = value)"
      @pending="persistPending"
      @installed="refresh"
      @done="
        async (result) => {
          if (result) resultMessage(result);
          else message = $t('plugin.unknown');
          await refresh();
        }
      "
    />
    <NAlert v-if="loadError" type="error" role="alert">{{
      $t("plugin.loadFailed")
    }}</NAlert>
    <NAlert v-if="message && !uploadOpen" type="info" role="status">{{
      message
    }}</NAlert>
    <NAlert
      v-if="purgeResult"
      :type="purgeResult.ok ? 'success' : 'error'"
      role="status"
      class="purge-result"
    >
      {{ purgeResult.text }}
    </NAlert>
    <NCard v-if="pending" :title="$t('plugin.pending')" size="small">
      <p>
        {{ $t("plugin.operation") }}: <code>{{ pending }}</code>
      </p>
      <NSpace>
        <NButton :loading="busy" @click="queryOperation">{{
          $t("plugin.query")
        }}</NButton
        ><NButton
          :disabled="busy || loading || loadError"
          @click="clearOperation"
        >
          {{ $t("plugin.clearOperation") }}
        </NButton>
      </NSpace>
    </NCard>
    <p v-if="outcome" role="status">
      {{ $t("plugin.operation") }}: {{ outcome.operation_id }} ·
      {{ outcome.phase }}
      {{ outcome.failure_code }}
    </p>
    <section
      v-show="tab === 'installed'"
      class="plugin-page"
      :aria-label="$t('plugin.installedTab')"
    >
      <NEmpty
        v-if="!loading && !loadError && !plugins.length"
        :description="$t('plugin.empty')"
      />
      <NCard
        v-for="row in plugins"
        :key="row.plugin_id"
        :title="row.plugin_id"
        size="small"
        class="plugin-card"
      >
        <NTag
          :type="
            row.desired_enabled &&
            !row.block_reasons?.length &&
            !row.reconciliation_pending
              ? 'success'
              : 'warning'
          "
        >
          {{ stateText(row) }}
        </NTag>
        <details class="my-12px">
          <summary>{{ $t("plugin.runtimeDetails") }}</summary>
          <dl>
            <dt>{{ $t("plugin.desired") }}</dt>
            <dd>
              <code>{{ row.desired_digest || "—" }}</code>
            </dd>
            <dt>{{ $t("plugin.observed") }}</dt>
            <dd>
              <code>{{ row.observed_digest || "—" }}</code>
            </dd>
            <dt>{{ $t("plugin.generation") }}</dt>
            <dd>
              {{ row.observed_generation }} / {{ row.desired_generation }}
            </dd>
            <dt>{{ $t("plugin.scopes") }}</dt>
            <dd>
              <ul
                v-if="row.approved_scopes?.length"
                class="scope-list"
                style="margin: 4px 0; padding-left: 20px"
              >
                <li v-for="item in scopeLines(row.approved_scopes)" :key="item.code">
                  <code>{{ item.code }}</code
                  ><template v-if="item.text"> · {{ item.text }}</template>
                </li>
              </ul>
              <template v-else>—</template>
            </dd>
          </dl>
        </details>
        <NAlert
          v-for="reason in row.block_reasons"
          :key="reason"
          type="error"
          class="mb-12px"
        >
          {{ reasonText(reason) }}
        </NAlert>
        <NAlert v-if="injectNotice(row)" type="info" class="mb-12px" data-inject-notice>
          {{ injectNotice(row) }}
        </NAlert>
        <NSpace
          v-if="pagesOf(row).length || (canUse && canConfigure && settingsPlugins[row.plugin_id])"
          align="center"
          class="mb-12px"
        >
          <NButton
            v-for="page in pagesOf(row)"
            :key="page.id"
            :data-plugin-page="page.id"
            @click="openPage(row, page)"
          >
            {{ $t("plugin.pagesEntry") }} · {{ page.title }}
          </NButton>
          <NButton
            v-if="canUse && canConfigure && settingsPlugins[row.plugin_id]"
            data-action="settings"
            @click="settingsFor = row.plugin_id"
          >
            {{ $t("plugin.settingsAction") }}
          </NButton>
        </NSpace>
        <NSpace v-if="canManage" align="center" class="mb-12px">
          <NButton :disabled="busy || loading" @click="viewImpact(row)">
            {{ $t("plugin.impact") }} ({{
              impacts[row.plugin_id]?.affected_total ?? "—"
            }})
          </NButton>
          <NButton
            v-if="driverNeedsManual(row)"
            :disabled="busy || loading"
            @click="viewDriverImpact(row)"
          >
            {{ $t("plugin.driverImpactEntry") }}
          </NButton>
          <template v-if="!row.uninstalled">
            <NButton
              v-if="!row.desired_enabled"
              :disabled="
                busy || loading || !!pending || row.reconciliation_pending
              "
              type="primary"
              @click="operate(row, 'enable')"
            >
              {{ $t("plugin.enable") }}
            </NButton>
            <NButton
              v-else
              :disabled="busy || loading || !!pending"
              @click="operate(row, 'disable')"
            >
              {{ $t("plugin.disable") }}
            </NButton>
            <NButton
              :disabled="
                busy || loading || !!pending || row.reconciliation_pending
              "
              @click="openUpload(row, 'upgrade')"
            >
              {{ $t("plugin.upgrade") }}
            </NButton>
            <NButton
              :disabled="
                busy || loading || !!pending || row.reconciliation_pending
              "
              @click="openUpload(row, 'rollback')"
            >
              {{ $t("plugin.rollback") }}
            </NButton>
            <NButton
              :disabled="busy || loading || !!pending"
              @click="operate(row, 'uninstall')"
            >
              {{ $t("plugin.uninstall") }}
            </NButton>
          </template>
          <NButton
            v-else
            data-action="purge"
            :disabled="busy || loading || !!pending || row.reconciliation_pending"
            @click="confirmPurge(row)"
          >
            {{ $t("plugin.purgeAction") }}
          </NButton>
        </NSpace>
      </NCard>
    </section>
    <NModal
      :show="uploadOpen"
      preset="card"
      :title="$t(`plugin.${uploadAction}`)"
      class="plugin-modal"
      :mask-closable="!busy"
      :close-on-esc="!busy"
      :closable="!busy"
      @update:show="uploadOpen = $event"
    >
      <div class="upload-fields">
        <label
          v-for="name in ['descriptor', 'signature', 'archive'] as const"
          :key="name"
        >
          <span>{{ $t(`plugin.${name}`) }}</span>
          <input
            type="file"
            :aria-label="$t(`plugin.${name}`)"
            :disabled="busy"
            @change="pick(name, $event)"
          />
        </label>
      </div>
      <NButton :loading="busy" :disabled="!canManage" @click="verify">
        {{ $t("plugin.verify") }}
      </NButton>
      <NAlert
        v-if="message && uploadOpen"
        type="error"
        role="alert"
        class="mt-12px"
      >
        {{ message }}
      </NAlert>
      <template v-if="preview && preparedCommand">
        <NAlert type="success" class="mt-12px">{{
          $t("plugin.verified")
        }}</NAlert>
        <p>
          {{ preview.plugin_id }} · {{ $t("plugin.version") }}
          {{ preview.version }}
        </p>
        <p>
          <code>{{ preview.digest }}</code>
        </p>
        <p>{{ $t("plugin.scopes") }}:</p>
        <ul v-if="(preview.scopes ?? []).length" class="scope-list" style="margin: 4px 0; padding-left: 20px">
          <li v-for="item in scopeLines(preview.scopes)" :key="item.code">
            <code>{{ item.code }}</code
            ><template v-if="item.text"> · {{ item.text }}</template>
          </li>
        </ul>
        <template v-if="uploadTarget">
          <p>{{ $t("plugin.newScopes") }}:</p>
          <ul
            v-if="newScopes(preview.scopes).length"
            class="scope-list"
            style="margin: 4px 0; padding-left: 20px"
          >
            <li v-for="item in scopeLines(newScopes(preview.scopes))" :key="item.code">
              <code>{{ item.code }}</code
              ><template v-if="item.text"> · {{ item.text }}</template>
            </li>
          </ul>
          <p v-else>—</p>
        </template>
        <ScopeWarnings :scopes="preview.scopes" />
        <NAlert
          v-if="preview.entitlement_mode === 'paid'"
          type="warning"
          class="my-12px"
        >
          <NCheckbox
            v-model:checked="preparedCommand.confirm_paid"
            :disabled="busy"
            >{{ $t("plugin.confirmPaid") }}</NCheckbox
          >
        </NAlert>
        <NCheckbox v-model:checked="approved" :disabled="busy">
          {{ $t("plugin.approve") }}
        </NCheckbox>
        <div class="mt-16px">
          <NButton
            type="primary"
            :disabled="
              !approved ||
              busy ||
              !!pending ||
              !canManage ||
              (preview.entitlement_mode === 'paid' &&
                !preparedCommand.confirm_paid)
            "
            @click="confirmOperation(preparedCommand, selected as PluginFiles)"
          >
            {{ $t(`plugin.${uploadAction}`) }}
          </NButton>
        </div>
      </template>
    </NModal>
    <NModal
      :show="!!impactView && !product"
      preset="card"
      :title="$t('plugin.impact')"
      class="plugin-modal"
      @update:show="!$event && (impactView = undefined)"
    >
      <template v-if="impactView">
        <NAlert type="warning">{{ $t("plugin.impactWarning") }}</NAlert>
        <p>
          {{ impactView.id }} · {{ $t("plugin.affected") }}:
          {{ impactView.data.affected_total }}
        </p>
        <p>{{ $t("plugin.currentSite") }}</p>
        <p v-if="impactView.data.truncated">{{ $t("plugin.truncated") }}</p>
        <div class="product-links">
          <NButton
            v-for="id in impactView.data.visible_product_ids"
            :key="id"
            :disabled="!canEditProduct || productBusy"
            @click="openProduct(id)"
          >
            {{ $t("plugin.product") }} {{ id }} · {{ $t("plugin.openProduct") }}
          </NButton>
        </div>
      </template>
    </NModal>
    <NModal
      :show="!!settingsFor"
      preset="card"
      :title="$t('plugin.settingsTitle', { id: settingsFor || '' })"
      class="plugin-modal"
      :mask-closable="!settingsBusy"
      :close-on-esc="!settingsBusy"
      :closable="!settingsBusy"
      @update:show="!$event && !settingsBusy && (settingsFor = undefined)"
    >
      <PluginSettings
        v-if="settingsFor"
        :key="settingsFor"
        :plugin-id="settingsFor"
        @busy="(value) => (settingsBusy = value)"
      />
    </NModal>
    <NModal
      :show="!!driverImpactView"
      preset="card"
      :title="$t('plugin.driverImpactTitle')"
      class="plugin-modal"
      @update:show="!$event && (driverImpactView = undefined)"
    >
      <template v-if="driverImpactView">
        <NAlert type="warning">{{ driverReasonText(driverImpactView.reason) }}</NAlert>
        <p>{{ $t("plugin.driverImpactManual") }}</p>
        <p>{{ driverImpactView.id }}</p>
        <p>{{ $t("plugin.driverImpactConnections") }}:</p>
        <ul v-if="driverImpactView.data.connections.length" style="margin: 4px 0; padding-left: 20px">
          <li v-for="item in driverImpactView.data.connections" :key="item.id">
            {{ item.name }} · #{{ item.id }}
          </li>
        </ul>
        <p v-else>{{ $t("plugin.driverImpactNone") }}</p>
        <p>
          {{ $t("plugin.driverImpactOrders") }}:
          {{ driverImpactView.data.open_orders_total }}
        </p>
        <p v-if="driverImpactView.data.open_order_ids.length">
          <code>{{ driverImpactView.data.open_order_ids.join(", ") }}</code>
        </p>
        <p v-if="driverImpactView.data.truncated">{{ $t("plugin.driverImpactTruncated") }}</p>
      </template>
    </NModal>
    <NModal
      :show="!!product"
      preset="card"
      :title="`${$t('plugin.product')} ${product?.id || ''} · ${product?.name || ''}`"
      class="plugin-modal"
      :mask-closable="false"
      :closable="!panel?.saving"
      :close-on-esc="!panel?.saving"
      @update:show="!$event && closeProduct()"
    >
      <ProductExtensions
        v-if="product"
        ref="panel"
        :key="product.id"
        :product-id="product.id"
        :readonly="product.is_locked"
        @persisted="refresh"
      />
    </NModal>
  </div>
</template>

<style scoped>
.market-heading {
  min-width: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 24px;
  padding: 8px 0 4px;
}
.market-heading h1 {
  font-size: 22px;
  font-weight: 650;
  margin: 0 0 5px;
  letter-spacing: -0.4px;
}
.market-heading p {
  color: rgb(var(--base-text-color) / 0.6);
  margin: 0;
}
.market-account-slot {
  flex-shrink: 0;
}
.market-navigation {
  display: flex;
  align-items: center;
  gap: 24px;
  border-bottom: 1px solid rgb(var(--base-text-color) / 0.1);
}
.market-navigation :deep(.n-tabs) {
  flex: 1;
  min-width: 0;
}
.market-tools {
  flex-shrink: 0;
}
@media (max-width: 700px) {
  .market-heading {
    align-items: flex-start;
    gap: 12px;
  }
  .market-heading h1 {
    font-size: 19px;
  }
  .market-heading p {
    display: none;
  }
  .market-navigation {
    flex-wrap: wrap;
    gap: 0;
  }
  .market-navigation :deep(.n-tabs) {
    flex-basis: 100%;
  }
  .market-tools {
    margin: 4px 0;
  }
}

:deep(.n-button) {
  min-height: 44px;
}
summary {
  cursor: pointer;
  padding: 10px 0;
}
a:focus-visible {
  outline: 2px solid currentColor;
  outline-offset: 4px;
}
.plugin-page {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  width: 100%;
  gap: 16px;
  align-content: start;
  padding-bottom: 24px;
  min-width: 0;
}
.plugin-page > * {
  min-width: 0;
}
.plugin-page :deep(.n-card-header__main) {
  overflow-wrap: anywhere;
}
:global(.plugin-modal) {
  width: 720px;
  max-width: calc(100vw - 24px);
}
:global(.plugin-modal .n-card__content) {
  max-height: 75vh;
  overflow-y: auto;
}
p {
  margin: 8px 0 12px;
}
code,
dd {
  overflow-wrap: anywhere;
}
dl {
  display: grid;
  grid-template-columns: minmax(90px, auto) minmax(0, 1fr);
  gap: 8px 16px;
  margin: 16px 0;
}
dd {
  margin: 0;
}
.upload-fields {
  display: grid;
  gap: 16px;
  margin-bottom: 20px;
}
.upload-fields label {
  display: grid;
  gap: 8px;
}
input {
  max-width: 100%;
}
.product-links {
  display: grid;
  gap: 8px;
}
@media (max-width: 520px) {
  dl {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
