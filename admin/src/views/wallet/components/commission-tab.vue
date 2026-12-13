<script setup lang="ts">
import { h, onMounted, ref, shallowRef } from "vue";
import { NAlert, NButton, NDataTable, NFormItem, NInput, NModal, NSelect, NSpin } from "naive-ui";
import type { DataTableColumns } from "naive-ui";
import TablePager from "@/components/common/table-pager.vue";
import { request } from "@/service/request";
import { checkAuth } from "@/directives";
import { formatMoney } from "@/utils/money";

interface Commission {
  id: string;
  order_id: string;
  referrer_id: string;
  tier: number;
  amount: number;
  currency: string;
  status: string;
  created_at: number;
}

interface ReversalPlan {
  status: string;
  amount_cents: number;
  currency: string;
  order_id: string;
  referrer_id: string;
  debit_cents: number;
}

const statuses: Record<string, string> = {
  pending_confirm: "待确认",
  available: "可提现",
  withdrawn: "已提现",
  reversed: "已撤销",
};
const statusOptions = Object.entries(statuses).map(([value, label]) => ({ label, value }));
const status = ref<string | null>(null);
const rows = ref<Commission[]>([]);
const page = ref(1);
const pageSize = ref(20);
const total = ref(0);
const busy = ref(false);
const failed = ref(false);
const selected = shallowRef<Commission>();
const plan = ref<ReversalPlan>();
const reason = ref("");
const reversalError = ref("");
const checking = ref(false);
const reversing = ref(false);

const columns: DataTableColumns<Commission> = [
  { title: "佣金编号", key: "id" },
  { title: "订单编号", key: "order_id" },
  { title: "收佣会员编号", key: "referrer_id" },
  { title: "佣金", key: "amount", render: row => formatMoney(row.amount, row.currency) },
  { title: "原币", key: "currency" },
  {
    title: "状态",
    key: "status",
    render: row => row.status === "available" && row.amount < 0 ? "已抵扣" : statuses[row.status] || row.status,
  },
  { title: "生成时间", key: "created_at", render: row => new Date(row.created_at * 1000).toLocaleString() },
];
if (checkAuth("wallet:adjust")) {
  columns.push({
    title: "操作",
    key: "action",
    width: 112,
    render: row => row.amount > 0 && row.tier >= 1 && row.tier <= 3 && ["pending_confirm", "available"].includes(row.status)
      ? h(NButton, { size: "small", onClick: () => openReversal(row) }, { default: () => "冲正佣金" })
      : null,
  });
}

function reversalUrl(row: Commission) {
  return `/api/v1/admin/affiliate/commissions/${encodeURIComponent(row.id)}/reversal`;
}

async function openReversal(row: Commission) {
  selected.value = row;
  reason.value = "";
  plan.value = undefined;
  reversalError.value = "";
  checking.value = true;
  const { data, error } = await request<ReversalPlan>({ url: reversalUrl(row), silentError: true });
  if (selected.value !== row) return;
  checking.value = false;
  if (error || !data) {
    reversalError.value = (error?.response?.data as { message?: string } | undefined)?.message || "无法预览冲正，请重试";
    return;
  }
  plan.value = data;
}

async function confirmReversal() {
  const row = selected.value;
  const snapshot = plan.value;
  if (!row || !snapshot || !reason.value.trim() || reversing.value) return;
  reversing.value = true;
  try {
    const { data, error } = await request<ReversalPlan>({
      url: reversalUrl(row),
      method: "post",
      silentError: true,
      data: { reason: reason.value.trim(), status: snapshot.status, amount_cents: snapshot.amount_cents, currency: snapshot.currency },
    });
    if (error || !data) {
      plan.value = undefined;
      reversalError.value = (error?.response?.data as { message?: string } | undefined)?.message || "暂无法确认冲正结果，请刷新佣金流水核对";
      return;
    }
    selected.value = undefined;
    window.$message?.success("佣金已冲正，可返回货币设置重新预检");
    await load(1);
  } finally {
    reversing.value = false;
  }
}

async function load(nextPage = page.value, size = pageSize.value) {
  busy.value = true;
  failed.value = false;
  try {
    const { data, error } = await request<{ commissions?: Commission[]; total: number }>({
      url: "/api/v1/admin/affiliate/commissions",
      params: { status: status.value || undefined, page: nextPage, page_size: size },
    });
    failed.value = Boolean(error || !data);
    rows.value = data?.commissions ?? [];
    total.value = Number(data?.total ?? 0);
    page.value = nextPage;
    pageSize.value = size;
  } finally {
    busy.value = false;
  }
}

onMounted(() => load());
</script>

<template>
  <div class="mb-12px flex flex-wrap items-center gap-8px">
    <NSelect v-model:value="status" class="w-180px" clearable placeholder="全部状态" :options="statusOptions" :disabled="busy" @update:value="load(1)" />
    <NButton :loading="busy" @click="load()">刷新</NButton>
  </div>
  <NAlert v-if="failed" class="mb-12px" type="error">佣金流水加载失败，请刷新重试。</NAlert>
  <NDataTable :columns="columns" :data="rows" :loading="busy" :row-key="row => row.id" :scroll-x="760" size="small" />
  <TablePager v-if="!busy && !failed && total" :page="page" :page-size="pageSize" :total="total" @change="load" />
  <NModal
    :show="!!selected"
    preset="card"
    :title="`冲正佣金 #${selected?.id || ''}`"
    style="width: min(480px, calc(100vw - 28px))"
    :closable="!reversing"
    :close-on-esc="!reversing"
    :mask-closable="false"
    @update:show="show => { if (!show && !reversing) selected = undefined; }"
  >
    <NSpin v-if="checking" />
    <NAlert v-else-if="reversalError" type="error">{{ reversalError }}</NAlert>
    <div v-else-if="plan" class="space-y-12px">
      <p>订单 #{{ plan.order_id }} · 收佣会员 #{{ plan.referrer_id }} · {{ statuses[plan.status] }}</p>
      <p>冲正金额 <strong>{{ formatMoney(plan.amount_cents, plan.currency) }}（{{ plan.currency }}）</strong></p>
      <p v-if="plan.debit_cents > 0">确认后按原币扣回钱包已入账的佣金，并保留原佣金和冲正流水。</p>
      <p v-else>确认后取消待入账佣金，并保留原佣金记录。</p>
      <NFormItem label="冲正原因" :show-feedback="false">
        <NInput v-model:value="reason" type="textarea" :maxlength="160" show-count :disabled="reversing" placeholder="填写核对结果或测试订单说明" />
      </NFormItem>
    </div>
    <template #footer>
      <div class="flex justify-end gap-8px">
        <NButton :disabled="reversing" @click="selected = undefined">关闭</NButton>
        <NButton v-if="plan" type="warning" :loading="reversing" :disabled="!reason.trim()" @click="confirmReversal">确认冲正</NButton>
      </div>
    </template>
  </NModal>
</template>
