<script setup lang="ts">
import { refundStatusText } from "@/utils/business-status";
// 支付单流水（payment:read_detail）+ 补单（payment:capture 超管专属）+ 退款单列表。
import { useRoute, useRouter } from "vue-router";
import { onMounted, ref, h, watch } from "vue";
import { NButton, NDataTable, NInput, NPopconfirm, NTag } from "naive-ui";
import type { DataTableColumns } from "naive-ui";
import { fetchPayments, capturePayment, closeUnpaidPayment, fetchRefunds } from "@/service/api";
import { checkAuth } from "@/directives";
import { formatExactMoney, formatMoney } from "@/utils/money";
import FilterTabs from "@/components/common/filter-tabs.vue";

defineOptions({ name: "PaymentsTab" });
const route = useRoute();
const router = useRouter();
const reviewOnly = ref(route.query.review_only === "1");
watch(() => route.query.review_only, value => {
  reviewOnly.value = value === "1";
  statusFilter.value = "";
  orderNo.value = "";
  load();
});
function toggleReviewFilter() {
  router.replace({ query: { ...route.query, review_only: reviewOnly.value ? undefined : "1" } });
}

const loading = ref(false);
const payments = ref<any[]>([]);
const nextCursor = ref(0);
const statusFilter = ref<string>("");
const orderNo = ref("");
const capturingId = ref<number | null>(null);
const closingId = ref<number | null>(null);

// 快捷筛选卡片（与 statusTag 同色系）
const statusTabs = [
  { label: "全部", value: "", type: "default" as const },
  { label: "待支付", value: "pending", type: "warning" as const },
  { label: "成功", value: "success", type: "success" as const },
  { label: "失败", value: "failed", type: "error" as const },
  { label: "已过期", value: "expired", type: "default" as const },
];

function statusTag(s: string) {
  const type = s === "success" ? "success" : s === "pending" ? "warning" : s === "failed" ? "error" : "default";
  const text = s === "success" ? "成功" : s === "pending" ? "待支付" : s === "failed" ? "失败" : s === "expired" ? "已过期" : s;
  return h(NTag, { type, size: "small" }, { default: () => text });
}

const columns: DataTableColumns<any> = [
  { title: "ID", key: "id", width: 70 },
  { title: "订单号", key: "order_no", width: 200, ellipsis: { tooltip: true } },
  { title: "渠道", key: "channel", width: 90 },
  { title: "到账核对", key: "review_reason", width: 240, render: (row) => row.review_reason
    ? h("div", { class: "flex flex-col items-start gap-4px" }, [
        h(NTag, { type: "warning", size: "small" }, { default: () => "待复核" }),
        row.review_reason,
      ])
    : "-" },
  {
    title: "商户单号", key: "gateway_order_ref", width: 200,
    render: row => row.gateway_order_ref ? h("div", [
      h("code", { style: "overflow-wrap:anywhere;user-select:all" }, row.gateway_order_ref),
      Number(row.mpay_cny_cents) > 0 && h("div", { class: "text-12px" }, [
        "MPAY 应收 " + formatMoney(row.mpay_cny_cents, "CNY"),
        row.mpay_rate && h("div", `1 ${row.currency} = ${row.mpay_rate} CNY`),
      ]),
    ]) : "—",
  },
  { title: "渠道单号", key: "channel_order_no", width: 180, ellipsis: { tooltip: true } },
  {
    title: "应收（含手续费）",
    key: "amount_cents",
    width: 100,
    render: (row) => formatMoney(row.amount_cents, row.currency),
  },
  { title: "用户手续费", key: "fee_cents", width: 110, render: (row) => formatMoney(row.fee_cents || 0, row.currency) },
  { title: "确认金额", key: "charged_cents", width: 110, render: (row) => row.status === "success" ? formatMoney(row.charged_cents || 0, row.currency) : "—" },
  {
    title: "状态",
    key: "status",
    width: 86,
    render: (row) => statusTag(row.status),
  },
  {
    title: "支付时间",
    key: "paid_at",
    width: 160,
    render: (row) => (row.paid_at ? new Date(row.paid_at * 1000).toLocaleString() : "-"),
  },
  {
    title: "创建时间",
    key: "created_at",
    width: 160,
    render: (row) => (row.created_at ? new Date(row.created_at * 1000).toLocaleString() : "-"),
  },
  {
    title: "操作",
    key: "actions",
    width: 150,
    render(row) {
      if (row.status !== "pending" || !checkAuth("payment:capture")) return null;
      if (row.capture_supported) {
        return h(NPopconfirm, { onPositiveClick: () => handleCapture(row) }, {
          trigger: () => h(NButton, { size: "small", type: "primary", loading: capturingId.value === row.id, secondary: true }, { default: () => "补单" }),
          default: () => row.driver_snapshot === "mpay" ? "请先核实收款，确认没有暂缓通知或退款争议。查单确认已付款后将发货或入账，继续吗？" : "主动向渠道查单并按网关结果处理，确定？",
        });
      }
      if (row.can_close_unpaid) {
        return h(NPopconfirm, { onPositiveClick: () => handleCloseUnpaid(row.id), positiveText: "确认关闭" }, {
          trigger: () => h(NButton, { size: "small", loading: closingId.value === row.id, disabled: closingId.value !== null }, { default: () => "未到账，关闭" }),
          default: () => "请先在 UPAY PRO 按商户单号核实未到账。关闭后保留流水，如收到迟到付款会重新进入待核对。",
        });
      }
      return row.review_reason ? "请到网关核对" : null;
    },
  },
];

async function load(reset = true) {
  loading.value = true;
  try {
    const { data, error } = await fetchPayments({
      status: statusFilter.value || undefined,
      review_only: reviewOnly.value,
      order_no: orderNo.value.trim() || undefined,
      cursor: reset ? undefined : nextCursor.value || undefined,
      limit: 20,
    });
    if (!error && data) {
      const list = (data as any).payments || [];
      payments.value = reset ? list : [...payments.value, ...list];
      nextCursor.value = (data as any).next_cursor || 0;
    }
  } finally {
    loading.value = false;
  }
}

async function handleCapture(row: any) {
  if (capturingId.value !== null) return;
  capturingId.value = row.id;
  try {
    const { error } = await capturePayment(row.id);
    if (!error) {
      window.$message?.success("补单已执行（结果以支付单状态为准）");
      await load();
    }
  } finally {
    capturingId.value = null;
  }
}

async function handleCloseUnpaid(id: number) {
  if (closingId.value !== null) return;
  closingId.value = id;
  try {
    const { error } = await closeUnpaidPayment(id);
    if (!error) {
      window.$message?.success("已关闭支付单，流水已保留");
      await load();
    }
  } finally {
    closingId.value = null;
  }
}

// ── 退款单列表 ──
const refunds = ref<any[]>([]);
const refundLoading = ref(false);
const refundColumns: DataTableColumns<any> = [
  { title: "ID", key: "id", width: 70 },
  { title: "订单号", key: "order_no", width: 200, ellipsis: { tooltip: true } },
  { title: "金额", key: "amount_cents", width: 100, render: (row) => formatExactMoney(row.amount, row.amount_cents, row.currency || "CNY") },
  {
    title: "渠道",
    key: "channel",
    width: 100,
    render: (row) =>
      h(NTag, { size: "small" }, { default: () => ({ wallet: "钱包", gateway: "网关", upstream: "上游" } as any)[row.channel] || row.channel }),
  },
  { title: "状态", key: "status", width: 100, render: (row) => h(NTag, { size: "small", type: row.status === "succeeded" ? "success" : row.status === "failed" ? "error" : row.status === "processing" ? "info" : "warning" }, { default: () => refundStatusText(row.status) }) },
  { title: "原因", key: "reason", minWidth: 140, ellipsis: true },
  {
    title: "创建时间",
    key: "created_at",
    width: 160,
    render: (row) => (row.created_at ? new Date(row.created_at * 1000).toLocaleString() : "-"),
  },
];

async function loadRefunds() {
  refundLoading.value = true;
  try {
    const { data, error } = await fetchRefunds();
    if (!error && data) refunds.value = (data as any).refunds || [];
  } finally {
    refundLoading.value = false;
  }
}

onMounted(() => {
  load();
  loadRefunds();
});
</script>

<template>
  <div class="flex flex-col gap-16px">
    <!-- 支付单 -->
    <div>
      <div class="mb-8px flex flex-wrap gap-8px items-center text-13px font-500">支付单流水
        <NButton size="small" :type="reviewOnly ? 'warning' : 'default'" @click="toggleReviewFilter">{{ reviewOnly ? '到账待核对 · 查看全部' : '只看到账待核对' }}</NButton>
      </div>
      <p v-if="reviewOnly" class="mb-8px text-13px">
        支付状态仅反映付款处理结果。请按支付单 ID 核对渠道实收、币种和入账流水。差额按渠道回报减应收计算，赠送金额单独核对。
      </p>
      <FilterTabs v-model:value="statusFilter" :options="statusTabs" size="small" class="mb-8px" @change="load()" />
      <div class="mb-8px flex items-center gap-8px">
        <NInput
          v-model:value="orderNo"
          size="small"
          placeholder="按订单号搜索"
          clearable
          class="w-220px"
          @keyup.enter="load()"
        />
        <NButton size="small" @click="load()">查询</NButton>
      </div>
      <NDataTable :columns="columns" :data="payments" :loading="loading" size="small"  :max-height="540" />
      <div v-if="nextCursor" class="mt-8px text-center">
        <NButton size="small" quaternary @click="load(false)">加载更多</NButton>
      </div>
    </div>

    <!-- 退款单 -->
    <div>
      <div class="mb-8px text-13px font-500">退款单</div>
      <NDataTable :columns="refundColumns" :data="refunds" :loading="refundLoading" size="small"  :max-height="540" />
    </div>
  </div>
</template>
