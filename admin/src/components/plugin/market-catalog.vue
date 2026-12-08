<script setup lang="ts">
// 插件市场列表：左侧「分类 / 类型」栏 + 顶部筛选标签 + 卡片网格。
// 卡片只展示资料与状态，整张卡片和「详情」都进入插件详情页（/plugin-market/:pluginId）；
// 安装、购买、更新与续费只在详情页发起。这里保留 MarketActions 以显示购买进度与读取许可状态。
import {
  computed,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  watch,
} from "vue";
import { useRouter } from "vue-router";
import { $t } from "@/locales";
import { marketMedia } from "@/components/plugin/market-media";
import { marketRateLimited } from "@/components/plugin/schema";
import MarketActions, {
  priceSummary,
  type LicenseState,
} from "@/components/plugin/market-actions.vue";
import {
  fetchMarketConfig,
  fetchMarketCatalog,
  type MarketCatalog,
  type PluginStatus,
  type PluginOperation,
} from "@/service/api/plugin";
import {
  fetchMarketProducts,
  fetchMarketFacets,
  fetchMarketUpdates,
  type MarketProduct,
  type MarketPage,
} from "@/service/api/market-account";

const props = defineProps<{
  plugins: PluginStatus[];
  disabled: boolean;
  advanced?: boolean;
  accountId?: string;
  // 市场标签当前是否可见（组件用 v-show 常驻，切到其他标签时仍挂载）。
  active?: boolean;
}>();
const emit = defineEmits<{
  account: [];
  pending: [id: string];
  done: [operation: PluginOperation | undefined];
  busy: [value: boolean];
  installed: [];
}>();
const router = useRouter();

type Filter = "all" | "recommended" | "free" | "paid";
const filters: { name: Filter; label: App.I18n.I18nKey }[] = [
  { name: "all", label: "plugin.allPlugins" },
  { name: "recommended", label: "plugin.recommended" },
  { name: "free", label: "plugin.freePlugins" },
  { name: "paid", label: "plugin.paidPlugins" },
];
const products = ref<MarketPage<MarketProduct>>();
const syncedAt = ref(0);
const query = ref("");
const filter = ref<Filter>("all");
const category = ref(""),
  kind = ref("");
const facets = ref<{ categories: string[]; kinds: string[] }>({
  categories: [],
  kinds: [],
});
// 可更新的插件（插件 ID → 最新版本），卡片上显示「有更新」。
const updates = ref<Record<string, string>>({});
// 已安装插件的版本指纹：安装、升级或卸载完成后会变化（含在插件详情页完成的），据此重查「有更新」。
const installedKey = computed(() =>
  props.plugins
    .filter((p) => !p.uninstalled)
    .map((p) => `${p.plugin_id}@${p.observed_digest}@${p.reconciliation_pending}`)
    .sort()
    .join(","),
);
// 上次更新检查对应的指纹与请求序号（旧响应不覆盖新结果）。
let updatesFor = "",
  updatesRequest = 0;
function applyUpdates(items: { pluginId: string; latestVersion: string }[], key: string) {
  updates.value = Object.fromEntries(items.map((item) => [item.pluginId, item.latestVersion]));
  updatesFor = key;
}
async function refreshUpdates() {
  const key = installedKey.value,
    request = ++updatesRequest;
  const u = await fetchMarketUpdates();
  if (u.data && request === updatesRequest) applyUpdates(u.data.items, key);
}
const visibleProducts = computed(() => products.value?.items || []);
const searchedFilters = ref<Record<string, string | boolean>>({});
// 筛选标签：全部不带 recommended、mode；推荐带 recommended=true；免费、付费分别带 mode=free / mode=paid。
function filterQuery() {
  return {
    q: query.value,
    ...(filter.value === "recommended" ? { recommended: true } : {}),
    ...(filter.value === "free" ? { mode: "free" } : {}),
    ...(filter.value === "paid" ? { mode: "paid" } : {}),
    ...(category.value ? { category: category.value } : {}),
    ...(kind.value ? { kind: kind.value } : {}),
  };
}
const facetGroups = computed(() => [
  {
    label: "plugin.category" as App.I18n.I18nKey,
    values: facets.value.categories,
    current: category.value,
    pick: (value: string) => (category.value = value),
  },
  {
    label: "plugin.kind" as App.I18n.I18nKey,
    values: facets.value.kinds,
    current: kind.value,
    pick: (value: string) => (kind.value = value),
  },
]);
function pickFacet(pick: (value: string) => void, value: string) {
  pick(value);
  void refresh(false);
}
function pickFilter(value: Filter) {
  if (filter.value === value) return;
  filter.value = value;
  void refresh(false);
}
function accent(id: string) {
  return ["violet", "blue", "teal", "amber"][
    Array.from(id).reduce((n, c) => n + c.charCodeAt(0), 0) % 4
  ];
}
function initial(product: MarketProduct) {
  return Array.from(product.name || product.pluginId)[0]?.toUpperCase() || "?";
}
function byline(product: MarketProduct) {
  const version = product.versions[0]?.version;
  return [product.publisher, version ? `v${version}` : ""]
    .filter(Boolean)
    .join(" · ");
}
// 进入插件详情页（后台标签页）；「更新」标签与卡片都走这里。
function showDetail(id: string) {
  void router.push({ name: "plugin-market", params: { pluginId: id } });
}

// 购买进度、许可与安装状态读 MarketActions。
const actions = ref<InstanceType<typeof MarketActions>>();
const savedOrigin = ref(""),
  busy = ref(false),
  actionsBusy = ref(false),
  failure = ref("");
function media(path: string) {
  return marketMedia(savedOrigin.value, path);
}
// 目录自身的忙碌与 MarketActions 的忙碌合并判断。
const locked = computed(() => busy.value || actionsBusy.value);
const catalog = ref<MarketCatalog>(),
  page = ref(1);
const entries = computed(
  () =>
    catalog.value?.catalog.entries.slice(
      (page.value - 1) * 10,
      page.value * 10,
    ) || [],
);
function running(value: boolean) {
  busy.value = value;
  emit("busy", value);
}
function actionsRunning(value: boolean) {
  actionsBusy.value = value;
  emit("busy", value);
}
const installed = (id: string) => actions.value?.installed(id);
const licenseState = (id: string): LicenseState =>
  actions.value?.licenseState(id) ?? "none";
const licenseStateText: Record<LicenseState, App.I18n.I18nKey> = {
  none: "plugin.acqStateNone",
  owned: "plugin.acqStateOwned",
  renewable: "plugin.acqStateRenewable",
  expired: "plugin.acqStateExpired",
};
// full=false 只按新的筛选条件重拉列表（分类、类型、筛选标签、搜索），不重拉分类表、
// 可更新列表与许可：市场按来源地址限制目录读取频率，连续切换筛选不应成倍消耗额度。
async function refresh(full = true) {
  if (locked.value || props.disabled) return;
  full ||= !products.value;
  // 目录刷新是只读的，且会被挂载、补拉、定时与切回窗口自动触发：只置本组件忙状态，
  // 不上报父页面，免得市场离线重试的几秒里挡住已安装标签的本地上传与升级。
  busy.value = true;
  failure.value = "";
  actions.value?.clearPreview();
  searchedFilters.value = filterQuery();
  const key = installedKey.value,
    request = full ? ++updatesRequest : 0;
  const [r, f, u] = await Promise.all([
    fetchMarketProducts(searchedFilters.value),
    full ? fetchMarketFacets() : undefined,
    full ? fetchMarketUpdates() : undefined,
  ]);
  if (f?.data) facets.value = f.data;
  if (u?.data && request === updatesRequest) applyUpdates(u.data.items, key);
  if (full) await actions.value?.reload();
  products.value = r.data || undefined;
  catalog.value = undefined;
  if (r.error || !r.data) {
    const reason = (r.error as any)?.response?.data?.reason;
    if (reason === "market.ACCOUNT_UNSUPPORTED") {
      const legacy = await fetchMarketCatalog();
      catalog.value = legacy.data || undefined;
      if (legacy.error || !legacy.data)
        failure.value = $t("plugin.marketOffline");
    } else failure.value = $t(marketRateLimited(r.error) ? "plugin.marketRateLimited" : "plugin.marketOffline");
  } else syncedAt.value = Date.now();
  page.value = 1;
  busy.value = false;
}
async function moreProducts() {
  if (locked.value || props.disabled || !products.value?.nextCursor) return;
  running(true);
  const result = await fetchMarketProducts({
    cursor: products.value.nextCursor,
    ...searchedFilters.value,
  });
  if (result.data) {
    products.value.items.push(...result.data.items);
    products.value.nextCursor = result.data.nextCursor;
    failure.value = "";
  } else failure.value = $t(marketRateLimited(result.error) ? "plugin.marketRateLimited" : "plugin.marketOffline");
  running(false);
}
// 插件页被缓存且当前不在插件页（如在插件详情标签）时不自动刷新，免得在后台消耗市场读取额度。
const shown = ref(true);
function returnToPage() {
  if (
    shown.value &&
    document.visibilityState === "visible" &&
    savedOrigin.value &&
    Date.now() - syncedAt.value >= 60000
  )
    void refresh();
}
// 只在离开后回来时重读：挂载时已读过许可与进行中的购买。本组件可能在插件页激活之后才挂载
// （等权限加载完的 v-if），首次挂载不一定伴随 onActivated，所以按是否离开过判断。
let left = false;
onActivated(() => {
  shown.value = true;
  if (left && savedOrigin.value) void actions.value?.reloadLocal();
  // 回到插件页：距上次同步不足 60 秒时沿用已加载的列表与筛选，否则刷新一次。
  returnToPage();
});
onDeactivated(() => {
  shown.value = false;
  left = true;
});
// 挂载时父页面若仍在加载（disabled），首次刷新会被跳过；市场标签可见且解除后补拉一次目录。
// 只在市场标签可见时补拉：刷新期间 busy 会挡住其他标签里的本地上传与升级，
// 市场离线时目录始终为空，否则父页面每次解除忙碌都会重拉一遍。
watch(
  () => !props.disabled && !!props.active,
  (ready) => {
    if (ready && !products.value && savedOrigin.value) void refresh();
  },
);
// 已安装插件变化（本页或详情页完成安装、升级）后重查「有更新」；目录尚未加载时由首次刷新一并读取。
watch(installedKey, (key) => {
  if (products.value && savedOrigin.value && key !== updatesFor) void refreshUpdates();
});
let refreshTimer: ReturnType<typeof setInterval> | undefined;
onUnmounted(() => {
  clearInterval(refreshTimer);
  document.removeEventListener("visibilitychange", returnToPage);
});
onMounted(async () => {
  running(true);
  const r = await fetchMarketConfig();
  if (r.data) {
    savedOrigin.value = r.data.origin;
  } else failure.value = $t("plugin.marketConfigError");
  running(false);
  if (savedOrigin.value) await refresh();
  document.addEventListener("visibilitychange", returnToPage);
  refreshTimer = setInterval(returnToPage, 60000);
});
defineExpose({ showDetail, refresh });
</script>

<template>
  <section class="market-catalog" :aria-label="$t('plugin.marketTitle')">
    <NAlert v-if="!locked && !savedOrigin" type="info" class="mb-12px">
      {{
        $t("plugin.marketUnconfigured")
      }}
    </NAlert>

    <div class="catalog-toolbar">
      <NForm class="catalog-search" @submit.prevent="refresh(false)">
        <NInput
          v-model:value="query"
          :aria-label="$t('plugin.marketSearch')"
          :placeholder="$t('plugin.marketSearch')"
          clearable
        /><NButton
          attr-type="submit"
          :disabled="locked || disabled || !savedOrigin"
        >
          {{ $t("plugin.marketSearch") }}
        </NButton>
      </NForm>
      <span v-if="syncedAt" class="catalog-synced" aria-live="polite">{{ $t("plugin.marketLastChecked") }}
        {{ new Date(syncedAt).toLocaleTimeString() }}</span>
      <NButton
        quaternary
        :loading="locked"
        :disabled="locked || disabled || !savedOrigin"
        @click="refresh()"
      >
        {{ $t("plugin.marketRefresh") }}
      </NButton>
    </div>

    <div class="market-body">
      <nav class="market-side" :aria-label="$t('plugin.marketFiltersLabel')">
        <div
          v-for="group in facetGroups"
          :key="group.label"
          role="group"
          :aria-label="$t(group.label)"
          class="side-group"
        >
          <h3>{{ $t(group.label) }}</h3>
          <NButton
            v-for="value in ['', ...group.values]"
            :key="value"
            class="side-item"
            :type="group.current === value ? 'primary' : 'default'"
            :secondary="group.current === value"
            :quaternary="group.current !== value"
            :aria-pressed="group.current === value"
            :disabled="locked || disabled"
            @click="pickFacet(group.pick, value)"
          >
            {{ value || $t("plugin.allPlugins") }}
          </NButton>
        </div>
      </nav>

      <div class="market-main">
        <NTabs
          :value="filter"
          type="line"
          size="small"
          class="market-filters"
          :aria-label="$t('plugin.priceFilter')"
          @update:value="pickFilter"
        >
          <NTab
            v-for="item in filters"
            :key="item.name"
            :name="item.name"
            role="tab"
            :aria-selected="filter === item.name"
            :disabled="locked || disabled"
          >
            {{ $t(item.label) }}
          </NTab>
        </NTabs>
        <NAlert v-if="failure" type="error" role="alert" class="mt-12px">
          {{
            failure
          }}
        </NAlert>
        <!-- 购买进度（market-acquisitions）与安装、购买弹窗；进度显示在网格上方。 -->
        <MarketActions
          ref="actions"
          :plugins="plugins"
          :disabled="disabled"
          :account-id="accountId"
          :origin="savedOrigin"
          :blocked="busy"
          @busy="actionsRunning"
          @pending="(id) => emit('pending', id)"
          @done="(operation) => emit('done', operation)"
          @installed="emit('installed')"
          @account="emit('account')"
          @failure="(text) => (failure = text)"
        />
        <NEmpty
          v-if="products && !visibleProducts.length"
          :description="$t('plugin.marketEmpty')"
          class="catalog-empty"
        />
        <div
          v-if="products && visibleProducts.length"
          class="market-grid"
          :aria-busy="locked"
        >
          <NCard
            v-for="product in visibleProducts"
            :key="product.pluginId"
            size="small"
            hoverable
            class="market-card"
            @click="showDetail(product.pluginId)"
          >
            <div class="card-head">
              <div
                class="card-icon"
                :class="product.images?.[0] ? '' : accent(product.pluginId)"
                aria-hidden="true"
              >
                <img
                  v-if="product.images?.[0]"
                  :src="media(product.images[0])"
                  alt=""
                  loading="lazy"
                  referrerpolicy="no-referrer"
                />
                <span v-else>{{ initial(product) }}</span>
              </div>
              <div class="card-title">
                <div class="card-name">
                  <h2 :title="product.name">{{ product.name }}</h2>
                  <NTag
                    v-if="product.recommended"
                    size="tiny"
                    type="warning"
                    :bordered="false"
                  >
                    {{ $t("plugin.recommended") }}
                  </NTag>
                </div>
                <p class="card-byline">{{ byline(product) }}</p>
              </div>
            </div>
            <p class="card-description">
              {{ product.description || $t("plugin.productDescriptionFallback") }}
            </p>
            <div class="card-state">
              <NTag
                v-if="installed(product.pluginId)"
                size="small"
                type="success"
                :bordered="false"
              >
                {{ $t("plugin.installedTab") }}
              </NTag><NTag
                v-if="updates[product.pluginId]"
                size="small"
                type="info"
                :bordered="false"
              >
                {{ $t("plugin.cardUpdate") }}
              </NTag><NTag
                v-if="
                  product.billingMode !== 'free' &&
                    licenseState(product.pluginId) !== 'none'
                "
                size="small"
                :type="
                  licenseState(product.pluginId) === 'owned'
                    ? 'success'
                    : 'warning'
                "
                :bordered="false"
              >
                {{ $t(licenseStateText[licenseState(product.pluginId)]) }}
              </NTag><NTag
                v-if="!product.sellable && product.billingMode !== 'free'"
                size="small"
                :bordered="false"
              >
                {{ $t("plugin.marketUnavailable") }}
              </NTag>
            </div>
            <footer class="card-foot">
              <span
                class="card-price"
                :class="{ free: product.billingMode === 'free' }"
              >{{ priceSummary(product) }}</span>
              <NButton
                size="small"
                secondary
                type="primary"
                @click.stop="showDetail(product.pluginId)"
              >
                {{ $t("plugin.cardDetail") }}
              </NButton>
            </footer>
          </NCard>
        </div>
        <NButton
          v-if="products?.nextCursor"
          :disabled="locked || disabled"
          class="mt-16px"
          @click="moreProducts"
        >
          {{ $t("plugin.marketMore") }}
        </NButton>

        <!-- 旧版市场（不支持账户接口）：沿用签名目录列表。 -->
        <p v-if="catalog" class="mt-16px">
          {{ $t("plugin.marketRevision") }} {{ catalog.catalog.revision }}
        </p>
        <NEmpty
          v-if="catalog && !catalog.catalog.entries.length"
          :description="$t('plugin.marketEmpty')"
        />
        <NList v-if="catalog">
          <NListItem
            v-for="entry in entries"
            :key="entry.descriptor.archiveSHA256"
          >
            <NSpace justify="space-between" align="center">
              <div>
                <strong>{{ entry.name }}</strong>
                <p>
                  {{ entry.descriptor.pluginId }} ·
                  {{ entry.descriptor.version }} ·
                  {{
                    entry.manifest.entitlement.mode === "paid"
                      ? $t("plugin.marketPaid")
                      : $t("plugin.marketFree")
                  }}
                </p>
                <p v-if="catalog.incompatible[entry.descriptor.archiveSHA256]">
                  {{ $t("plugin.packageIncompatible") }}:
                  {{ catalog.incompatible[entry.descriptor.archiveSHA256] }}
                </p>
              </div>
              <NButton
                :disabled="
                  locked ||
                    disabled ||
                    !!catalog.incompatible[entry.descriptor.archiveSHA256]
                "
                @click="actions?.inspect(entry)"
              >
                {{ $t("plugin.marketPreview") }}
              </NButton>
            </NSpace>
          </NListItem>
        </NList>
        <NPagination
          v-if="catalog && catalog.catalog.entries.length > 10"
          v-model:page="page"
          :page-size="10"
          :item-count="catalog.catalog.entries.length"
          class="mt-16px"
        />
      </div>
    </div>
  </section>
</template>

<style scoped>
.market-catalog {
  min-width: 0;
}
.catalog-toolbar {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  padding: 0 0 16px;
}
.catalog-search {
  display: flex;
  gap: 8px;
  flex: 1;
  max-width: 480px;
  min-width: 210px;
}
.catalog-search :deep(.n-input) {
  min-width: 0;
  flex: 1;
  width: 0;
}
.catalog-synced {
  margin-left: auto;
  font-size: 12px;
  color: rgb(var(--base-text-color) / 0.55);
}
.market-body {
  display: flex;
  align-items: flex-start;
  gap: 16px;
}
.market-side {
  flex: none;
  width: 200px;
  padding: 8px;
  border-radius: 8px;
  background: rgb(var(--container-bg-color));
  border: 1px solid rgb(var(--base-text-color) / 0.08);
}
.side-group {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.side-group + .side-group {
  margin-top: 8px;
}
.side-group h3 {
  margin: 6px 10px 4px;
  font-size: 12px;
  font-weight: 500;
  color: rgb(var(--base-text-color) / 0.5);
}
.side-item {
  justify-content: flex-start;
  width: 100%;
}
.side-item :deep(.n-button__content) {
  overflow: hidden;
  text-overflow: ellipsis;
}
.market-main {
  flex: 1;
  min-width: 0;
}
.market-filters {
  margin-bottom: 12px;
}
.market-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
  gap: 16px;
  margin-top: 12px;
}
.market-card {
  cursor: pointer;
}
.market-card :deep(.n-card-content) {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
}
.card-head {
  display: flex;
  gap: 12px;
  align-items: flex-start;
}
.card-icon {
  width: 48px;
  height: 48px;
  flex: none;
  display: grid;
  place-items: center;
  border-radius: 10px;
  overflow: hidden;
  font-size: 20px;
  font-weight: 600;
  color: #fff;
  background: rgb(var(--base-text-color) / 0.06);
}
.card-icon img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}
.violet {
  background: #6d5bd0;
}
.blue {
  background: #2f6fdb;
}
.teal {
  background: #0f8a75;
}
.amber {
  background: #b7791f;
}
.card-title {
  min-width: 0;
  flex: 1;
}
.card-name {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.card-name h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.card-name :deep(.n-tag) {
  flex: none;
}
.card-byline {
  margin: 4px 0 0;
  font-size: 12px;
  color: rgb(var(--base-text-color) / 0.55);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.card-description {
  margin: 12px 0 10px;
  min-height: calc(1.6em * 2);
  line-height: 1.6;
  color: rgb(var(--base-text-color) / 0.7);
  overflow: hidden;
  overflow-wrap: anywhere;
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  line-clamp: 2;
}
.card-state {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 10px;
}
.card-state:empty {
  display: none;
}
.card-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: auto;
  padding-top: 10px;
  border-top: 1px solid rgb(var(--base-text-color) / 0.08);
}
.card-price {
  font-weight: 600;
  color: rgb(var(--warning-color));
}
.card-price.free {
  color: rgb(var(--success-color));
}
.catalog-empty {
  padding: 60px 0;
}
/* 窄屏：左侧栏收成顶部两排横向标签。 */
@media (max-width: 767px) {
  .market-body {
    flex-direction: column;
    align-items: stretch;
    gap: 12px;
  }
  .market-side {
    width: auto;
    padding: 0;
    border: 0;
    background: none;
  }
  .side-group {
    flex-direction: row;
    align-items: center;
    gap: 4px;
    overflow-x: auto;
    padding-bottom: 2px;
  }
  .side-group + .side-group {
    margin-top: 4px;
  }
  .side-group h3 {
    flex: none;
    margin: 0 6px 0 0;
  }
  .side-item {
    flex: none;
    width: auto;
  }
  .catalog-search {
    flex-basis: 100%;
    max-width: none;
  }
}
</style>
