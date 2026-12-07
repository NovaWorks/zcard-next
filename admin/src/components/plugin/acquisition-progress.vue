<script setup lang="ts">
// 单个获取意向的进度展示。阶段只看服务端进度对象；小窗信号（signalAt）或已记录的
// 订单号只用于把“等待付款”显示为“已付款，正在同步授权”，从不显示为已授权或已启用。
import { computed, onMounted, onUnmounted, ref } from "vue";
import { $t } from "@/locales";
import type { PluginAcquisition } from "@/service/api/plugin";
import { kindText, reasonText } from "@/components/plugin/acquisition-text";
import { scopeLines } from "@/components/plugin/scopes";
import ScopeWarnings from "@/components/plugin/scope-warnings.vue";

const props = defineProps<{
  acquisition: PluginAcquisition;
  signalAt?: number;
  busy: boolean;
  canReopen: boolean;
  popupBlocked: boolean;
}>();
const emit = defineEmits<{
  retry: [];
  reconfirm: [];
  reopen: [];
}>();

// 付款信号后超过 10 分钟仍未启用，提示授权同步较慢。
const SLOW_AFTER = 10 * 60 * 1000;
const now = ref(Date.now());
let clock: ReturnType<typeof setInterval> | undefined;
onMounted(() => (clock = setInterval(() => (now.value = Date.now()), 15000)));
onUnmounted(() => clearInterval(clock));

const a = computed(() => props.acquisition);
const orders = computed(() => a.value.orderIds || []);
// 仅绑定意向（裁定 R29）：绑定后只解析出权限，管理员确认后才打开付款小窗。
const bindOnly = computed(() => !!a.value.bindOnly);
const unconfirmed = computed(
  () =>
    a.value.phase === "needs_confirmation" &&
    a.value.reason === "scopes_unconfirmed",
);
const required = computed(() => a.value.requiredScopes || []);
const paidSignal = computed(
  () => !bindOnly.value && (!!props.signalAt || orders.value.length > 0),
);
// 刷新页面后没有信号时间，用创建时间近似（只影响“较慢”提示出现得早一些）。
const signalSince = computed(
  () =>
    props.signalAt || (orders.value.length ? a.value.createdAt * 1000 : 0),
);
const running = computed(
  () =>
    a.value.phase === "awaiting_payment" || a.value.phase === "installing",
);
// 配对过期、市场地址变更：沿用旧配对或旧市场重试必然再失败，只能回到目录重新发起购买（终审 F4）。
const restart = computed(
  () =>
    a.value.phase === "failed" &&
    ["pair_expired", "market_changed"].includes(a.value.reason || ""),
);
const slow = computed(
  () =>
    running.value &&
    paidSignal.value &&
    signalSince.value > 0 &&
    now.value - signalSince.value > SLOW_AFTER,
);

type Step = "bind" | "scopes" | "pay" | "sync" | "install" | "enabled";
const steps = computed<Step[]>(() =>
  bindOnly.value
    ? ["bind", "scopes"]
    : a.value.free
      ? ["install", "enabled"]
      : ["pay", "sync", "install", "enabled"],
);
const titles: Record<Step, App.I18n.I18nKey> = {
  bind: "plugin.acqStepBind",
  scopes: "plugin.acqStepConfirmScopes",
  pay: "plugin.acqStepPay",
  sync: "plugin.acqStepSync",
  install: "plugin.acqStepInstall",
  enabled: "plugin.acqStepEnabled",
};
const position = computed<Step>(() => {
  if (bindOnly.value)
    return a.value.phase === "needs_confirmation" ? "scopes" : "bind";
  switch (a.value.phase) {
    case "enabled":
      return "enabled";
    case "installing":
    case "needs_confirmation":
      return "install";
    case "failed":
      return restart.value ? "pay" : "install";
    default:
      // awaiting_payment 与 expired：有付款信号就停在“同步授权”。
      return paidSignal.value ? "sync" : "pay";
  }
});
const current = computed(() => {
  const index = steps.value.indexOf(position.value);
  return (index < 0 ? 0 : index) + 1;
});
const status = computed(() => {
  switch (a.value.phase) {
    case "enabled":
      return "finish";
    case "failed":
    case "expired":
      return "error";
    case "needs_confirmation":
      return "wait";
    default:
      return "process";
  }
});
</script>

<template>
  <div class="acquisition-progress" aria-live="polite">
    <p class="acquisition-title">
      <strong>{{ a.pluginId }}</strong> · v{{ a.version }} ·
      {{ kindText(a.kind) }}
    </p>
    <p
      v-if="a.bindingState === 'bound' && a.accountName"
      class="acquisition-account"
    >
      {{ $t("plugin.acqAccount", { name: a.accountName }) }}
    </p>
    <NSteps
      vertical
      size="small"
      :current="current"
      :status="status"
      class="my-12px"
    >
      <NStep v-for="step in steps" :key="step" :title="$t(titles[step])" />
    </NSteps>

    <template v-if="a.phase === 'awaiting_payment' && !paidSignal">
      <p>
        {{
          bindOnly ? $t("plugin.acqBindWaitingHint") : $t("plugin.acqWaitingHint")
        }}
      </p>
      <NAlert v-if="popupBlocked" type="warning" class="my-8px">{{
        $t("plugin.acqPopupBlocked")
      }}</NAlert>
      <NButton
        v-if="canReopen"
        size="small"
        :disabled="busy"
        @click="emit('reopen')"
        >{{ $t("plugin.acqOpenCheckout") }}</NButton
      >
    </template>
    <NAlert
      v-if="running && a.reason === 'market_unavailable'"
      type="info"
      class="my-8px"
      >{{ reasonText(a.reason) }}</NAlert
    >
    <NAlert v-if="slow" type="info" role="status" class="my-8px">{{
      $t("plugin.acqSlow")
    }}</NAlert>

    <NAlert
      v-if="a.phase === 'needs_confirmation'"
      type="warning"
      role="alert"
      class="my-8px"
    >
      <p>{{ reasonText(a.reason) }}</p>
      <template v-if="unconfirmed">
        <p>{{ $t("plugin.acqRequiredScopes") }}:</p>
        <ul v-if="required.length" class="scope-list">
          <li v-for="item in scopeLines(required)" :key="item.code">
            <code>{{ item.code }}</code
            ><template v-if="item.text"> · {{ item.text }}</template>
          </li>
        </ul>
        <p v-else>{{ $t("plugin.acqNoScopes") }}</p>
        <ScopeWarnings :scopes="required" />
      </template>
      <p v-if="a.newerVersion && !unconfirmed">
        {{ $t("plugin.acqNewer", { version: a.newerVersion }) }}
      </p>
      <NButton
        type="primary"
        size="small"
        class="mt-8px"
        :disabled="busy"
        @click="emit('reconfirm')"
        >{{
          unconfirmed ? $t("plugin.acqConfirmScopes") : $t("plugin.acqReconfirm")
        }}</NButton
      >
    </NAlert>
    <NAlert
      v-if="a.phase === 'failed'"
      type="error"
      role="alert"
      class="my-8px"
    >
      <p>{{ reasonText(a.reason) || $t("plugin.acqFailed") }}</p>
      <NButton
        v-if="restart"
        type="primary"
        size="small"
        class="mt-8px"
        :disabled="busy"
        @click="emit('reconfirm')"
        >{{ $t("plugin.acqRestart") }}</NButton
      >
      <NButton
        v-else
        size="small"
        class="mt-8px"
        :loading="busy"
        :disabled="busy"
        @click="emit('retry')"
        >{{ $t("plugin.acqRetry") }}</NButton
      >
    </NAlert>
    <NAlert v-if="a.phase === 'expired'" type="info" class="my-8px">
      <p>{{ $t("plugin.acqExpiredHelp") }}</p>
      <NButton
        size="small"
        class="mt-8px"
        :disabled="busy"
        @click="emit('reconfirm')"
        >{{ $t("plugin.acqReconfirm") }}</NButton
      >
    </NAlert>
    <NAlert
      v-if="a.phase === 'enabled'"
      type="success"
      role="status"
      class="my-8px"
      >{{ $t("plugin.acqEnabledDone") }}</NAlert
    >
    <p v-if="orders.length" class="acquisition-orders">
      {{ $t("plugin.acqOrders") }}: {{ orders.join(", ") }}
    </p>
  </div>
</template>

<style scoped>
.acquisition-title {
  margin: 0 0 4px;
  overflow-wrap: anywhere;
}
.acquisition-account {
  margin: 0;
  font-size: 13px;
  opacity: 0.75;
}
.scope-list {
  margin: 4px 0;
  padding-left: 20px;
}
.acquisition-orders {
  margin: 8px 0 0;
  font-size: 12px;
  opacity: 0.6;
  overflow-wrap: anywhere;
}
</style>
