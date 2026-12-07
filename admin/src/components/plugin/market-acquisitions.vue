<script setup lang="ts">
// 获取意向的宿主：进行中列表、进度对话框、结账小窗信号与查询节奏。
// 查询节奏：对话框开着时每 5 秒；小窗关闭时立即核对一次（服务端越过同步节流，防止另一个窗口已付款却仍显示待付款）；
// 切回窗口时一次；收到小窗信号时调用重试（带订单号）。
// 小窗句柄与随机数只在内存里，刷新页面后靠意向列表恢复进度、靠查询发现付款。
import { computed, onMounted, onUnmounted, reactive, ref, watch } from "vue";
import { $t } from "@/locales";
import AcquisitionProgress from "@/components/plugin/acquisition-progress.vue";
import { phaseText } from "@/components/plugin/acquisition-text";
import {
  checkoutSession,
  checkoutSignal,
  openCheckoutWindow,
  type CheckoutSession,
} from "@/components/plugin/checkout";
import {
  checkAcquisitionAfterPopup,
  fetchAcquisition,
  fetchAcquisitions,
  retryAcquisition,
  type AcquisitionCreated,
  type PluginAcquisition,
} from "@/service/api/plugin";

const emit = defineEmits<{
  enabled: [pluginId: string];
  reconfirm: [acquisition: PluginAcquisition];
}>();

const POLL_EVERY = 5000;
const items = ref<PluginAcquisition[]>([]);
// 小窗句柄不能进响应式代理（跨源窗口的属性访问会抛错，比较也会失效）。
const sessions = new Map<string, CheckoutSession>();
const sessionInfo = reactive<
  Record<string, { signalAt?: number; blocked: boolean }>
>({});
const busy = reactive<Record<string, boolean>>({});
const openId = ref("");
const failure = ref("");

const active = computed(() =>
  items.value.filter((a) => a.phase !== "enabled" && a.phase !== "expired"),
);
const current = computed(() => items.value.find((a) => a.id === openId.value));
const running = (a?: PluginAcquisition) =>
  !!a && (a.phase === "awaiting_payment" || a.phase === "installing");

// fresh 为真表示本页刚发起的意向；从列表恢复的历史记录不触发“已启用”通知。
function apply(next: PluginAcquisition, fresh = false) {
  const index = items.value.findIndex((a) => a.id === next.id);
  if (index < 0) {
    items.value.unshift(next);
    if (fresh && next.phase === "enabled") emit("enabled", next.pluginId);
    return;
  }
  const prev = items.value[index];
  // 并发请求的旧响应不覆盖较新的进度。
  if (next.updatedAt < prev.updatedAt) return;
  items.value[index] = next;
  if (next.phase === "enabled" && prev.phase !== "enabled")
    emit("enabled", next.pluginId);
}

/**
 * 查进度（会推进一次）。mode：progress 普通查询；retry 走重试接口，可带订单号；
 * closed 是小窗关闭后的一次核对（不当作重试）。
 */
async function query(
  id: string,
  mode: "progress" | "retry" | "closed" = "progress",
  orderId?: string,
) {
  if (!id || (busy[id] && mode === "progress")) return;
  busy[id] = true;
  const r =
    mode === "retry"
      ? await retryAcquisition(id, orderId)
      : mode === "closed"
        ? await checkAcquisitionAfterPopup(id)
        : await fetchAcquisition(id);
  busy[id] = false;
  if (r.data) apply(r.data);
}

async function reload() {
  const r = await fetchAcquisitions();
  if (!r.data) {
    failure.value = $t("plugin.acqLoadFailed");
    return;
  }
  failure.value = "";
  for (const a of [...(r.data.items || [])].reverse()) apply(a);
}

/** 购买确认后接手：导航预先打开的空白小窗，或在不需要结账时关掉它。 */
function track(created: AcquisitionCreated, popup: Window | null) {
  const a = created.acquisition;
  const session = created.checkoutUrl
    ? checkoutSession(created.checkoutUrl, created.nonce, popup)
    : undefined;
  if (session) {
    sessions.set(a.id, session);
    sessionInfo[a.id] = { blocked: !popup || popup.closed };
    if (popup && !popup.closed) popup.location.replace(session.url);
  } else if (popup && !popup.closed) popup.close();
  apply(a, true);
  openId.value = a.id;
}

function reopen(id: string) {
  const session = sessions.get(id);
  if (!session) return;
  // 在点击回调里同步打开，保留 opener 以便小窗回传信号。
  const popup = openCheckoutWindow(session.url);
  session.popup = popup;
  session.closedSeen = false;
  sessionInfo[id] = { ...sessionInfo[id], blocked: !popup };
}

function onMessage(event: MessageEvent) {
  for (const [id, session] of sessions) {
    const orderId = checkoutSignal(event, session);
    if (orderId === null) continue;
    sessionInfo[id] = { ...sessionInfo[id], signalAt: Date.now() };
    // 信号只触发一次立即核对；订单号只用于展示，阶段仍以服务端为准。
    void query(id, "retry", orderId || undefined);
    return;
  }
}

function watchPopups() {
  for (const [id, session] of sessions) {
    if (!session.popup || session.closedSeen || !session.popup.closed) continue;
    session.closedSeen = true;
    void query(id, "closed");
  }
}

function onReturn() {
  if (document.visibilityState !== "visible") return;
  if (running(current.value)) void query(openId.value);
}

let pollTimer: ReturnType<typeof setInterval> | undefined;
let popupTimer: ReturnType<typeof setInterval> | undefined;
watch(openId, (id) => {
  clearInterval(pollTimer);
  pollTimer = undefined;
  if (!id) return;
  if (running(current.value)) void query(id);
  pollTimer = setInterval(() => {
    if (running(current.value)) void query(openId.value);
  }, POLL_EVERY);
});

onMounted(() => {
  window.addEventListener("message", onMessage);
  window.addEventListener("focus", onReturn);
  document.addEventListener("visibilitychange", onReturn);
  popupTimer = setInterval(watchPopups, 1000);
  void reload();
});
onUnmounted(() => {
  window.removeEventListener("message", onMessage);
  window.removeEventListener("focus", onReturn);
  document.removeEventListener("visibilitychange", onReturn);
  clearInterval(pollTimer);
  clearInterval(popupTimer);
});

defineExpose({ track, reload });
</script>

<template>
  <NCard
    v-if="active.length || failure"
    size="small"
    :title="$t('plugin.acqActiveList')"
    class="market-acquisitions"
  >
    <NAlert v-if="failure" type="error" role="alert">{{ failure }}</NAlert>
    <ul class="acquisition-list">
      <li v-for="a in active" :key="a.id">
        <span
          ><strong>{{ a.pluginId }}</strong> · v{{ a.version }} ·
          {{
            a.bindOnly && a.phase === "awaiting_payment"
              ? $t("plugin.acqStepBind")
              : phaseText(a.phase)
          }}</span
        >
        <NButton size="small" @click="openId = a.id">{{
          $t("plugin.acqView")
        }}</NButton>
      </li>
    </ul>
  </NCard>
  <NModal
    :show="!!current"
    preset="card"
    style="width: min(560px, 92vw)"
    :title="$t('plugin.acqProgressTitle')"
    @update:show="(value) => !value && (openId = '')"
  >
    <AcquisitionProgress
      v-if="current"
      :acquisition="current"
      :signal-at="sessionInfo[current.id]?.signalAt"
      :busy="!!busy[current.id]"
      :can-reopen="!!sessionInfo[current.id]"
      :popup-blocked="!!sessionInfo[current.id]?.blocked"
      @retry="query(current.id, 'retry')"
      @reopen="reopen(current.id)"
      @reconfirm="
        () => {
          const a = current;
          openId = '';
          if (a) emit('reconfirm', a);
        }
      "
    />
  </NModal>
</template>

<style scoped>
.market-acquisitions {
  margin-bottom: 16px;
}
.acquisition-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.acquisition-list li {
  display: flex;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  padding: 6px 0;
  overflow-wrap: anywhere;
}
</style>
