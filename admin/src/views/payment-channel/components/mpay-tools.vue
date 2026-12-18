<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from "vue";
import { NAlert, NButton, NCheckbox, NModal, NTag, useMessage } from "naive-ui";
import { request } from "@/service/request";

const props = defineProps<{ id: number; name: string }>();
const url = computed(() => `/api/v1/admin/payment/channels/${props.id}/mpay`);
const message = useMessage();
const busy = ref(false);
const visible = ref(false);
const auto = ref(false);
const page = ref(1);
const more = ref(false);
const labels: Record<string, string> = {
  matched: "已核对", unpaid: "未付款", unmatched: "非本渠道或无记录",
  review: "待复核", paid_pending: "网关已付，本地待付", status_conflict: "状态不符",
  method_mismatch: "方式不符", trade_mismatch: "流水号不符", amount_mismatch: "金额异常",
};
type Row = {
  payment_id: number; merchant_ref: string; trade_no: string; method: string;
  money: string; expected_money: string; paid: boolean; local_status: string; result: string;
};
const rows = ref<Row[]>([]);
const abnormal = (row: Row) => !["matched", "unpaid", "unmatched"].includes(row.result);
const count = computed(() => rows.value.filter(abnormal).length);

async function testConnection() {
  if (busy.value) return;
  busy.value = true;
  try {
    const { data, error } = await request<{ pid: string; active: boolean }>({ url: url.value + "/test", method: "post", data: {} });
    if (!error && data?.active) message.success(`MPAY 已连接，应用 ${data.pid} 已启用`);
  } finally {
    busy.value = false;
  }
}
async function load(target: number) {
  if (busy.value) return;
  busy.value = true;
  try {
    const { data, error } = await request<{ items: Row[]; has_more: boolean }>({
      url: url.value + "/reconcile", method: "post", data: { page: target },
    });
    if (error || !data) {
      auto.value = false;
      return;
    }
    page.value = target;
    more.value = !!data.has_more;
    rows.value = data.items || [];
    visible.value = true;
  } finally {
    busy.value = false;
  }
}
watch([visible, page], () => {
  if (!visible.value || page.value !== 1) auto.value = false;
});
let timer: ReturnType<typeof setInterval> | undefined;
watch(auto, enabled => {
  clearInterval(timer);
  if (enabled) timer = setInterval(() => {
    if (!document.hidden && visible.value && page.value === 1) load(1);
  }, 60000);
});
onUnmounted(() => clearInterval(timer));
</script>

<template>
  <div class="flex gap-8px">
    <NButton v-auth="'payment:write'" size="small" :disabled="busy" @click="testConnection">测试连接</NButton>
    <NButton v-auth="'payment:capture'" size="small" :disabled="busy" @click="load(1)">批量对账</NButton>
  </div>
  <NModal v-model:show="visible" preset="card" :title="`MPAY 对账 · ${name}`" style="width: min(960px, 96vw)"
    :mask-closable="!busy" :close-on-esc="!busy" :closable="!busy">
    <NAlert type="info">仅核对当前渠道，每页最多 20 笔。网关已付可能包含待审核或已退回款项。请先在 MPAY 确认，再到支付流水处理。此处不会入账或发货。</NAlert>
    <div class="flex flex-wrap items-center gap-8px my-12px">
      <NTag :type="count ? 'warning' : 'default'">本页待核对 {{ count }} 笔</NTag>
      <NCheckbox v-if="page === 1" v-model:checked="auto">每分钟刷新首页</NCheckbox>
      <NButton size="small" :loading="busy" @click="load(page)">刷新</NButton>
    </div>
    <div style="overflow: auto; max-height: 48vh">
      <table class="comparison">
        <thead><tr><th>核对结果</th><th>支付单 / 商户单号</th><th>方式 / 网关流水号</th><th>应收 / 网关金额（元）</th><th>本地 / 网关</th></tr></thead>
        <tbody>
          <tr v-for="(row, i) in rows" :key="i">
            <td><NTag size="small" :type="abnormal(row) ? 'warning' : row.result === 'matched' ? 'success' : 'default'">{{ labels[row.result] || row.result }}</NTag></td>
            <td v-if="row.result === 'unmatched'" colspan="4">已隐藏其他订单信息</td>
            <template v-else>
              <td>#{{ row.payment_id }}<br><code>{{ row.merchant_ref }}</code></td>
              <td>{{ row.method || '未选' }}<br><code>{{ row.trade_no || '—' }}</code></td>
              <td>{{ row.expected_money }} / {{ row.money }}</td>
              <td>{{ row.local_status === 'success' ? '成功' : row.local_status === 'pending' ? '待付' : '失败' }} / {{ row.paid ? '已付' : '未付' }}</td>
            </template>
          </tr>
        </tbody>
      </table>
      <div v-if="!rows.length" class="text-center py-16px">本页无记录</div>
    </div>
    <div class="flex items-center justify-end gap-8px mt-12px">
      <NButton size="small" :disabled="busy || page <= 1" @click="load(page - 1)">上一页</NButton>
      第 {{ page }} 页
      <NButton size="small" :disabled="busy || !more" @click="load(page + 1)">下一页</NButton>
    </div>
  </NModal>
</template>

<style scoped>
.comparison { width: 100%; font-size: 13px; text-align: left; white-space: nowrap; }
.comparison th, .comparison td { padding: 8px; border-bottom: 1px solid rgba(128, 128, 128, .2); }
.comparison code { user-select: all; }
</style>
