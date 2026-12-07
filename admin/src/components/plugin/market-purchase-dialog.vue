<script setup lang="ts">
// 购买前确认：锁定版本、价格与周期、逐条权限，勾选授予后创建获取意向。
// 版本摘要与权限取自已验签目录（不是公开商品页），服务端会再按清单核对一次。
// 付费时在点击回调里同步先开空白结账小窗（避开弹窗拦截），拿到地址后交给宿主导航。
// 未绑定的实例读不到付费条目：两段式（裁定 R29）——先发起“仅绑定”意向，小窗里只登录与绑定、不付款；
// 绑定后进度里展示该版本真实权限，管理员确认后再以带摘要与权限的新意向打开付款小窗。
import { computed, ref, watch } from "vue";
import { $t } from "@/locales";
import { formatMarketCents } from "@/utils/money";
import { scopeLines } from "@/components/plugin/scopes";
import ScopeWarnings from "@/components/plugin/scope-warnings.vue";
import { createErrorText, kindText } from "@/components/plugin/acquisition-text";
import { openCheckoutWindow } from "@/components/plugin/checkout";
import {
  createAcquisition,
  fetchMarketCatalog,
  type AcquisitionCreated,
  type AcquisitionKind,
  type MarketEntry,
} from "@/service/api/plugin";
import type { MarketProduct } from "@/service/api/market-account";

export interface PurchaseRequest {
  product: MarketProduct;
  version: string;
  kind: AcquisitionKind;
  period: string;
}

const props = defineProps<{
  request?: PurchaseRequest;
  bound: boolean;
  disabled: boolean;
}>();
const emit = defineEmits<{
  started: [created: AcquisitionCreated, popup: Window | null];
  account: [];
  close: [];
}>();

const entry = ref<MarketEntry>();
const loading = ref(false),
  busy = ref(false),
  granted = ref(false),
  failure = ref(""),
  needsBinding = ref(false),
  unconfirmed = ref(false);
const free = computed(() => entry.value?.manifest.entitlement.mode === "free");
const trial = computed(() => props.request?.kind === "trial");
const scopes = computed(() => entry.value?.manifest.scopes || []);
const price = computed(() => props.request?.product.price);

watch(
  () => props.request,
  async (request) => {
    entry.value = undefined;
    granted.value = false;
    failure.value = "";
    needsBinding.value = false;
    unconfirmed.value = false;
    if (!request) return;
    loading.value = true;
    const r = await fetchMarketCatalog();
    loading.value = false;
    if (props.request !== request) return;
    if (!r.data) {
      failure.value = $t("plugin.marketOffline");
      return;
    }
    const found = r.data.catalog.entries.find(
      (e) =>
        e.descriptor.pluginId === request.product.pluginId &&
        e.descriptor.version === request.version,
    );
    if (found && r.data.incompatible[found.descriptor.archiveSHA256]) {
      failure.value = `${$t("plugin.packageIncompatible")}: ${r.data.incompatible[found.descriptor.archiveSHA256]}`;
      return;
    }
    if (found) {
      entry.value = found;
      if (found.manifest.entitlement.mode !== "free" && !price.value)
        failure.value = $t("plugin.marketUnavailable");
      return;
    }
    // 未绑定的实例只能读免费目录：付费版本按公开价目发起，权限在绑定后再确认。
    const publicVersion = request.product.versions.find(
      (v) => v.version === request.version,
    );
    if (
      !props.bound &&
      publicVersion?.mode === "paid" &&
      price.value &&
      request.kind !== "renew"
    ) {
      unconfirmed.value = true;
      return;
    }
    needsBinding.value = !props.bound;
    failure.value = props.bound
      ? $t("plugin.acqEntryMissing")
      : $t("plugin.acqBindFirst");
  },
  { immediate: true },
);

function confirm() {
  const request = props.request;
  const target = entry.value;
  // 仅绑定不授予任何权限、不付款，不需要勾选；付款前确认权限时才要求勾选授予。
  if (
    !request ||
    (!target && !unconfirmed.value) ||
    (!granted.value && !unconfirmed.value) ||
    busy.value ||
    props.disabled
  )
    return;
  const paid = unconfirmed.value || !free.value;
  if (paid && !price.value) return;
  // 必须在点击回调里同步打开，之后才能 await。
  const popup = paid ? openCheckoutWindow() : null;
  busy.value = true;
  failure.value = "";
  void createAcquisition({
    pluginId: request.product.pluginId,
    version: request.version,
    // 仅绑定意向不带摘要、权限与价格修订：服务端绑定后只解析权限并停下，不付款、不安装。
    digest: target?.descriptor.archiveSHA256 || "",
    approvedScopes: target ? [...target.manifest.scopes] : [],
    ...(paid && !unconfirmed.value
      ? { priceRevision: price.value!.revision }
      : {}),
    returnOrigin: location.origin,
    kind: request.kind,
  }).then((r) => {
    busy.value = false;
    if (!r.data) {
      if (popup && !popup.closed) popup.close();
      failure.value = createErrorText(r.error);
      return;
    }
    emit("started", r.data, popup);
  });
}
</script>

<template>
  <NModal
    :show="!!request"
    preset="card"
    style="width: min(640px, 92vw)"
    :title="
      request ? `${request.product.name} · ${kindText(request.kind)}` : ''
    "
    :mask-closable="!busy"
    :close-on-esc="!busy"
    :closable="!busy"
    @update:show="(value) => !value && !busy && emit('close')"
  >
    <template v-if="request">
      <NSpin v-if="loading" size="small" />
      <template v-if="entry">
        <dl class="purchase-facts">
          <dt>{{ $t("plugin.acqVersion") }}</dt>
          <dd>v{{ entry.descriptor.version }}</dd>
          <dt>{{ $t("plugin.acqPrice") }}</dt>
          <dd v-if="free">{{ $t("plugin.marketFree") }}</dd>
          <dd v-else-if="trial">
            {{ $t("plugin.acqTrialPrice", { period: request.period }) }}
          </dd>
          <dd v-else-if="price">
            {{ formatMarketCents(price.amount) }} {{ price.currency }} ·
            {{ request.period }}
          </dd>
          <dd v-else>—</dd>
        </dl>
        <p class="digest">SHA-256: {{ entry.descriptor.archiveSHA256 }}</p>
        <p>{{ $t("plugin.scopes") }}:</p>
        <ul v-if="scopes.length" class="scope-list">
          <li v-for="item in scopeLines(scopes)" :key="item.code">
            <code>{{ item.code }}</code
            ><template v-if="item.text"> · {{ item.text }}</template>
          </li>
        </ul>
        <p v-else>{{ $t("plugin.acqNoScopes") }}</p>
        <ScopeWarnings :scopes="scopes" />
        <NAlert type="info" class="my-12px">
          {{
            free ? $t("plugin.acqAutoInstallFree") : $t("plugin.acqAutoInstall")
          }}
        </NAlert>
        <NCheckbox v-model:checked="granted" :disabled="busy">{{
          $t("plugin.acqGrant")
        }}</NCheckbox>
      </template>
      <template v-if="unconfirmed">
        <dl class="purchase-facts">
          <dt>{{ $t("plugin.acqVersion") }}</dt>
          <dd>v{{ request.version }}</dd>
          <dt>{{ $t("plugin.acqPrice") }}</dt>
          <dd v-if="trial">
            {{ $t("plugin.acqTrialPrice", { period: request.period }) }}
          </dd>
          <dd v-else-if="price">
            {{ formatMarketCents(price.amount) }} {{ price.currency }} ·
            {{ request.period }}
          </dd>
        </dl>
        <NAlert type="info" class="my-12px">{{
          $t("plugin.acqUnconfirmedNotice")
        }}</NAlert>
      </template>
      <NAlert v-if="failure" type="error" role="alert" class="my-12px">{{
        failure
      }}</NAlert>
      <NSpace class="mt-16px">
        <NButton
          v-if="entry || unconfirmed"
          type="primary"
          :loading="busy"
          :disabled="
            (!granted && !unconfirmed) ||
            busy ||
            disabled ||
            ((unconfirmed || !free) && !price)
          "
          @click="confirm"
          >{{
            unconfirmed ? $t("plugin.acqBindContinue") : $t("plugin.acqContinue")
          }}</NButton
        >
        <NButton
          v-if="needsBinding || unconfirmed"
          :type="unconfirmed ? 'default' : 'primary'"
          @click="emit('account')"
          >{{ $t("plugin.accountSetup") }}</NButton
        >
        <NButton :disabled="busy" @click="emit('close')">{{
          $t("plugin.cancel")
        }}</NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.purchase-facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 6px 16px;
  margin: 0 0 8px;
}
.purchase-facts dt {
  opacity: 0.6;
}
.purchase-facts dd {
  margin: 0;
}
.digest {
  overflow-wrap: anywhere;
  font-size: 12px;
  opacity: 0.7;
}
.scope-list {
  margin: 4px 0;
  padding-left: 20px;
}
</style>
