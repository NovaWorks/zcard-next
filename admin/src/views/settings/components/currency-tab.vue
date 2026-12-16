<script setup lang="ts">
// 货币管理（settings:currency_read / currency_write / currency_delete 超管专属）。
import { onMounted, ref, h, computed, watch } from "vue";
import { NAlert, NButton, NDataTable, NInput, NInputNumber, NModal, NForm, NFormItem, NPopconfirm, NRadio, NRadioGroup, NSpin, NTag } from "naive-ui";
import type { DataTableColumns } from "naive-ui";
import { listCurrencies, createCurrency, updateCurrency, deleteCurrency, fetchSettings, updateSetting, previewBaseCurrencyChange, getCurrencyReferenceRate } from "@/service/api";
import type { BaseCurrencyChangePreview } from "@/service/api";
import { checkAuth } from "@/directives";
import { currencyUnit, getCurrency, initCurrency } from "@/utils/money";
import { formatCents } from "../../../../../packages/money/index";
import FilterTabs from "@/components/common/filter-tabs.vue";
import UsdCutoverPanel from "./usd-cutover-panel.vue";

defineOptions({ name: "CurrencyTab" });
const emit = defineEmits<{ updated: []; openSettings: [group: string] }>();

const loading = ref(false);
const currencies = ref<any[]>([]);
const showModal = ref(false);
const saving = ref(false);
// editing 非空 = 编辑已有货币（code 不可改）；空 = 新增。
const editing = ref<string | null>(null);
const form = ref({ code: "", symbol: "", position: "prefix", precision: 2, rate_json: "1" });

// 启用状态快捷筛选（客户端过滤——货币全量加载，带实时计数）
const enabledFilter = ref<"" | "on" | "off">("");
const enabledTabs = [
  { label: "全部", value: "", type: "default" as const },
  { label: "已启用", value: "on", type: "success" as const },
  { label: "已停用", value: "off", type: "default" as const },
];
const enabledCounts = computed(() => ({
  "": currencies.value.length,
  on: currencies.value.filter((c) => c.enabled).length,
  off: currencies.value.filter((c) => !c.enabled).length,
}));
const filteredCurrencies = computed(() =>
  enabledFilter.value === "" ? currencies.value : currencies.value.filter((c) => (enabledFilter.value === "on" ? c.enabled : !c.enabled)),
);

// 基础货币就是默认结算货币；读取失败保持未知并提供重试。
const baseCurrency = ref("");
const baseLoadError = ref(false);
const settingDefault = ref("");
const showPreview = ref(false);
const previewTarget = ref("");
const previewLoading = ref(false);
const preview = ref<BaseCurrencyChangePreview>();
const isBaseCurrency = computed(() => form.value.code !== "" && form.value.code === baseCurrency.value);
const rateHint = computed(() =>
  isBaseCurrency.value
    ? form.value.code === "CNY"
      ? "全站统一按人民币（CNY）结算，基础货币汇率固定为 1"
      : `全站统一按基础货币 ${form.value.code} 结算，汇率固定为 1`
    : `汇率 = 1 ${baseCurrency.value || "基础货币"} 可兑换的本币数量`,
);

// 展示效果预览（符号 + 位置 + 小数位实时联动，以 10 元为例）
const moneyPreview = computed(() => {
  const sym = form.value.symbol || getCurrency().symbol;
  const num = formatCents(1000, form.value.precision ?? 2);
  return form.value.position === "suffix" ? `${num}${sym}` : `${sym}${num}`;
});

const fetchingRate = ref(false);
const referenceRate = ref<{ base: string; quote: string; rate: string; date: string }>();
const matchingReferenceRate = computed(() => {
  const rate = referenceRate.value;
  return rate?.base === baseCurrency.value && rate.quote === form.value.code ? rate : undefined;
});

async function lookupRate() {
  fetchingRate.value = true;
  referenceRate.value = undefined;
  try {
    const { data, error } = await getCurrencyReferenceRate(baseCurrency.value, form.value.code);
    if (!error && data) referenceRate.value = data;
  } finally {
    fetchingRate.value = false;
  }
}

const canWrite = () => checkAuth("settings:currency_write");
const usdCutover = computed(() => canWrite() && preview.value?.current_code === "CNY" && preview.value.target_code === "USD" && !preview.value.can_switch);
const savedUSDRate = computed(() => String(currencies.value.find((row) => row.code === "USD")?.rate_json || ""));

async function handleUSDCutover() {
  showPreview.value = false;
  await Promise.all([loadBaseCurrency(), initCurrency(true), load()]);
  window.$message?.success("默认结算货币已设为 USD");
  emit("updated");
}


// 输入基础货币代码时汇率自动固定为 1（与后端 settings.CURRENCY_BASE_RATE 约束一致）。
watch(
  () => form.value.code,
  (code) => {
    if (code && code === baseCurrency.value) form.value.rate_json = "1";
  },
);

async function loadBaseCurrency() {
  baseLoadError.value = false;
  try {
    const { data, error } = await fetchSettings("i18n");
    const it = ((data as any)?.items || []).find((x: any) => x.key === "base_currency");
    if (error || !it) throw new Error("读取基础货币失败");
    const code = JSON.parse(it.value_json);
    if (typeof code !== "string" || !code) throw new Error("基础货币配置无效");
    baseCurrency.value = code;
  } catch {
    baseCurrency.value = "";
    baseLoadError.value = true;
  }
}

async function loadPreview() {
  preview.value = undefined;
  previewLoading.value = true;
  try {
    const { data, error } = await previewBaseCurrencyChange(previewTarget.value);
    if (!error && data) preview.value = data;
  } finally {
    previewLoading.value = false;
  }
}

function openPreview(code: string) {
  previewTarget.value = code;
  showPreview.value = true;
  void loadPreview();
}

function openSettings(group: string) {
  showPreview.value = false;
  emit("openSettings", group);
}

async function setDefaultCurrency() {
  const result = preview.value;
  if (!result?.can_switch || settingDefault.value) return;
  settingDefault.value = result.target_code;
  try {
    const { error } = await updateSetting("i18n", "base_currency", JSON.stringify(result.target_code));
    if (!error) {
      showPreview.value = false;
      await Promise.all([loadBaseCurrency(), initCurrency(true)]);
      await load();
      window.$message?.success(`默认结算货币已设为 ${result.target_code}`);
      emit("updated");
    } else {
      await loadPreview();
    }
  } finally {
    settingDefault.value = "";
  }
}

function openCreate() {
  referenceRate.value = undefined;
  editing.value = null;
  form.value = { code: "", symbol: "", position: "prefix", precision: 2, rate_json: "1" };
  showModal.value = true;
}

function openEdit(row: any) {
  referenceRate.value = undefined;
  editing.value = row.code;
  form.value = {
    code: row.code,
    symbol: row.symbol ?? "",
    position: row.position ?? "prefix",
    precision: row.precision ?? 0,
    rate_json: row.rate_json ?? "1",
  };
  showModal.value = true;
}

const columns: DataTableColumns<any> = [
  { title: "代码", key: "code", width: 175, render: (row) => h("div", { class: "flex flex-wrap items-center gap-6px" }, [
    h("span", row.code),
    row.code === baseCurrency.value ? h(NTag, { size: "small", type: "info" }, { default: () => "默认结算" }) : null,
  ]) },
  { title: "符号", key: "symbol", width: 70 },
  { title: "符号位置", key: "position", width: 84 },
  { title: "小数位", key: "precision", width: 70, render: (row) => row.precision ?? 0 },
  { title: "汇率(JSON)", key: "rate_json", width: 140, ellipsis: true },
  { title: "排序", key: "sort", width: 56 },
  {
    title: "状态",
    key: "enabled",
    width: 70,
    render: (row) => h(NTag, { size: "small", type: row.enabled ? "success" : "default" }, { default: () => (row.enabled ? "启用" : "停用") }),
  },
  {
    title: "操作",
    key: "actions",
    width: 285,
    render: (row) =>
      h("div", { class: "flex flex-wrap gap-4px" }, [
        checkAuth("settings:update") && row.code !== baseCurrency.value
          ? h(NButton, {
              size: "tiny",
              disabled: !row.enabled || !baseCurrency.value || previewLoading.value || !!settingDefault.value,
              onClick: () => openPreview(row.code),
            }, { default: () => "设为默认结算" })
          : null,
        canWrite()
          ? h(NButton, { size: "tiny", onClick: () => openEdit(row) }, { default: () => "编辑" })
          : null,
        canWrite()
          ? h(NButton, { size: "tiny", disabled: !baseCurrency.value || row.code === baseCurrency.value, onClick: () => handleToggle(row) }, { default: () => (row.enabled ? "停用" : "启用") })
          : null,
        checkAuth("settings:currency_delete")
          ? h(NPopconfirm, { onPositiveClick: () => handleDelete(row.code) }, { trigger: () => h(NButton, { size: "tiny", type: "error", quaternary: true, disabled: !baseCurrency.value || row.code === baseCurrency.value }, { default: () => "删除" }), default: () => "无引用时才可删除，确定？" })
          : null,
      ]),
  },
];

async function load() {
  loading.value = true;
  try {
    const { data, error } = await listCurrencies();
    if (!error && data) currencies.value = (data as any).currencies || [];
  } finally {
    loading.value = false;
  }
}

async function handleToggle(row: any) {
  const { error } = await updateCurrency(row.code, { enabled: !row.enabled });
  if (!error) {
    window.$message?.success(!row.enabled ? "已启用" : "已停用");
    load();
    emit("updated");
  }
}

async function handleDelete(code: string) {
  const { error } = await deleteCurrency(code);
  if (!error) {
    window.$message?.success("已删除");
    load();
    emit("updated");
  } else {
    window.$message?.error("删除失败（可能仍被引用）");
  }
}

async function handleSave() {
  if (!form.value.code || !form.value.symbol) return;
  saving.value = true;
  try {
    if (editing.value) {
      const { error } = await updateCurrency(editing.value, { ...form.value });
      if (!error) {
        await initCurrency(true);
        window.$message?.success("货币已更新");
        showModal.value = false;
        load();
        emit("updated");
      }
    } else {
      const { error } = await createCurrency({ ...form.value });
      if (!error) {
        window.$message?.success("货币已创建");
        showModal.value = false;
        load();
        emit("updated");
      }
    }
  } finally {
    saving.value = false;
  }
}

onMounted(() => {
  load();
  loadBaseCurrency();
});
</script>

<template>
  <div>
    <div class="mb-8px flex flex-wrap items-center justify-between gap-8px">
      <FilterTabs v-model:value="enabledFilter" :options="enabledTabs" :counts="enabledCounts" size="small" />
      <NButton v-if="canWrite()" size="small" type="primary" @click="openCreate">新增货币</NButton>
    </div>
    <div class="mb-8px rounded-4px bg-gray-50 px-10px py-6px text-12px text-gray-500 dark:bg-gray-800 dark:text-gray-400">
      <template v-if="baseCurrency">默认结算货币：<b>{{ baseCurrency }}</b>（基础汇率为 1）。其他货币的汇率表示「1 {{ baseCurrency }} 可兑换的本币数量」。已有商品或资金记录时不能直接切换基础货币。</template>
      <div v-else-if="baseLoadError" role="alert" class="flex items-center gap-8px text-red-600">默认结算货币读取失败<NButton size="tiny" @click="loadBaseCurrency">重试</NButton></div>
      <span v-else>正在读取默认结算货币…</span>
    </div>
    <NDataTable :columns="columns" :data="filteredCurrencies" :loading="loading" size="small"  :max-height="540" />

    <NModal
      v-model:show="showPreview"
      preset="card"
      title="切换默认结算货币"
      style="width: 620px; max-width: 96vw"
      :closable="!settingDefault"
      :mask-closable="!settingDefault"
      :close-on-esc="!settingDefault"
    >
      <div v-if="previewLoading" class="flex items-center justify-center gap-8px py-16px" role="status">
        <NSpin size="small" /> 正在检查金额配置和业务数据…
      </div>
      <NAlert v-else-if="!preview" type="error" title="预检失败">
        无法读取切换条件，请重试。
        <NButton size="tiny" @click="loadPreview">重新检查</NButton>
      </NAlert>
      <template v-else>
        <p class="mb-12px">当前结算币种 <strong>{{ preview.current_code }}</strong>，目标币种 <strong>{{ preview.target_code }}</strong>。</p>
        <NAlert v-if="preview.current_code === preview.target_code" type="info">当前已使用该币种结算。</NAlert>
        <UsdCutoverPanel v-else-if="usdCutover" :rate="savedUSDRate" @applied="handleUSDCutover" />
        <NAlert v-else-if="preview.can_switch" type="success">预检通过。保存后，系统将按新的基础币种重新计算货币表汇率。</NAlert>
        <div v-else class="max-h-[55vh] space-y-12px overflow-y-auto pr-4px">
          <NAlert v-if="preview.settings?.length" type="warning" title="自定义金额设置">
            <ul class="space-y-8px">
              <li v-for="block in preview.settings" :key="`${block.group}.${block.key}`" class="rounded-4px border border-current/15 px-8px py-6px">
                <div class="flex flex-wrap items-center justify-between gap-4px">
                  <strong>{{ block.group_label }} · {{ block.label }}</strong>
                  <NButton size="tiny" @click="openSettings(block.group)">前往{{ block.group_label }}设置</NButton>
                </div>
                <div class="mt-4px break-all">当前值 <code>{{ block.current_value_json }}</code>，默认值 <code>{{ block.default_value_json }}</code></div>
              </li>
            </ul>
          </NAlert>
          <NAlert v-if="preview.business_blockers?.length" type="warning" title="已有业务数据或金额规则">
            <p class="mb-4px">这些项目需先处理或迁移。恢复金额默认值后，仍不能直接切换。</p>
            <ul class="list-disc pl-20px">
              <li v-for="item in preview.business_blockers" :key="item">{{ item }}</li>
            </ul>
          </NAlert>
          <NAlert v-if="preview.currency_errors?.length" type="warning" title="货币配置">
            <ul class="list-disc pl-20px">
              <li v-for="issue in preview.currency_errors" :key="issue">{{ issue }}</li>
            </ul>
          </NAlert>
          <NButton size="small" @click="openSettings('i18n')">只调整前端显示货币</NButton>
        </div>
      </template>
      <template #footer>
        <div class="flex justify-end gap-8px">
          <NButton :disabled="!!settingDefault" @click="showPreview = false">关闭</NButton>
          <NButton v-if="preview?.can_switch && !usdCutover" type="primary" :loading="!!settingDefault" @click="setDefaultCurrency">确认切换</NButton>
        </div>
      </template>
    </NModal>

    <NModal v-model:show="showModal" preset="dialog" :title="editing ? `编辑货币 ${editing}` : '新增货币'" style="width: 540px; max-width: 96vw">
      <NForm :model="form" label-placement="left" label-width="72">
        <!-- 等宽两列栅格（大厂表单模式：代码/符号、位置/小数位各占一列，控件不再长短不齐） -->
        <div class="grid grid-cols-2 gap-x-16px">
          <NFormItem label="代码" required>
            <NInput
              :value="form.code"
              :disabled="!!editing"
              :maxlength="3"
              placeholder="如 AUD"
              @update:value="(v: string) => (form.code = v.toUpperCase())"
            />
          </NFormItem>
          <NFormItem label="符号" required>
            <NInput v-model:value="form.symbol" :maxlength="8" placeholder="如 $" />
          </NFormItem>
          <NFormItem label="符号位置">
            <NRadioGroup v-model:value="form.position">
              <div class="flex items-center gap-16px whitespace-nowrap">
                <NRadio value="prefix">前缀 $10</NRadio>
                <NRadio value="suffix">后缀 10$</NRadio>
              </div>
            </NRadioGroup>
          </NFormItem>
          <NFormItem label="小数位">
            <NInputNumber v-model:value="form.precision" :min="0" :max="8" :precision="0" class="w-full" />
          </NFormItem>
        </div>
        <p class="mb-12px text-12px text-gray-500">小数位为显示上限：设置 3～8 位时，自动省略两位之后多余的末尾零，例如 2.000000 显示为 2.00、2.123400 显示为 2.1234；设置 0 或 1 位时按所设位数显示。此设置不改变价格、余额或支付渠道单位；金额输入以基础货币 {{ currencyUnit() }} 为单位，最多精确到 0.01 {{ currencyUnit() }}。</p>
        <NFormItem label="汇率" required>
          <NInput v-model:value="form.rate_json" :disabled="isBaseCurrency" :placeholder="isBaseCurrency ? '基础货币，固定为 1' : '如 0.14（1 基础货币 = 0.14 本币）'" />
        </NFormItem>
        <div v-if="checkAuth('settings:reference_rate') && !isBaseCurrency && baseCurrency && form.code.length === 3" class="mb-8px flex flex-wrap items-center gap-8px">
          <NButton size="small" :loading="fetchingRate" @click="lookupRate">查询参考汇率</NButton>
          <template v-if="matchingReferenceRate">
            <span>Frankfurter {{ matchingReferenceRate.date }} · {{ matchingReferenceRate.rate }}</span>
            <NButton size="small" @click="form.rate_json = matchingReferenceRate.rate">填入表单</NButton>
          </template>
        </div>
        <!-- 提示区：上下两行（展示效果 / 汇率说明），避免左右两块基线错乱 -->
        <div class="mb-4px rounded-4px bg-gray-50 px-10px py-8px text-12px text-gray-500 dark:bg-gray-800 dark:text-gray-400">
          <div class="flex items-center gap-8px">
            <span>展示效果（10 {{ form.code || "本币" }}）</span>
            <b class="text-13px text-gray-900 dark:text-gray-100">{{ moneyPreview }}</b>
          </div>
          <div class="mt-2px leading-16px">{{ rateHint }}</div>
        </div>
      </NForm>
      <template #action>
        <NButton @click="showModal = false">取消</NButton>
        <NButton type="primary" :loading="saving" @click="handleSave">{{ editing ? "保存" : "创建" }}</NButton>
      </template>
    </NModal>
  </div>
</template>
