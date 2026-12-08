<script lang="ts">
import { $t } from "@/locales";
import { formatMarketCents } from "@/utils/money";
import type { MarketProduct } from "@/service/api/market-account";

// 本实例对该插件的购买状态，来自已同步的签名许可。
export type LicenseState = "none" | "owned" | "renewable" | "expired";

export function duration(seconds: number) {
  if (seconds % 86400 === 0) return `${seconds / 86400} ${$t("plugin.days")}`;
  if (seconds % 3600 === 0) return `${seconds / 3600} ${$t("plugin.hours")}`;
  if (seconds % 60 === 0) return `${seconds / 60} ${$t("plugin.minutes")}`;
  return `${seconds} ${$t("plugin.seconds")}`;
}
export function billing(product: MarketProduct) {
  if (product.billingMode === "perpetual") return $t("plugin.perpetual");
  if (product.billingMode === "free") return $t("plugin.freePlugins");
  const seconds = product.price?.durationSeconds;
  if (!seconds) return $t("plugin.paidPlugins");
  return duration(seconds);
}
// 价格摘要：免费 / 金额 币种 / 周期 / 金额 币种 买断；市场列表卡片与插件详情页共用。
export function priceSummary(product: MarketProduct) {
  if (product.billingMode === "free") return $t("plugin.freePlugins");
  if (!product.price) return $t("plugin.paidPlugins");
  const price = `${formatMarketCents(product.price.amount)} ${product.price.currency}`;
  return product.billingMode === "perpetual"
    ? $t("plugin.detailPerpetualPrice", { price })
    : $t("plugin.detailTermPrice", { price, period: billing(product) });
}
</script>
<script setup lang="ts">
// 市场插件的安装、购买、更新与续费：安装预览与权限确认弹窗、购买确认对话框（MarketPurchaseDialog）、
// 购买进度（MarketAcquisitions），以及这些操作依赖的许可、绑定与已验签目录。
// 市场目录和插件详情页都通过 expose 的方法发起操作，流程与接口语义保持一致。
import { computed, onMounted, ref } from "vue";
import { scopeLines } from "@/components/plugin/scopes";
import ScopeWarnings from "@/components/plugin/scope-warnings.vue";
import MarketPurchaseDialog, {
  type PurchaseRequest,
} from "@/components/plugin/market-purchase-dialog.vue";
import MarketAcquisitions from "@/components/plugin/market-acquisitions.vue";
import {
  fetchMarketConfig,
  fetchPluginEntitlements,
  fetchMarketBinding,
  type PluginEntitlements,
  type MarketBinding,
  fetchMarketCatalog,
  inspectMarketPlugin,
  installMarketPlugin,
  type MarketCatalog,
  type MarketEntry,
  type PluginCommand,
  type PluginPackage,
  type PluginStatus,
  type PluginOperation,
  type AcquisitionCreated,
  type AcquisitionKind,
  type PluginAcquisition,
} from "@/service/api/plugin";
import { fetchMarketProduct } from "@/service/api/market-account";

const props = defineProps<{
  plugins: PluginStatus[];
  disabled: boolean;
  // 当前登录的市场账户（后台内查看会话）；与本实例绑定的账户不一致时给出提示，避免用错账户重复付款。
  accountId?: string;
  // 市场地址：由宿主传入时直接使用；不传时组件挂载后自行读取市场配置。
  origin?: string;
  // 宿主自身的忙碌状态（如目录刷新），与本组件的忙碌合并判断。
  blocked?: boolean;
}>();
const emit = defineEmits<{
  account: [];
  pending: [id: string];
  done: [operation: PluginOperation | undefined];
  busy: [value: boolean];
  installed: [];
  // 操作失败的提示（空字符串表示清除），由宿主显示在原位置。
  failure: [text: string];
}>();

const loadedOrigin = ref("");
const marketOrigin = computed(() => props.origin ?? loadedOrigin.value);
const busy = ref(false);
const locked = computed(() => busy.value || !!props.blocked);
const approved = ref(false),
  paidApproved = ref(false),
  preview = ref<PluginPackage>(),
  selected = ref<MarketEntry>(),
  prepared = ref<PluginCommand>();
const licenses = ref<PluginEntitlements>();
const binding = ref<MarketBinding>();
// 卡片上的权限提示取已验签目录里该商品最新版本的清单（未绑定时只有免费条目）。
const signed = ref<MarketCatalog>();
const bound = computed(() => binding.value?.state === "bound");
// 登录的市场账户与本实例绑定的账户不同：许可归绑定账户，用当前账户付款不会让本实例取得授权。
const accountMismatch = computed(
  () =>
    !!props.accountId &&
    !!binding.value?.accountId &&
    props.accountId !== binding.value.accountId,
);
// 后台内购买：确认对话框 → 获取意向 → 结账小窗与进度（见 market-acquisitions.vue）。
const purchaseRequest = ref<PurchaseRequest>();
const acquisitions = ref<InstanceType<typeof MarketAcquisitions>>();

function running(value: boolean) {
  busy.value = value;
  emit("busy", value);
}
function installed(id: string) {
  return props.plugins.find((p) => p.plugin_id === id && !p.uninstalled);
}
function licensed(id: string) {
  return licenses.value?.licenses?.some(
    (l) => l.pluginId === id && l.status === "active",
  );
}
function permanentlyLicensed(id: string) {
  return licenses.value?.licenses?.some(
    (l) =>
      l.pluginId === id &&
      l.status === "active" &&
      l.expiresAt === 253402300799,
  );
}
function licenseState(id: string): LicenseState {
  const rows = licenses.value?.licenses?.filter((l) => l.pluginId === id) || [];
  if (rows.some((l) => l.status === "active"))
    return permanentlyLicensed(id) ? "owned" : "renewable";
  if (rows.some((l) => l.status === "entitlement_expired")) return "expired";
  return "none";
}
function signedScopes(product: MarketProduct) {
  const version = product.versions[0]?.version;
  return signed.value?.catalog.entries.find(
    (e) =>
      e.descriptor.pluginId === product.pluginId &&
      e.descriptor.version === version,
  )?.manifest.scopes;
}
// 重新拉取许可、绑定与已验签目录。
async function reload() {
  const [rights, site, signedCatalog] = await Promise.all([
    fetchPluginEntitlements(),
    fetchMarketBinding(),
    fetchMarketCatalog(),
  ]);
  licenses.value = rights.data || undefined;
  binding.value = site.data || undefined;
  signed.value = signedCatalog.data || undefined;
}
// 只重读宿主本地状态：许可、绑定与进行中的购买，不读市场目录，不占市场读取额度。
// 插件页从缓存恢复时调用，显示在插件详情页发起的购买与新取得的许可。
async function reloadLocal() {
  const [rights, site] = await Promise.all([
    fetchPluginEntitlements(),
    fetchMarketBinding(),
    acquisitions.value?.reload(),
  ]);
  if (rights.data) licenses.value = rights.data;
  if (site.data) binding.value = site.data;
}
function clearPreview() {
  preview.value = undefined;
  selected.value = undefined;
  prepared.value = undefined;
  approved.value = false;
  paidApproved.value = false;
}
function startPurchase(
  product: MarketProduct,
  version: string,
  type: AcquisitionKind,
) {
  if (locked.value || props.disabled || !version) return;
  const period =
    type === "trial"
      ? duration(product.price?.trialSeconds || 0)
      : billing(product);
  purchaseRequest.value = { product, version, kind: type, period };
}
function started(created: AcquisitionCreated, popup: Window | null) {
  purchaseRequest.value = undefined;
  acquisitions.value?.track(created, popup);
}
async function reconfirm(a: PluginAcquisition) {
  if (locked.value || props.disabled) return;
  running(true);
  const r = await fetchMarketProduct(a.pluginId);
  running(false);
  if (!r.data) {
    emit("failure", $t("plugin.marketOffline"));
    return;
  }
  // 仅绑定意向绑定后（scopes_unconfirmed）：此时已绑定，按锁定版本与原类型重新打开确认对话框，
  // 权限取自签名目录、勾选授予后打开第二个小窗付款（若恰好已有许可则走已拥有路径）。
  // 其他原因可改用新版本重新确认。
  if (a.reason === "scopes_unconfirmed")
    startPurchase(r.data, a.version, a.kind);
  else startPurchase(r.data, a.newerVersion || a.version, a.kind);
}
async function acquisitionEnabled() {
  const [rights, site] = await Promise.all([
    fetchPluginEntitlements(),
    fetchMarketBinding(),
  ]);
  if (rights.data) licenses.value = rights.data;
  if (site.data) binding.value = site.data;
  emit("installed");
}
async function inspect(entry: MarketEntry) {
  if (locked.value || props.disabled) return;
  clearPreview();
  emit("failure", "");
  running(true);
  const installed = props.plugins.find(
    (p) => p.plugin_id === entry.descriptor.pluginId,
  );
  const command: PluginCommand = {
    plugin_id: entry.descriptor.pluginId,
    operation_id: crypto.randomUUID(),
    action: installed && !installed.uninstalled ? "upgrade" : "import",
    target_digest: entry.descriptor.archiveSHA256,
    expected_generation: installed?.desired_generation || "0",
    approved_scopes: [],
  };
  const r = await inspectMarketPlugin(
    marketOrigin.value,
    entry.descriptor.version,
    command,
  );
  if (r.error || !r.data) emit("failure", $t("plugin.marketInspectError"));
  else {
    preview.value = r.data;
    selected.value = entry;
    prepared.value = command;
  }
  running(false);
}
async function confirmInstall() {
  if (
    locked.value ||
    props.disabled ||
    !approved.value ||
    !prepared.value ||
    !preview.value ||
    !selected.value ||
    (preview.value.entitlement_mode === "paid" && !paidApproved.value)
  )
    return;
  const command = {
    ...prepared.value,
    approved_scopes: preview.value.scopes,
    confirm_paid: paidApproved.value,
  };
  running(true);
  emit("pending", command.operation_id);
  const r = await installMarketPlugin(
    marketOrigin.value,
    selected.value.descriptor.version,
    command,
  );
  clearPreview();
  running(false);
  emit("done", r.data || undefined);
}
// 安装与更新走同一条路：按签名目录解析该版本后打开安装预览；已安装时预览里的操作自动是升级。
async function inspectProduct(product: MarketProduct, version: string) {
  if (locked.value || props.disabled) return;
  running(true);
  clearPreview();
  emit("failure", "");
  // Public descriptions never authorize downloads. Resolve the exact version through signed v1/v2 distribution.
  const result = await fetchMarketCatalog();
  const entry = result.data?.catalog.entries.find(
    (e) =>
      e.descriptor.pluginId === product.pluginId &&
      e.descriptor.version === version,
  );
  running(false);
  if (entry) await inspect(entry);
  else
    emit(
      "failure",
      result.error
        ? $t("plugin.marketOffline")
        : $t("plugin.marketAccessRequired"),
    );
}
onMounted(async () => {
  if (props.origin !== undefined) return;
  const r = await fetchMarketConfig();
  if (r.data) loadedOrigin.value = r.data.origin;
  else emit("failure", $t("plugin.marketConfigError"));
});
defineExpose({
  install: inspectProduct,
  purchase: startPurchase,
  update: inspectProduct,
  licenseState,
  installed,
  reload,
  reloadLocal,
  // 市场目录还需要的：旧版目录条目的预览、刷新时关闭预览、卡片与详情上的许可与权限提示。
  inspect,
  clearPreview,
  licensed,
  signedScopes,
  binding,
  bound,
  accountMismatch,
});
</script>
<template>
  <MarketAcquisitions
    v-if="marketOrigin"
    ref="acquisitions"
    @enabled="acquisitionEnabled"
    @reconfirm="reconfirm"
  />
  <MarketPurchaseDialog
    :request="purchaseRequest"
    :bound="bound"
    :disabled="disabled"
    @started="started"
    @close="purchaseRequest = undefined"
    @account="
      purchaseRequest = undefined;
      emit('account');
    "
  />
  <NModal
    :show="!!preview"
    preset="card"
    :title="$t('plugin.marketPreview')"
    style="width: min(640px, 92vw)"
    :mask-closable="!locked"
    :close-on-esc="!locked"
    :closable="!locked"
    @update:show="
      (value) => {
        if (!value && !locked) clearPreview();
      }
    "
  >
    <template v-if="preview"
      ><p>{{ preview.plugin_id }} · {{ preview.version }}</p>
      <p class="digest">SHA-256: {{ preview.digest }}</p>
      <p>{{ $t("plugin.scopes") }}:</p>
      <ul v-if="preview.scopes.length" class="scope-list" style="margin: 4px 0; padding-left: 20px">
        <li v-for="item in scopeLines(preview.scopes)" :key="item.code">
          <code>{{ item.code }}</code
          ><template v-if="item.text"> · {{ item.text }}</template>
        </li>
      </ul>
      <ScopeWarnings :scopes="preview.scopes" />
      <p>{{ $t("plugin.marketEnableHint") }}</p>
      <NAlert
        v-if="preview.entitlement_mode === 'paid'"
        type="warning"
        class="my-12px"
        ><NCheckbox v-model:checked="paidApproved" :disabled="locked">{{
          $t("plugin.confirmPaid")
        }}</NCheckbox></NAlert
      >
      <NCheckbox v-model:checked="approved" :disabled="locked">{{
        $t("plugin.marketApprove")
      }}</NCheckbox
      ><NSpace class="mt-16px"
        ><NButton
          type="primary"
          :loading="locked"
          :disabled="
            !approved ||
            locked ||
            disabled ||
            (preview.entitlement_mode === 'paid' && !paidApproved)
          "
          @click="confirmInstall"
          >{{ $t("plugin.confirm") }}</NButton
        ><NButton :disabled="locked" @click="clearPreview">{{
          $t("plugin.cancel")
        }}</NButton></NSpace
      ></template
    >
  </NModal>
</template>
<style scoped>
.digest {
  overflow-wrap: anywhere;
  margin: 12px 0;
}
</style>
