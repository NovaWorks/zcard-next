<script setup lang="ts">
// 市场插件详情：隐藏路由 /plugin-market/:pluginId，每个插件一个后台标签，标签名在详情加载后设为插件名称。
// 资料来自 fetchMarketProduct；安装、许可与更新状态由本页自己拉取（已安装插件、授权、更新检查），直达链接与刷新都成立。
// 安装、购买、试用、更新、续费交给 MarketActions，进行中的操作与结果用 usePluginOperation（与插件页共用）。
// 需要 plugin:manage（router/permissions.ts）；列表加载后若本实例不允许管理插件，只给提示与返回按钮。
import {
  computed,
  effectScope,
  h,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  shallowRef,
  type VNode,
} from "vue";
import { useRoute, useRouter } from "vue-router";
import { $t } from "@/locales";
import { checkAuth } from "@/directives";
import { useTabStore } from "@/store/modules/tab";
import { formatMarketCents } from "@/utils/money";
import { scopeLines } from "@/components/plugin/scopes";
import ScopeWarnings from "@/components/plugin/scope-warnings.vue";
import { errorReason, marketRateLimited } from "@/components/plugin/schema";
import { marketMedia } from "@/components/plugin/market-media";
import MarketActions, {
  billing,
  duration,
  priceSummary,
  type LicenseState,
} from "@/components/plugin/market-actions.vue";
import { fetchMarketConfig } from "@/service/api/plugin";
import {
  fetchMarketProduct,
  fetchMarketUpdates,
  type MarketProduct,
} from "@/service/api/market-account";
import { usePluginOperation } from "@/hooks/business/plugin-operation";
import { useMarketAccount } from "@/hooks/business/market-account";

defineOptions({ name: "PluginMarketDetail" });
const props = defineProps<{ pluginId: string }>();

const route = useRoute(),
  router = useRouter();
const tabStore = useTabStore();
// 组件按标签 ID（完整路径）挂载，记下自己的标签，详情加载慢时用户切走也不会改错标签。
const tabId = tabStore.getTabIdByRoute(route);

const actionsBusy = ref(false);
const {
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
} = usePluginOperation({ blocked: () => actionsBusy.value });
const actions = ref<InstanceType<typeof MarketActions>>();

const origin = ref("");
const product = shallowRef<MarketProduct>();
const productLoading = ref(true);
// 加载结果：notFound 插件不存在或已下架；offline 市场不可达或配置读取失败。
const state = ref<"ok" | "notFound" | "offline" | "unconfigured">("ok");
const offlineText = ref("");
const failure = ref("");
const selectedVersion = ref("");
const subTab = ref("intro");
const update = ref<{ currentVersion: string; latestVersion: string }>();

// 后台内的市场账户查看会话（与插件页共用同一份浏览器凭据），只用来比对登录账户与本实例绑定的账户。
// 市场地址读到后才创建：创建时若地址为空，会被当作换了市场而清掉已保存的会话。
const accountScope = effectScope(true);
const account = shallowRef<ReturnType<typeof useMarketAccount>>();
const accountId = computed(() => account.value?.profile.value?.customer.accountId || "");
function watchAccount() {
  if (!account.value && origin.value)
    account.value = accountScope.run(() => useMarketAccount(() => origin.value));
}

const permitted = computed(
  () => checkAuth("plugin:manage") && !loadError.value && managementAllowed.value,
);
const disabled = computed(() => busy.value || loading.value || !!pending.value);
const locked = computed(() => disabled.value || actionsBusy.value);

async function loadProduct() {
  productLoading.value = true;
  failure.value = "";
  const config = await fetchMarketConfig();
  if (!config.data) {
    state.value = "offline";
    offlineText.value = $t("plugin.marketConfigError");
    productLoading.value = false;
    return;
  }
  origin.value = config.data.origin;
  if (!origin.value) {
    state.value = "unconfigured";
    productLoading.value = false;
    return;
  }
  watchAccount();
  const [r, updates] = await Promise.all([
    fetchMarketProduct(props.pluginId),
    fetchMarketUpdates(),
  ]);
  update.value = updates.data?.items.find((u) => u.pluginId === props.pluginId);
  productLoading.value = false;
  if (!r.data) {
    const status = (r.error as { response?: { status?: number } } | null)?.response?.status;
    if (status === 404 || errorReason(r.error) === "market.NOT_FOUND") state.value = "notFound";
    else {
      state.value = "offline";
      offlineText.value = $t(marketRateLimited(r.error) ? "plugin.marketRateLimited" : "plugin.marketOffline");
    }
    return;
  }
  state.value = "ok";
  product.value = r.data;
  if (!r.data.versions.some((v) => v.version === selectedVersion.value))
    selectedVersion.value = r.data.versions[0]?.version || "";
  tabStore.setTabLabel(r.data.name, tabId);
  await nextTick();
  await actions.value?.reload();
}
// 安装或购买完成后：重拉插件列表、许可与更新检查。
async function reloadState() {
  await refresh();
  const [updates] = await Promise.all([fetchMarketUpdates(), actions.value?.reload()]);
  if (updates.data)
    update.value = updates.data.items.find((u) => u.pluginId === props.pluginId);
}
// 「加载失败 → 重试」：插件列表读到且允许管理时，若详情尚未加载（挂载时因列表失败跳过了）则补加载。
async function retryLoad() {
  await refresh();
  if (permitted.value && !product.value && state.value === "ok") await loadProduct();
}
function backToMarket() {
  void router.push({ name: "plugin", query: { tab: "market" } });
}

const selected = computed(() =>
  product.value?.versions.find((v) => v.version === selectedVersion.value),
);
const paid = computed(() => selected.value?.mode === "paid");
const installedRow = computed(() =>
  plugins.value.find((p) => p.plugin_id === props.pluginId && !p.uninstalled),
);
const license = computed<LicenseState>(() =>
  actions.value?.licenseState(props.pluginId) ?? "none",
);
const licensed = computed(() => !!actions.value?.licensed(props.pluginId));
const bound = computed(() => !!actions.value?.bound);
// 已安装的版本：更新检查给出时用它；没有可更新项时即为最新版本。
const installedVersion = computed(() =>
  installedRow.value
    ? update.value?.currentVersion || product.value?.versions[0]?.version || ""
    : "",
);
const licenseStateText: Record<LicenseState, App.I18n.I18nKey> = {
  none: "plugin.acqStateNone",
  owned: "plugin.acqStateOwned",
  renewable: "plugin.acqStateRenewable",
  expired: "plugin.acqStateExpired",
};

const priceText = computed(() =>
  product.value ? priceSummary(product.value) : $t("plugin.freePlugins"),
);
// 只读的授权方式：市场每个插件同一时刻只有一种收费方式。
const licenseText = computed(() => {
  const p = product.value;
  if (!p?.price || p.billingMode === "free") return "";
  const price = `${formatMarketCents(p.price.amount)} ${p.price.currency}`;
  return p.billingMode === "perpetual"
    ? $t("plugin.detailPerpetualLicense", { price })
    : $t("plugin.detailTermLicense", { price, period: billing(p) });
});
const trialText = computed(() => {
  const seconds = product.value?.price?.trialSeconds || 0;
  return seconds > 0 ? $t("plugin.detailTrial", { period: duration(seconds) }) : "";
});

interface Action {
  key: string;
  label: string;
  run?: () => void;
}
// 主按钮：按所选版本的收费方式、许可状态与安装状态给出，第一项为主按钮。
const buttons = computed<Action[]>(() => {
  const p = product.value,
    version = selectedVersion.value;
  if (!p || !selected.value) return [];
  const list: Action[] = [];
  if (!paid.value || licensed.value) {
    if (!installedRow.value)
      list.push({
        key: "install",
        label: $t(paid.value ? "plugin.acqInstall" : "plugin.detailInstall"),
        run: () => actions.value?.purchase(p, version, "purchase"),
      });
    else if (installedVersion.value !== version)
      list.push({
        key: "update",
        label: $t("plugin.detailUpdate"),
        run: () => actions.value?.update(p, version),
      });
    else list.push({ key: "installed", label: $t("plugin.detailInstalled") });
  }
  if (paid.value && p.sellable && license.value !== "owned") {
    if (license.value === "none") {
      list.push({
        key: "purchase",
        label: $t("plugin.detailPurchaseInstall"),
        run: () => actions.value?.purchase(p, version, "purchase"),
      });
      if ((p.price?.trialSeconds || 0) > 0)
        list.push({
          key: "trial",
          label: $t("plugin.acqTrial"),
          run: () => actions.value?.purchase(p, version, "trial"),
        });
    } else
      list.push({
        key: "renew",
        label: $t("plugin.acqRenew"),
        run: () => actions.value?.purchase(p, version, "renew"),
      });
  }
  return list;
});

const images = computed(() =>
  (product.value?.images || []).map((path) => marketMedia(origin.value, path)).filter(Boolean),
);
const updatedAt = computed(() => {
  const times = (product.value?.history || []).map((release) => release.publishedAt).filter(Boolean);
  return times.length ? new Date(Math.max(...times) * 1000).toLocaleDateString() : "—";
});
// 所选版本的权限取自已验签目录（未连接市场账户时只有免费条目）。
const scopes = computed(() => {
  const p = product.value;
  if (!p || !selected.value) return undefined;
  return actions.value?.signedScopes({ ...p, versions: [selected.value] });
});
const statusText = computed(() => {
  if (!installedRow.value) return $t("plugin.detailNotInstalled");
  if (update.value)
    return $t("plugin.detailUpdateAvailable", {
      current: update.value.currentVersion,
      latest: update.value.latestVersion,
    });
  return $t("plugin.detailInstalled");
});

// 截图预览：工具栏前加“第几张 / 共几张”，其余沿用 Naive 自带按钮（左右切换、缩放、关闭）。
const shotIndex = ref(0);
function shotToolbar({ nodes }: { nodes: Record<string, VNode> }) {
  return [
    h("span", { class: "shot-counter", "aria-live": "polite" }, `${shotIndex.value + 1} / ${images.value.length}`),
    nodes.prev,
    nodes.next,
    nodes.zoomOut,
    nodes.zoomIn,
    nodes.resizeToOriginalSize,
    nodes.close,
  ];
}
// Naive 的标签不带 tab 角色：补上角色与选中状态，读屏与键盘用户能识别子标签。
function tabProps(name: string) {
  return { role: "tab", "aria-selected": subTab.value === name } as Record<string, unknown>;
}
function focusRefresh() {
  if (permitted.value) void refresh();
}
onMounted(async () => {
  restorePending();
  await refresh();
  if (pending.value) void queryOperation();
  if (permitted.value) await loadProduct();
  else productLoading.value = false;
  window.addEventListener("focus", focusRefresh);
});
onBeforeUnmount(() => {
  window.removeEventListener("focus", focusRefresh);
  accountScope.stop();
});
</script>

<template>
  <div class="plugin-market-detail">
    <!-- 购买进度、购买确认与安装预览：有管理权限时常驻，详情加载前就要能拉许可与已验签目录 -->
    <MarketActions
      v-if="permitted"
      ref="actions"
      :plugins="plugins"
      :disabled="disabled"
      :origin="origin"
      :account-id="accountId"
      @busy="(value) => (actionsBusy = value)"
      @pending="persistPending"
      @failure="(text) => (failure = text)"
      @installed="reloadState"
      @account="router.push({ name: 'plugin', query: { tab: 'account' } })"
      @done="
        async (result) => {
          if (result) resultMessage(result);
          else message = $t('plugin.unknown');
          await reloadState();
        }
      "
    />
    <!-- 操作失败、结果提示与进行中的操作：不论详情加载成功、插件不存在还是市场离线都显示 -->
    <NAlert v-if="failure" type="error" role="alert" class="mb-12px">{{ failure }}</NAlert>
    <NAlert v-if="message" type="info" role="status" class="mb-12px">{{ message }}</NAlert>
    <NCard v-if="pending" :title="$t('plugin.pending')" size="small" class="mb-12px">
      <p>
        {{ $t("plugin.operation") }}: <code>{{ pending }}</code>
      </p>
      <NButton class="mt-8px" :loading="busy" @click="queryOperation">{{ $t("plugin.query") }}</NButton>
    </NCard>
    <p v-if="outcome" role="status" class="outcome">
      {{ $t("plugin.operation") }}: {{ outcome.operation_id }} · {{ outcome.phase }}
      {{ outcome.failure_code }}
    </p>
    <!-- 首次加载：插件列表或详情还没回来 -->
    <NCard v-if="(!loaded && !loadError) || (permitted && productLoading)" :bordered="false">
      <NSkeleton text :repeat="2" />
      <NSkeleton text style="width: 60%" />
      <NSkeleton height="180px" class="mt-16px" :sharp="false" />
    </NCard>
    <NCard v-else-if="loadError" :bordered="false">
      <NAlert type="error" role="alert">{{ $t("plugin.loadFailed") }}</NAlert>
      <NButton class="mt-12px" :loading="loading" @click="retryLoad">{{ $t("plugin.acqRetry") }}</NButton>
    </NCard>
    <NCard v-else-if="!permitted" :bordered="false">
      <NResult status="info" :title="$t('plugin.detailNoPermission')" :description="$t('plugin.readonly')">
        <template #footer>
          <NButton @click="backToMarket">{{ $t("plugin.detailBack") }}</NButton>
        </template>
      </NResult>
    </NCard>
    <template v-else>
      <NCard v-if="state === 'notFound'" :bordered="false">
        <NResult status="warning" :title="$t('plugin.detailNotFound')" :description="pluginId">
          <template #footer>
            <NButton type="primary" @click="backToMarket">{{ $t("plugin.detailBack") }}</NButton>
          </template>
        </NResult>
      </NCard>
      <NCard v-else-if="state === 'offline' || state === 'unconfigured'" :bordered="false">
        <NAlert :type="state === 'offline' ? 'error' : 'info'" role="alert">
          {{
            state === "offline" ? offlineText : $t("plugin.marketUnconfigured")
          }}
        </NAlert>
        <NSpace class="mt-12px">
          <NButton v-if="state === 'offline'" type="primary" :loading="productLoading" @click="loadProduct">
            {{
              $t("plugin.acqRetry")
            }}
          </NButton>
          <NButton @click="backToMarket">{{ $t("plugin.detailBack") }}</NButton>
        </NSpace>
      </NCard>
      <template v-else-if="product">
        <NCard :bordered="false" class="detail-hero">
          <div class="hero-row">
            <div class="hero-icon" aria-hidden="true">
              <img v-if="images[0]" :src="images[0]" alt="" referrerpolicy="no-referrer" />
              <svg v-else viewBox="0 0 32 32" fill="none" stroke="currentColor" stroke-width="1.6">
                <path
                  d="M5 7h8V5a3 3 0 0 1 6 0v2h8v8h-2a3 3 0 0 0 0 6h2v6h-8v-2a3 3 0 0 0-6 0v2H5v-8h2a3 3 0 0 0 0-6H5z"
                />
              </svg>
            </div>
            <div class="hero-text">
              <h1>{{ product.name }}</h1>
              <p>{{ product.description || $t("plugin.productDescriptionFallback") }}</p>
              <NSpace :size="6" class="mt-8px">
                <NTag v-if="product.recommended" size="small" type="primary" :bordered="false">
                  {{
                    $t("plugin.recommended")
                  }}
                </NTag>
                <NTag v-if="product.category" size="small" :bordered="false">{{ product.category }}</NTag>
                <NTag v-if="product.kind" size="small" :bordered="false">{{ product.kind }}</NTag>
                <NTag v-if="product.publisher" size="small" :bordered="false">{{ product.publisher }}</NTag>
                <NTag v-if="product.versions[0]" size="small" :bordered="false">
                  v{{ product.versions[0].version }}
                </NTag>
              </NSpace>
            </div>
            <div class="hero-buy">
              <p class="detail-price" :class="{ free: product.billingMode === 'free' }">{{ priceText }}</p>
              <p v-if="trialText" class="hero-note">{{ trialText }}</p>
              <NSpace justify="end" :size="8" class="mt-8px">
                <NButton
                  v-for="(button, index) in buttons"
                  :key="button.key"
                  :type="index === 0 ? 'primary' : 'default'"
                  :disabled="!button.run || locked || !selectedVersion"
                  @click="button.run?.()"
                >
                  {{ button.label }}
                </NButton>
              </NSpace>
              <p v-if="!product.versions.length" class="hero-note">{{ $t("plugin.marketUnavailable") }}</p>
            </div>
          </div>
        </NCard>

        <div class="detail-columns">
          <NCard :bordered="false" class="detail-main">
            <NImageGroup v-if="images.length" v-model:current="shotIndex" :render-toolbar="shotToolbar">
              <div class="detail-shots" :aria-label="$t('plugin.detailShots')">
                <NImage
                  v-for="(src, index) in images"
                  :key="src"
                  :src="src"
                  object-fit="cover"
                  :img-props="{
                    alt: `${product.name} ${index + 1}`,
                    referrerpolicy: 'no-referrer',
                    loading: 'lazy',
                  }"
                  :previewed-img-props="{ referrerpolicy: 'no-referrer' }"
                />
              </div>
            </NImageGroup>
            <NTabs v-model:value="subTab" type="line" animated>
              <NTabPane name="intro" :tab-props="tabProps('intro')" :tab="$t('plugin.detailIntro')">
                <p class="detail-text">{{ product.details || product.description }}</p>
              </NTabPane>
              <NTabPane name="history" :tab-props="tabProps('history')" :tab="$t('plugin.detailHistory')">
                <NEmpty v-if="!product.history?.length" :description="$t('plugin.detailNoHistory')" />
                <article v-for="release in product.history" :key="release.version" class="release">
                  <div class="release-head">
                    <strong>v{{ release.version }}</strong>
                    <span>{{
                      release.publishedAt ? new Date(release.publishedAt * 1000).toLocaleDateString() : "—"
                    }}</span>
                    <NTag size="small" :bordered="false" :type="release.status === 'withdrawn' ? 'warning' : 'success'">
                      {{
                        release.status === "withdrawn" ? $t("plugin.withdrawn") : $t("plugin.published")
                      }}
                    </NTag>
                  </div>
                  <p class="detail-text">{{ release.notes }}</p>
                </article>
              </NTabPane>
              <NTabPane name="scopes" :tab-props="tabProps('scopes')" :tab="$t('plugin.detailScopes')">
                <template v-if="scopes">
                  <ul v-if="scopes.length" class="detail-scopes">
                    <li v-for="item in scopeLines(scopes)" :key="item.code">
                      <code>{{ item.code }}</code><template v-if="item.text"> · {{ item.text }}</template>
                    </li>
                  </ul>
                  <p v-else>{{ $t("plugin.acqNoScopes") }}</p>
                  <ScopeWarnings :scopes="scopes" />
                </template>
                <p v-else class="muted">{{ $t("plugin.detailScopesUnknown") }}</p>
              </NTabPane>
            </NTabs>
          </NCard>

          <div class="detail-side">
            <NCard :bordered="false" :title="$t('plugin.detailInfo')" size="small">
              <dl class="detail-facts">
                <dt>{{ $t("plugin.detailCurrentVersion") }}</dt>
                <dd>{{ product.versions[0]?.version || "—" }}</dd>
                <dt>{{ $t("plugin.detailPublisher") }}</dt>
                <dd>{{ product.publisher || "—" }}</dd>
                <dt>{{ $t("plugin.detailUpdatedAt") }}</dt>
                <dd>{{ updatedAt }}</dd>
                <dt>{{ $t("plugin.detailCoreRange") }}</dt>
                <dd>
                  {{
                    selected
                      ? $t("plugin.detailCoreRangeValue", {
                        min: selected.minCore,
                        max: selected.maxCoreExclusive,
                      })
                      : "—"
                  }}
                </dd>
                <dt>{{ $t("plugin.detailStatus") }}</dt>
                <dd>{{ statusText }}</dd>
                <template v-if="paid">
                  <dt>{{ $t("plugin.detailLicenseState") }}</dt>
                  <dd>{{ $t(licenseStateText[license]) }}</dd>
                </template>
              </dl>
              <label class="version-label" for="plugin-market-version">{{ $t("plugin.selectVersion") }}</label>
              <select
                id="plugin-market-version"
                v-model="selectedVersion"
                class="version-select"
                :aria-label="$t('plugin.selectVersion')"
                :disabled="locked"
              >
                <option v-for="version in product.versions" :key="version.version" :value="version.version">
                  {{ version.version }} ·
                  {{ version.mode === "paid" ? $t("plugin.marketPaid") : $t("plugin.marketFree") }}
                  · Core {{ version.minCore }} ≤ v &lt; {{ version.maxCoreExclusive }}
                </option>
              </select>
              <NButton
                v-if="!paid || licensed"
                text
                type="primary"
                class="mt-12px"
                :disabled="locked || !selectedVersion"
                @click="actions?.install(product, selectedVersion)"
              >
                {{ $t("plugin.marketPreview") }}
              </NButton>
            </NCard>
            <NCard :bordered="false" :title="$t('plugin.detailLicense')" size="small" class="mt-12px">
              <p v-if="product.billingMode === 'free'">{{ $t("plugin.detailFreeLicense") }}</p>
              <template v-else>
                <p class="license-line">{{ licenseText || $t("plugin.paidPlugins") }}</p>
                <p v-if="trialText" class="muted">{{ trialText }}</p>
                <p v-if="!product.sellable" class="muted">{{ $t("plugin.marketUnavailable") }}</p>
                <template v-if="paid">
                  <p class="muted mt-8px">{{ $t("plugin.purchasedHelp") }}</p>
                  <NAlert v-if="actions?.accountMismatch" type="warning" class="mt-8px">
                    {{ $t("plugin.accountMismatch") }}
                  </NAlert>
                  <NButton
                    v-if="bound && !licensed"
                    size="small"
                    type="primary"
                    class="mt-8px"
                    @click="router.push({ name: 'plugin', query: { tab: 'account' } })"
                  >
                    {{ $t("plugin.detailBindingSync") }}
                  </NButton>
                  <template v-if="!bound">
                    <p class="muted mt-8px">{{ $t("plugin.acqUnboundHint") }}</p>
                    <NButton
                      size="small"
                      class="mt-8px"
                      @click="router.push({ name: 'plugin', query: { tab: 'account' } })"
                    >
                      {{ $t("plugin.accountSetup") }}
                    </NButton>
                  </template>
                </template>
              </template>
            </NCard>
          </div>
        </div>
      </template>
      <!-- 兜底：允许管理但详情尚未加载（如列表刚恢复），给出加载入口而不是空白 -->
      <NCard v-else :bordered="false">
        <NSpace>
          <NButton type="primary" :loading="productLoading" @click="loadProduct">
            {{ $t("plugin.acqRetry") }}
          </NButton>
          <NButton @click="backToMarket">{{ $t("plugin.detailBack") }}</NButton>
        </NSpace>
      </NCard>
    </template>
  </div>
</template>

<style scoped>
.plugin-market-detail {
  min-width: 0;
}
.hero-row {
  display: flex;
  gap: 18px;
  align-items: center;
}
.hero-icon {
  width: 64px;
  height: 64px;
  flex: none;
  display: grid;
  place-items: center;
  overflow: hidden;
  border-radius: 14px;
  color: rgb(var(--primary-color));
  background: rgb(var(--primary-color) / 0.12);
}
.hero-icon img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}
.hero-icon svg {
  width: 32px;
  height: 32px;
}
.hero-text {
  min-width: 0;
  flex: 1;
}
.hero-text h1 {
  margin: 0;
  font-size: 20px;
  font-weight: 650;
  overflow-wrap: anywhere;
}
.hero-text p {
  margin: 4px 0 0;
  opacity: 0.7;
  overflow-wrap: anywhere;
}
.hero-buy {
  flex: none;
  text-align: right;
  max-width: 320px;
}
.detail-price {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  color: rgb(var(--warning-color));
}
.detail-price.free {
  color: rgb(var(--success-color));
}
.hero-note {
  margin: 2px 0 0;
  font-size: 12px;
  opacity: 0.6;
}
.outcome {
  margin: 0 0 12px;
  font-size: 12px;
  opacity: 0.7;
}
.detail-columns {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 300px;
  gap: 12px;
  margin-top: 12px;
  align-items: start;
}
.detail-shots {
  display: flex;
  gap: 10px;
  overflow-x: auto;
  padding-bottom: 4px;
  margin-bottom: 8px;
}
.detail-shots :deep(.n-image) {
  flex: none;
  border-radius: 8px;
  overflow: hidden;
  cursor: zoom-in;
  border: 1px solid rgb(var(--base-text-color) / 0.1);
}
.detail-shots :deep(img) {
  display: block;
  width: 176px;
  height: 99px;
}
.detail-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  line-height: 1.7;
  margin: 4px 0 0;
}
.release {
  padding: 10px 0;
  border-bottom: 1px solid rgb(var(--base-text-color) / 0.08);
}
.release:last-child {
  border-bottom: 0;
}
.release-head {
  display: flex;
  gap: 10px;
  align-items: center;
}
.release-head span {
  font-size: 12px;
  opacity: 0.6;
}
.detail-scopes {
  margin: 4px 0;
  padding-left: 20px;
  line-height: 1.9;
}
.muted {
  font-size: 12px;
  opacity: 0.65;
  margin: 4px 0 0;
}
.license-line {
  margin: 0;
  font-weight: 600;
}
.detail-facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 8px 14px;
  margin: 0 0 14px;
}
.detail-facts dt {
  opacity: 0.6;
}
.detail-facts dd {
  margin: 0;
  overflow-wrap: anywhere;
}
.version-label {
  display: block;
  font-size: 12px;
  opacity: 0.7;
  margin-bottom: 6px;
}
.version-select {
  width: 100%;
  min-width: 0;
  min-height: 40px;
  padding: 8px;
  color: inherit;
  background: transparent;
  border: 1px solid rgb(var(--base-text-color) / 0.2);
  border-radius: 6px;
  font: inherit;
}
.version-select option {
  color: initial;
}
.version-select:focus-visible {
  outline: 2px solid rgb(var(--primary-color));
  outline-offset: 2px;
}
:global(.n-image-preview-toolbar .shot-counter) {
  padding: 0 10px 0 4px;
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}
@media (max-width: 960px) {
  .detail-columns {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 640px) {
  .hero-row {
    flex-wrap: wrap;
  }
  .hero-buy {
    text-align: left;
    max-width: none;
    width: 100%;
  }
  .hero-buy :deep(.n-space) {
    justify-content: flex-start !important;
  }
}
</style>
