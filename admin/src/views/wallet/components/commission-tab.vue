<script setup lang="ts">
import { onMounted, ref } from "vue";
import { NAlert, NButton, NDataTable, NSelect } from "naive-ui";
import type { DataTableColumns } from "naive-ui";
import TablePager from "@/components/common/table-pager.vue";
import { request } from "@/service/request";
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
</template>
