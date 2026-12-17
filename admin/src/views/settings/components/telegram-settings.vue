<script setup lang="ts">
import { computed, onDeactivated, onMounted, ref, watch } from "vue";
import {
  NAlert,
  NButton,
  NCard,
  NCheckbox,
  NCheckboxGroup,
  NCollapse,
  NCollapseItem,
  NForm,
  NFormItem,
  NInput,
  NSpace,
  NSpin,
  NSwitch,
} from "naive-ui";
import { fetchSettings, updateSettings } from "@/service/api";
import { checkAuth } from "@/directives";
import TelegramDelivery from "./telegram-delivery.vue";

const emit = defineEmits<{ dirty: [value: boolean]; busy: [value: boolean] }>();
interface Target {
  chat_id: string;
  topic: string;
  key: number;
}
const loading = ref(true);
const failed = ref(false);
const saving = ref(false);
const enabled = ref(false);
const orderEnabled = ref(false);
const registerEnabled = ref(false);
const rechargeEnabled = ref(false);
const supplyRechargeEnabled = ref(false);
const rechargeReviewEnabled = ref(false);
const lowStockEnabled = ref(false);
const ticketEnabled = ref(false);
const ticketEvents = ref<string[]>(["ticket.created", "ticket.replied", "ticket.urgent"]);
const ticketEventOptions = [
 {value:"ticket.created",label:"新工单"},
 {value:"ticket.replied",label:"客户追加回复"},
 {value:"ticket.urgent",label:"工单加急"},
];
// Keep the password field out of the DOM until the operator chooses to edit.
const tokenDraft = ref<string | null>(null);
const token = computed(() => tokenDraft.value?.trim() ?? "");
onDeactivated(() => { tokenDraft.value = null; });
const savedToken = ref(false);
const events = ref<string[]>(["order.paid"]);
const targets = ref<Target[]>([]);
const baseline = ref("");
let rowKey = 0;
const eventOptions = [
  { value: "order.created", label: "新订单" },
  { value: "order.paid", label: "付款成功" },
  { value: "order.delivered", label: "发货完成" },
  { value: "order.refunded", label: "退款成功" },
];
const state = () =>
  JSON.stringify({
    enabled: enabled.value,
    orderEnabled: orderEnabled.value,
    registerEnabled: registerEnabled.value,
    rechargeEnabled: rechargeEnabled.value,
    supplyRechargeEnabled: supplyRechargeEnabled.value,
    rechargeReviewEnabled: rechargeReviewEnabled.value,
    lowStockEnabled: lowStockEnabled.value,
    ticketEnabled: ticketEnabled.value,
    ticketEvents: ticketEvents.value,
    token: token.value,
    events: events.value,
    targets: targets.value.map((t) => ({ chat_id: t.chat_id, topic: t.topic })),
  });
const dirty = computed(() => !!baseline.value && state() !== baseline.value);
watch(dirty, (value) => emit("dirty", value));
watch(saving, (value) => emit("busy", value));
const writable = computed(() => checkAuth("settings:update"));
const chatError = (t: Target) => {
  const v = t.chat_id.trim();
  if (!/^(-?\d+|@[A-Za-z0-9_]{5,})$/.test(v) || v.length > 64)
    return "填写 Chat ID（可为负数）或 @用户名";
  if (!v.startsWith("@")) {
    try {
      const n = BigInt(v);
      if (n === 0n || n < -9223372036854775808n || n > 9223372036854775807n)
        return "Chat ID 超出有效范围";
    } catch {
      return "Chat ID 无效";
    }
  }
  return "";
};
const topicError = (t: Target) =>
  t.topic.trim() &&
  (!/^\d+$/.test(t.topic.trim()) ||
    Number(t.topic) < 1 ||
    Number(t.topic) > 2147483647)
    ? "Topic ID 须为 1–2147483647 的整数，未使用话题请留空"
    : "";
function destination(t: Target) {
  const raw = t.chat_id.trim();
  return {
    chat_id: raw.startsWith("@") ? raw.toLowerCase() : BigInt(raw).toString(),
    topic_id: t.topic.trim() ? Number(t.topic) : 0,
  };
}
const duplicate = computed(() => {
  const keys = targets.value
    .filter((t) => !chatError(t) && !topicError(t))
    .map((t) => JSON.stringify(destination(t)));
  return new Set(keys).size !== keys.length;
});
const tokenError = computed(() =>
  token.value && !/^\d+:[A-Za-z0-9_-]{20,}$/.test(token.value)
    ? "Token 格式不正确，请从 @BotFather 复制完整 Token"
    : "",
);
const validation = computed(() => {
  if (enabled.value && (registerEnabled.value || rechargeEnabled.value || supplyRechargeEnabled.value || rechargeReviewEnabled.value) && (!targets.value.length || (!savedToken.value && !token.value)))
    return "启用注册、充值或复核通知需要 Token 和至少一个接收位置";
  if (enabled.value && lowStockEnabled.value && (!targets.value.length || (!savedToken.value && !token.value)))
    return "启用低库存通知需要 Token 和至少一个接收位置";
  if (enabled.value && ticketEnabled.value && (!targets.value.length || (!savedToken.value && !token.value) || !ticketEvents.value.length))
    return "启用工单通知需要 Token、至少一个接收位置和一个工单事件";
  if (tokenError.value) return tokenError.value;
  if (targets.value.some((t) => chatError(t) || topicError(t)))
    return "请修正接收位置中标出的错误";
  if (duplicate.value)
    return "接收位置重复：同一 Chat ID 和 Topic ID 只需填写一次";
  if (
    enabled.value &&
    orderEnabled.value &&
    (!targets.value.length ||
      (!savedToken.value && !token.value) ||
      !events.value.length)
  )
    return "启用订单通知需要 Token、至少一个接收位置和一个通知事件";
  return "";
});
const savedTargets = ref<{ chat_id: string; topic_id: number }[]>([]);
async function load() {
  loading.value = true;
  failed.value = false;
  try {
    const { data, error } = await fetchSettings("notify");
    if (error || !data) {
      failed.value = true;
      return;
    }
    const values: Record<string, any> = {};
    for (const item of (data as any).items || [])
      values[item.key] = JSON.parse(item.value_json);
    enabled.value = values.telegram_enabled === true;
    orderEnabled.value = values.telegram_order_enabled === true;
    registerEnabled.value = values.telegram_register_enabled === true;
    rechargeEnabled.value = values.telegram_recharge_enabled === true;
    supplyRechargeEnabled.value = values.telegram_supply_recharge_enabled === true;
    rechargeReviewEnabled.value = values.telegram_recharge_review_enabled === true;
    lowStockEnabled.value = values.telegram_low_stock_enabled === true;
    ticketEnabled.value = values.telegram_ticket_enabled === true;
    ticketEvents.value = values.telegram_ticket_events || ["ticket.created", "ticket.replied", "ticket.urgent"];
    savedToken.value = values.telegram_bot_token === "****";
    tokenDraft.value = null;
    events.value = values.telegram_events || ["order.paid"];
    const list = Array.isArray(values.telegram_targets)
      ? values.telegram_targets
      : [
          ...new Set<string>(
            (values.telegram_chat_ids || "")
              .split(",")
              .map((s: string) => s.trim())
              .filter(Boolean),
          ),
        ].map((chat_id) => ({ chat_id, topic_id: 0 }));
    targets.value = list.map((t: any) => ({
      chat_id: String(t.chat_id),
      topic: t.topic_id ? String(t.topic_id) : "",
      key: ++rowKey,
    }));
    savedTargets.value = targets.value
      .filter((t) => !chatError(t) && !topicError(t))
      .map(destination);
    if (!targets.value.length)
      targets.value.push({ chat_id: "", topic: "", key: ++rowKey });
    baseline.value = state();
  } catch {
    failed.value = true;
  } finally {
    loading.value = false;
  }
}
async function save() {
  if (validation.value || !dirty.value || saving.value) return;
  saving.value = true;
  try {
    const values: Record<string, unknown> = {
      telegram_enabled: enabled.value,
      telegram_order_enabled: orderEnabled.value,
      telegram_register_enabled: registerEnabled.value,
      telegram_recharge_enabled: rechargeEnabled.value,
      telegram_supply_recharge_enabled: supplyRechargeEnabled.value,
      telegram_recharge_review_enabled: rechargeReviewEnabled.value,
      telegram_low_stock_enabled: lowStockEnabled.value,
      telegram_ticket_enabled: ticketEnabled.value,
      telegram_ticket_events: ticketEvents.value,
      telegram_events: events.value,
      telegram_targets: targets.value.map(destination),
    };
    if (token.value) values.telegram_bot_token = token.value;
    const { error } = await updateSettings(
      Object.entries(values).map(([key, value]) => ({
        group: "notify",
        key,
        value_json: JSON.stringify(value),
      })),
    );
    if (!error) {
      if (token.value) savedToken.value = true;
      tokenDraft.value = null;
      savedTargets.value = targets.value.map(destination);
      baseline.value = state();
      window.$message?.success("TG通知设置已保存");
    }
  } finally {
    saving.value = false;
  }
}
onMounted(load);
</script>

<template>
  <NCard title="Telegram 通知" class="mt-24px" size="small">
    <NSpin v-if="loading" />
    <NAlert v-else-if="failed" type="error" title="读取 TG 配置失败">
      已有配置未被修改。<NButton class="ml-12px" @click="load"
        >重新加载</NButton
      >
    </NAlert>
    <template v-else>
      <p class="mb-16px">
        可将主站通知发送到个人、管理群、话题或频道。充值到账提醒需单独开启，主站订单通知不包含充值。
      </p>
      <NForm
        label-placement="top"
        :disabled="!writable || saving"
        class="tg-form"
      >
        <div class="tg-switches">
          <NFormItem label="Telegram 通知通道"
            ><NSwitch v-model:value="enabled" aria-label="Telegram 通知通道"
          /></NFormItem>
          <NFormItem label="主站订单通知"
            ><NSwitch
              v-model:value="orderEnabled"
              aria-label="主站订单通知"
            /><span class="ml-8px"
              >各类通知使用独立开关</span
            ></NFormItem
          >
          <NFormItem label="新会员注册通知">
            <NSwitch v-model:value="registerEnabled" aria-label="新会员注册通知" />
          </NFormItem>
          <NFormItem label="会员充值到账通知">
            <NSwitch v-model:value="rechargeEnabled" aria-label="会员充值到账通知" />
          </NFormItem>
          <NFormItem label="供货账户充值到账通知">
            <NSwitch v-model:value="supplyRechargeEnabled" aria-label="供货账户充值到账通知" />
          </NFormItem>
          <NFormItem label="充值异常复核通知">
            <NSwitch v-model:value="rechargeReviewEnabled" aria-label="充值异常复核通知" />
          </NFormItem>
          <NFormItem label="主站工单通知">
            <NSwitch v-model:value="ticketEnabled" aria-label="主站工单通知" />
          </NFormItem>
          <NFormItem label="主站低库存通知">
            <NSwitch v-model:value="lowStockEnabled" aria-label="主站低库存通知" />
          </NFormItem>
        </div>
        <NAlert v-if="rechargeEnabled || supplyRechargeEnabled || rechargeReviewEnabled" type="info" :show-icon="false" class="mb-16px">
          主站付款确认且入账流水核对一致后才推送到账消息。异常提醒请在支付流水中选择「只看到账待核对」复核。关闭通知不影响复核记录。请仅使用受信任的接收位置。
        </NAlert>
        <NAlert v-if="lowStockEnabled" type="info" :show-icon="false" class="mb-16px">
          请在「系统设置 → 货源」开启库存预警并设置“库存低于此数量时提醒”。首次跌破阈值合并通知，持续低库存不重复发送，降至零可追加一次。恢复后再次跌破受 30 分钟冷却限制；查询失败不会当作缺货。
        </NAlert>
        <NFormItem v-if="ticketEnabled" label="工单通知事件">
          <NCheckboxGroup v-model:value="ticketEvents" aria-label="工单通知事件">
            <NSpace><NCheckbox v-for="event in ticketEventOptions" :key="event.value" :value="event.value" :label="event.label" /></NSpace>
          </NCheckboxGroup>
        </NFormItem>
        <NAlert v-if="ticketEnabled" type="info" :show-icon="false" class="mb-16px">
          工单提醒使用下方相同的 Bot 和接收位置。客户每次追问分别提醒；客服回复和内部备注不推送，消息正文及附件请登录后台查看。
        </NAlert>
        <NFormItem
          label="Bot Token"
          :validation-status="tokenError ? 'error' : undefined"
          :feedback="tokenError || undefined"
        >
          <NSpace v-if="tokenDraft === null" align="center">
            <span>{{ savedToken ? "已配置" : "未配置" }}</span>
            <NButton
              v-if="writable"
              size="small"
              :disabled="saving"
              @click="tokenDraft = ''"
            >{{ savedToken ? "更换 Bot Token" : "填写 Bot Token" }}</NButton>
          </NSpace>
          <div v-else class="tg-token-editor">
            <NInput
              v-model:value="tokenDraft"
              type="password"
              show-password-on="click"
              autofocus
              :input-props="{
                name: 'telegram_bot_token',
                autocomplete: 'new-password',
                'aria-label': 'Bot Token',
                spellcheck: false,
                autocapitalize: 'off',
              }"
              placeholder="粘贴从 @BotFather 获取的 Bot Token"
            />
            <NButton :disabled="saving" @click="tokenDraft = null">取消</NButton>
          </div>
        </NFormItem>
        <NFormItem label="通知事件"
          ><NCheckboxGroup v-model:value="events"
            ><NSpace
              ><NCheckbox
                v-for="event in eventOptions"
                :key="event.value"
                :value="event.value"
                :label="event.label" /></NSpace></NCheckboxGroup
        ></NFormItem>
        <div class="mb-12px font-600">接收位置（最多 20 个）</div>
        <p class="mb-12px">
          发送到频道时，Chat ID 填频道数字 ID 或 @频道用户名，Topic ID 留空。请确保 Bot 有发帖权限。指定群话题时才填写 Topic ID，发送失败不会改投群主聊天。
        </p>
        <div
          v-for="(target, index) in targets"
          :key="target.key"
          class="tg-target"
        >
          <NFormItem
            :label="`接收位置 ${index + 1} · Chat ID`"
            :validation-status="
              dirty && chatError(target) ? 'error' : undefined
            "
            :feedback="dirty ? chatError(target) : ''"
          >
            <NInput
              v-model:value="target.chat_id"
              placeholder="例如 -1001234567890"
              :aria-label="`Chat ID ${index + 1}`"
            />
          </NFormItem>
          <NFormItem
            label="Topic ID（选填）"
            :validation-status="topicError(target) ? 'error' : undefined"
            :feedback="topicError(target)"
          >
            <NInput
              v-model:value="target.topic"
              placeholder="不使用话题请留空"
              :aria-label="`Topic ID ${index + 1}`"
            />
          </NFormItem>
          <NButton
            :disabled="!writable || saving"
            @click="targets.splice(index, 1)"
            >删除位置 {{ index + 1 }}</NButton
          >
        </div>
        <NButton
          :disabled="!writable || saving || targets.length >= 20"
          @click="targets.push({ chat_id: '', topic: '', key: ++rowKey })"
          >添加接收位置</NButton
        >
      </NForm>
      <NCollapse class="mt-16px"
        ><NCollapseItem title="如何填写 Chat ID 和 Topic ID？" name="help">
          <p>
            先将机器人加入接收群，并允许发送消息；个人接收需先向机器人发送
            /start。使用话题需在群里开启话题功能。
          </p>
          <p>
            Chat ID 是群或接收人的编号，Topic ID
            是该群内话题的编号，不是群编号，也不是话题中任意一条消息的编号。可从现有机器人配置或消息更新中的
            chat.id、message_thread_id 获取。
          </p>
          <p>
            也可复制话题内消息的链接：例如 t.me/your_group/123/456，其中
            @your_group 是接收群、123 是 Topic ID、456 是消息编号；若链接含
            thread=123，则话题编号为
            123。只有一个末尾数字的普通消息链接不能直接当成话题编号。
          </p>
          <p>先保存，再在下面按接收位置测试，确认消息进入正确话题。</p>
        </NCollapseItem></NCollapse
      >
      <NAlert v-if="dirty && validation" class="mt-16px" type="warning">{{
        validation
      }}</NAlert>
      <NSpace class="mt-16px" align="center">
        <NButton
          v-if="writable"
          type="primary"
          :loading="saving"
          :disabled="!dirty || !!validation"
          @click="save"
          >保存 TG 配置</NButton
        >
        <span v-if="dirty">TG 配置有未保存修改</span>
      </NSpace>
      <TelegramDelivery
        :unsaved="dirty || saving"
        :targets="savedTargets"
        :enabled="enabled && (orderEnabled || lowStockEnabled || ticketEnabled || registerEnabled || rechargeEnabled || supplyRechargeEnabled || rechargeReviewEnabled) && savedToken"
      />
    </template>
  </NCard>
</template>

<style scoped>
.tg-form {
  max-width: 960px;
}
.tg-token-editor {
  display: flex;
  width: 100%;
  gap: 8px;
}
.tg-switches {
  display: flex;
  flex-wrap: wrap;
  gap: 0 24px;
}
.tg-target {
  display: grid;
  grid-template-columns: minmax(0, 1.4fr) minmax(0, 1fr) auto;
  gap: 12px;
  align-items: start;
  margin: 12px 0;
}
.tg-target > :last-child {
  margin-top: 30px;
}
@media (max-width: 640px) {
  .tg-target {
    grid-template-columns: minmax(0, 1fr);
    padding-bottom: 16px;
    border-bottom: 1px solid var(--n-border-color);
  }
  .tg-target > :last-child {
    margin-top: 0;
    justify-self: start;
  }
}
</style>
