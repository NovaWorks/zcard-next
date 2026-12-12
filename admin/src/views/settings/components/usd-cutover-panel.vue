<script setup lang="ts">
import { computed, onMounted, reactive, ref } from "vue";
import { NAlert, NButton, NFormItem, NInput, NPopconfirm } from "naive-ui";
import { request } from "@/service/request";
import { RouterLink } from "vue-router";
import { checkAuth } from "@/directives";
import { newRequestId } from "../../../../../packages/request-id";

interface Balance {
  id: string;
  kind: "wallet" | "dedicated";
  cny_units: string;
  usd_units: string;
}
interface Plan {
  applied: boolean;
  products: number;
  blockers: string[];
  connections: { id: string; name: string }[];
  balances: Balance[];
  can_migrate_balances: boolean;
  commission_counts?: Record<string, number>;
}

const props = defineProps<{ rate: string }>();
const emit = defineEmits<{ applied: [] }>();
const source = ref("");
const rates = reactive<Record<string, string>>({});
const plan = ref<Plan>();
const checked = ref("");
const busy = ref(false);
const batches = new Map<string, string>();

const inputs = computed(() => ({
  usd_per_cny: props.rate,
  rate_source: source.value.trim(),
  connection_rates: Object.fromEntries(Object.entries(rates).map(([id, rate]) => [id, rate.trim()])),
}));
const fingerprint = computed(() => JSON.stringify(inputs.value));
const currentPlan = computed(() => checked.value === fingerprint.value);
const approved = computed(() => currentPlan.value && !!inputs.value.rate_source);

function amount(units: string) {
  const digits = units.padStart(6, "0");
  return digits.slice(0, -5) + "." + digits.slice(-5).replace(/(\d{2})0+$/, "$1");
}

async function refreshPlan() {
  const snapshot = fingerprint.value;
  const { data, error } = await request<Plan>({
    url: "/api/v1/admin/currencies/usd-cutover", method: "post",
    data: { ...inputs.value, rate_source: inputs.value.rate_source || "后台预检", preview: true },
  });
  if (error || !data) {
    checked.value = "";
    return;
  }
  plan.value = data;
  checked.value = snapshot;
  if (data.applied) emit("applied");
}

async function preview() {
  busy.value = true;
  try {
    await refreshPlan();
  } finally {
    busy.value = false;
  }
}

async function migrate(row: Balance) {
  if (!approved.value || !plan.value?.can_migrate_balances || busy.value) return;
  const body = {
    usd_per_cny: inputs.value.usd_per_cny, rate_source: inputs.value.rate_source, cny_units: row.cny_units,
  };
  const key = JSON.stringify([row.kind, row.id, body]);
  const batch = batches.get(key) || newRequestId();
  batches.set(key, batch);
  const url = row.kind === "wallet"
    ? "/api/v1/admin/currencies/usd-wallet-migration"
    : `/api/v1/admin/supplier/accounts/${encodeURIComponent(row.id)}/dedicated/usd-migration`;
  busy.value = true;
  try {
    const payload = { ...body, batch, ...(row.kind === "wallet" ? { user_id: row.id } : {}) };
    const preflight = await request({ url, method: "post", data: { ...payload, preview: true } });
    if (preflight.error) return;
    const result = await request({ url, method: "post", data: { ...payload, preview: false } });
    if (!result.error) window.$message?.success("余额已按确认汇率迁移");
    await refreshPlan();
  } finally {
    busy.value = false;
  }
}

async function apply() {
  if (!approved.value || !plan.value || plan.value.blockers.length || busy.value) return;
  busy.value = true;
  try {
    const { data, error } = await request<Plan>({
      url: "/api/v1/admin/currencies/usd-cutover", method: "post", data: { ...inputs.value, preview: false },
    });
    if (!error && data?.applied) emit("applied");
    else await refreshPlan();
  } finally {
    busy.value = false;
  }
}

onMounted(preview);
</script>

<template>
  <div class="max-h-[58vh] space-y-12px overflow-y-auto pr-4px">
    <p>切换后，新交易按 USD 计价和结算。旧订单、支付和退款保留原币。请在备份数据库并暂停新交易后执行余额迁移和切换。</p>
    <p>已保存汇率：1 CNY = <strong>{{ rate }}</strong> USD。修改汇率请先编辑 USD 货币记录。</p>
    <NFormItem label="已核对的汇率来源">
      <NInput v-model:value="source" :maxlength="120" :disabled="busy" placeholder="例如 Frankfurter 及报价日期" />
    </NFormItem>
    <div v-if="plan?.connections.length">
      <p>逐条确认 1 单位上游原币可兑换多少 USD。上游本身按 USD 计价时填 1。</p>
      <NFormItem v-for="connection in plan.connections" :key="connection.id" :label="`${connection.name}（#${connection.id}）`">
        <NInput v-model:value="rates[connection.id]" :disabled="busy" placeholder="上游原币兑 USD 汇率" />
      </NFormItem>
    </div>
    <NButton :loading="busy" @click="preview">重新预检</NButton>
    <NAlert v-if="!plan && !busy" type="error">无法读取 USD 迁移预检，请核对版本、已启用的 USD 货币和汇率。</NAlert>
    <NAlert v-else-if="plan && !currentPlan" type="info">参数有变化，请重新预检。</NAlert>
    <template v-else-if="plan && currentPlan">
      <NAlert v-if="plan.blockers.length" type="warning" title="切换前需要处理">
        <ul class="list-disc pl-20px"><li v-for="reason in plan.blockers" :key="reason">{{ reason }}</li></ul>
      </NAlert>
      <NAlert v-else type="success">预检通过，切换时将换算 {{ plan.products }} 个商品的定价。</NAlert>
      <NAlert v-if="plan.commission_counts" type="info" title="历史 CNY 佣金">
        <p>待确认 {{ plan.commission_counts.pending_confirm || 0 }} 笔 · 可提现 {{ plan.commission_counts.available || 0 }} 笔 · 已提现 {{ plan.commission_counts.withdrawn || 0 }} 笔 · 已撤销 {{ plan.commission_counts.reversed || 0 }} 笔。</p>
        <p>待确认佣金到期后入账。由会员在商城推广中心申请提现，管理员在「钱包管理 → 提现审核」按 CNY 处理。已结清记录保留原币。经核对需要撤回的测试佣金，可在佣金流水中冲正。</p>
        <RouterLink v-if="checkAuth('wallet:read') && checkAuth('dashboard:read')" class="text-primary" target="_blank" :to="{ name: 'wallet', query: { tab: 'commission' } }">查看佣金流水</RouterLink>
      </NAlert>
      <div v-if="plan.balances.length" class="space-y-8px">
        <p>当前待迁余额。每次最多显示 30 个会员钱包及 30 个专属账户。</p>
        <div v-for="row in plan.balances" :key="`${row.kind}:${row.id}`" class="flex flex-wrap items-center justify-between gap-8px">
          <span>{{ row.kind === 'wallet' ? '会员' : '专属账户' }} #{{ row.id }} · {{ amount(row.cny_units) }} CNY → {{ amount(row.usd_units) }} USD</span>
          <NPopconfirm @positive-click="migrate(row)">
            <template #trigger>
              <NButton size="small" :disabled="busy || !approved || !plan.can_migrate_balances">迁移余额</NButton>
            </template>
            确认按显示的金额迁移该账户的全部可用 CNY 余额？
          </NPopconfirm>
        </div>
      </div>
      <NPopconfirm @positive-click="apply">
        <template #trigger>
          <NButton type="primary" :disabled="busy || !approved || !!plan.blockers.length">确认启用 USD</NButton>
        </template>
        请确认已备份数据并暂停新交易。切换后新交易将按 USD 结算。
      </NPopconfirm>
    </template>
  </div>
</template>
