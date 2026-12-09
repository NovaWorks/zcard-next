<script setup lang="ts">
// 货源渠道管理（supply:read / supply:write 超管专属）：
// 连接 CRUD（三类驱动凭据动态表单）/ 测试连接 / 手动同步（采集全量|增量 / 仅价格 /
// 仅状态）/ 定时计划对话框（三 scope 间隔+时间窗+请求节奏）/ 限流状态徽标与倒计时 /
// 同步任务抽屉（进度统计与取消）。
import { computed, defineAsyncComponent, h, onMounted, onUnmounted, reactive, ref, watch } from "vue";
import {
  NButton, NDataTable, NDropdown, NInput, NInputNumber, NModal, NForm, NFormItem,
  NSelect, NSpace, NSwitch, NTag, NDrawer, NAlert, NPopconfirm,
} from "naive-ui";
import type { DataTableColumns, DropdownOption } from "naive-ui";
import {
  fetchSupplyConnections, createSupplyConnection, updateSupplyConnection, deleteSupplyConnection,
  pingSupplyConnection, createSupplySyncTask, fetchSupplySyncTasks, cancelSupplySyncTask, fetchCategories,
  fetchSupplyMappings, deleteSupplyMapping,
} from "@/service/api";
import { checkAuth } from "@/directives";
import { $t } from "@/locales";
import { fetchPluginDrivers, type PluginDriver } from "@/service/api/plugin";
import { currencyUnit, formatMoney, yuanToFen } from "@/utils/money";
import FilterTabs from "@/components/common/filter-tabs.vue";
import TablePager from "@/components/common/table-pager.vue";
const ImportTaskProgress = defineAsyncComponent(() => import("./import-task-progress.vue"));
const ImportModal = defineAsyncComponent(() => import("./import-modal.vue"));
import { useResponsiveTier, type TableTier } from "./use-responsive-tier";
import {
  PLUGIN_DRIVER_PREFIX, driverLabel, driverProblem, driverSelectOptions, isPluginDriver, pluginDriverOf,
} from "./plugin-drivers";

defineOptions({ name: "SupplyConnectionsTab" });

const loading = ref(false);
const connections = ref<any[]>([]);
const total = ref(0);
const page = ref(1);
const pageSize = ref(20);
const statusFilter = ref<"" | "active" | "disabled">("");

const statusTabs = [
  { label: "全部", value: "", type: "default" as const },
  { label: "已启用", value: "active", type: "success" as const },
  { label: "已禁用", value: "disabled", type: "error" as const },
];

const driverMeta: Record<string, { label: string; tag: "success" | "info" | "warning" }> = {
  zcard: { label: "ZCard", tag: "success" },
  dujiao_next: { label: "独角数卡", tag: "info" },
  acg_faka: { label: "异次元", tag: "warning" },
  mcy_shop: { label: "萌次元", tag: "info" },
  csn19: { label: "19csn", tag: "info" },
};

const canWrite = () => checkAuth("supply:write");

// ── 插件渠道驱动：进入页面取一次，不影响内置渠道；取不到时插件渠道显示“列表读取失败”，不冒充“未安装” ──
const pluginDrivers = ref<PluginDriver[]>([]);
const driversReady = ref(false);
const driversFailed = ref(false);
async function loadDrivers() {
  try {
    const { data, error } = await fetchPluginDrivers();
    driversFailed.value = !!error || !data;
    pluginDrivers.value = !error && data ? data.drivers || [] : [];
  } catch {
    driversFailed.value = true;
  } finally {
    driversReady.value = true;
  }
}
// 加载完成前不判定，避免插件渠道闪现“未安装”。
const driverProblemOf = (driver: string) => {
  if (!driversReady.value) return "";
  if (driversFailed.value && isPluginDriver(driver)) return $t("plugin.driverListFailed");
  return driverProblem(driver, pluginDrivers.value);
};
const rowProblem = (row: any) => driverProblemOf(row.driver);
const rowDriverLabel = (row: any) =>
  isPluginDriver(row.driver)
    ? driversReady.value && !driversFailed.value ? driverLabel(row.driver, pluginDrivers.value) : row.driver
    : driverMeta[row.driver]?.label || row.driver;

// ── 容器宽分档（full ≥1080 / mid ≥720 / compact）：窄屏收起非必要列，横向滚动保留操作入口 ──
const wrapRef = ref<HTMLElement | null>(null);
const { tier } = useResponsiveTier(wrapRef);

function fmtTime(ts?: number) {
  if (!ts) return "-";
  return new Date(ts * 1000).toLocaleString();
}

// ── 限流状态（AIMD 节奏器）──
const nowTick = ref(Date.now());
let timer: ReturnType<typeof setInterval> | undefined;
onMounted(() => {
  timer = setInterval(() => (nowTick.value = Date.now()), 1000);
});
onUnmounted(() => timer && clearInterval(timer));

function rateLimitView(row: any): { label: string; type: "error" | "warning" | "success" } | null {
  if (!row.rate_limit_until) return null;
  const remain = row.rate_limit_until * 1000 - nowTick.value;
  if (remain <= 0) return { label: "冷却已过（半开探测中）", type: "warning" };
  const min = Math.floor(remain / 60000);
  const sec = Math.floor((remain % 60000) / 1000);
  return { label: `限流熔断 ${min}:${String(sec).padStart(2, "0")}`, type: "error" };
}

// scheduleSummary 定时计划概要（列表 ⏰ 标记与 title）。
function scheduleSummary(row: any): { on: boolean; tip: string } {
  try {
    const sch = JSON.parse(row.settings || "{}").schedule;
    if (!sch?.enabled && !sch?.low_stock?.enabled) return { on: false, tip: "未启用定时同步" };
    const parts: string[] = [];
    if (sch.low_stock?.enabled) parts.push(`库存≤${sch.low_stock.threshold}：${sch.low_stock.interval}分钟检查`);
    if (sch.enabled && sch.collect?.enabled) parts.push(`采集 ${sch.collect.interval}分钟`);
    if (sch.enabled && sch.price?.enabled) parts.push(`价格 ${sch.price.interval}分钟`);
    if (sch.enabled && sch.status?.enabled) parts.push(`状态 ${sch.status.interval}分钟`);
    return { on: true, tip: parts.length ? `定时：${parts.join(" / ")}` : "定时总开关开（未启用任何任务）" };
  } catch {
    return { on: false, tip: "" };
  }
}

function adaptiveDelayMs(row: any): number {
  try {
    const st = JSON.parse(row.rate_state || "{}");
    return Number(st.current_delay_ms) || 0;
  } catch {
    return 0;
  }
}

// ── 列表 ──
async function load() {
  loading.value = true;
  try {
    const { data, error } = await fetchSupplyConnections({ page: page.value, page_size: pageSize.value });
    if (!error && data) {
      const rows = (data as any).connections || [];
      connections.value =
        statusFilter.value === "" ? rows : rows.filter((r: any) => r.status === statusFilter.value);
      total.value = (data as any).total || rows.length;
    }
  } finally {
    loading.value = false;
  }
}

function onSearch() {
  page.value = 1;
  load();
}

// ── 新增/编辑（驱动凭据动态表单）──
const showForm = ref(false);
const saving = ref(false);
const editingId = ref(0);
const form = reactive({
  socialPageKind: "social", socialPageEnabled: false, socialPageSlug: "", socialPageTitle: "在线服务", socialPageAllCategories: false, socialPageCategories: [] as number[],
  name: "",
  driver: "zcard",
  base_url: "",
  credentials: "", // JSON 明文（编辑留空 = 不改）
  exchange_rate: 1,
  price_markup_percent: 10,
  markupAmountYuan: 0,
  failAction: "auto_refund",
  productUrlTemplate: "",
  websiteUrl: "",
  price_rounding_mode: "none",
  auto_sync_price: true,
  stock_mode: "real",
  acgStockSource: "catalog",
});

type CredField = { key: string; label: string; secret?: boolean; required?: boolean };
const isPlugin = computed(() => isPluginDriver(form.driver));
const pluginSpec = computed(() => pluginDriverOf(form.driver, pluginDrivers.value)?.spec);
const pluginFormProblem = computed(() => (isPlugin.value ? driverProblemOf(form.driver) : ""));
// 渠道类型下拉：内置选项之后追加“插件渠道”分组；编辑时当前驱动即使不可选也要能显示出来。
const driverOptions = computed(() => {
  const builtin = [
    { label: 'ZCard（自有协议）', value: 'zcard' },
    { label: '独角数卡 dujiao-next', value: 'dujiao_next' },
    { label: '异次元 acg-faka', value: 'acg_faka' },
    { label: '萌次元 mcy-shop', value: 'mcy_shop' },
  ];
  const plugin = driverSelectOptions(pluginDrivers.value);
  if (isPlugin.value && !plugin.some((o) => o.value === form.driver))
    plugin.push({ label: driverLabel(form.driver, pluginDrivers.value), value: form.driver, disabled: true });
  if (!plugin.length) return builtin;
  return [...builtin, { type: "group" as const, key: PLUGIN_DRIVER_PREFIX, label: $t("plugin.driverGroup"), children: plugin }];
});

const credFields = computed<CredField[]>(() => {
  if (isPlugin.value) return pluginSpec.value?.credentials ?? [];
  switch (form.driver) {
    case "dujiao_next":
      return [
        { key: "api_key", label: "Api Key" },
        { key: "api_secret", label: "Api Secret" },
      ];
    case "acg_faka":
    case "mcy_shop":
      return [
        { key: "app_id", label: "商户ID（app_id）" },
        { key: "app_key", label: "对接密钥（app_key）" },
      ];
    default:
      return [
        { key: "api_key", label: "Api Key" },
        { key: "api_secret", label: "Api Secret" },
      ];
  }
});

const credDraft = reactive<Record<string, string>>({});
// 在插件驱动与其他驱动之间切换（任一方向）时清空草稿，免得另一种表单里填的键值被一并提交；内置驱动之间切换不变。
// 输入框的 key 同样按插件与否区分，跨界切换时重新挂载，不留下已清空键的旧显示值。
watch(isPlugin, () => Object.keys(credDraft).forEach((k) => delete credDraft[k]));

function openCreate() {
  editingId.value = 0;
  form.socialPageKind="social"; form.socialPageEnabled=false; form.socialPageSlug=""; form.socialPageTitle="在线服务"; form.socialPageAllCategories=false; form.socialPageCategories=[];
  form.name = "";
  form.driver = "zcard";
  form.base_url = "";
  form.credentials = "";
  form.exchange_rate = 1;
  form.price_markup_percent = 10;
  form.markupAmountYuan = 0;
  form.failAction = "auto_refund";
  form.productUrlTemplate = "";
  form.websiteUrl = "";
  form.price_rounding_mode = "none";
  form.auto_sync_price = true;
  form.stock_mode = "real";
  form.acgStockSource = "catalog";
  Object.keys(credDraft).forEach((k) => delete credDraft[k]);
  showForm.value = true;
}

const pageCategoryOptions = ref<{ label: string; value: number }[]>([]);
watch(() => form.socialPageEnabled, async enabled => {
  if (!enabled) return;
  const result = await fetchCategories();
  if (result.error) return;
  const categories = (result.data as any)?.categories || [];
  const byID = new Map<number, any>(categories.map((c: any) => [Number(c.id), c]));
  pageCategoryOptions.value = categories.map((c: any) => {
    const names = [c.name], seen = new Set([Number(c.id)]);
    let parent = Number(c.parent_id);
    while (parent && !seen.has(parent)) { seen.add(parent); const row = byID.get(parent); if (!row) break; names.unshift(row.name); parent = Number(row.parent_id); }
    return { label: names.join(' / '), value: Number(c.id) };
  });
});

function openEdit(row: any) {
  if (row.driver === "csn19") return;
  editingId.value = row.id;
  form.name = row.name;
  form.driver = row.driver;
  form.base_url = row.base_url;
  form.credentials = "";
  form.websiteUrl = "";
  form.productUrlTemplate = "";
  form.acgStockSource = "catalog";
  form.exchange_rate = row.exchange_rate || 1;
  form.price_markup_percent = row.price_markup_percent || 0;
  form.markupAmountYuan = (row.price_markup_amount || 0) / 100;
  try {
    const st = JSON.parse(row.settings || "{}");
    form.socialPageKind=st.social_page?.kind || (row.driver === "grizzly" ? "sms" : "social"); form.socialPageEnabled=!!st.social_page?.enabled; form.socialPageSlug=st.social_page?.slug || ""; form.socialPageTitle=st.social_page?.title || "在线服务"; form.socialPageAllCategories=!Array.isArray(st.social_page?.category_ids); form.socialPageCategories=(st.social_page?.category_ids || []).map(Number);
    form.failAction = st.failure_action || "auto_refund";
    form.productUrlTemplate = st.product_url_template || "";
    form.websiteUrl = st.website_url || "";
    form.acgStockSource = !st.acg_stock_source || st.acg_stock_source === "catalog" ? "catalog" : "live";
  } catch {
    form.failAction = "auto_refund";
  }
  form.price_rounding_mode = row.price_rounding_mode || "none";
  form.auto_sync_price = !!row.auto_sync_price;
  form.stock_mode = row.stock_mode || "real";
  Object.keys(credDraft).forEach((k) => delete credDraft[k]);
  showForm.value = true;
}

async function submitForm() {
  if (saving.value) return;
  if (!form.name || !form.base_url) {
    window.$message?.warning("名称与上游地址必填");
    return;
  }
  let credentials = form.credentials;
  if (isPlugin.value) {
    // 插件驱动：只按驱动声明的字段组装；凭据整体替换，所以一旦填写就必须齐全必填项。
    if (editingId.value === 0 || credFields.value.some((f) => credDraft[f.key])) {
      const missing = credFields.value.filter((f) => f.required && !credDraft[f.key]).map((f) => f.label);
      if (missing.length) {
        window.$message?.warning($t("plugin.driverCredentialRequired", { fields: missing.join("、") }));
        return;
      }
      credentials = JSON.stringify(Object.fromEntries(credFields.value.filter((f) => credDraft[f.key]).map((f) => [f.key, credDraft[f.key]])));
    }
  } else if (editingId.value === 0 || Object.values(credDraft).some((v) => v !== "")) {
    credentials = JSON.stringify(credDraft);
  }
  saving.value = true;
  try {
    const payload: Record<string, unknown> = {
      name: form.name,
      driver: form.driver,
      base_url: form.base_url,
      exchange_rate: form.exchange_rate,
      price_markup_percent: form.price_markup_percent,
      price_markup_amount: yuanToFen(form.markupAmountYuan || 0),
      price_rounding_mode: form.price_rounding_mode,
      auto_sync_price: form.auto_sync_price,
      stock_mode: form.stock_mode,
    };
    if (credentials) payload.credentials = credentials;
    // settings：编辑时保留原值（定时计划单独维护），叠加失败策略
    let baseSettings: Record<string, any> = {};
    if (editingId.value) {
      const row = connections.value.find((r) => r.id === editingId.value);
      try {
        baseSettings = JSON.parse(row?.settings || "{}");
      } catch {
        /* 空 */
      }
    }
    if (form.failAction !== "auto_refund") baseSettings.failure_action = form.failAction;
    else delete baseSettings.failure_action;
    if (form.productUrlTemplate.trim()) baseSettings.product_url_template = form.productUrlTemplate.trim();
    else delete baseSettings.product_url_template;
    if (form.websiteUrl.trim()) baseSettings.website_url = form.websiteUrl.trim();
    else delete baseSettings.website_url;
    if (form.driver === "acg_faka") baseSettings.acg_stock_source = form.acgStockSource;
    if (form.socialPageEnabled && (form.driver === 'zcard')) {
      const slug=form.socialPageSlug.trim();
      if (!/^[a-z][a-z0-9-]{0,47}$/.test(slug)) { window.$message?.error("路由须以小写字母开头，仅含小写字母、数字或短横线，最长 48 位"); return; }
      baseSettings.social_page={enabled:true,kind:form.socialPageKind,slug,title:form.socialPageTitle.trim() || "在线服务", ...(!form.socialPageAllCategories && form.socialPageKind !== "sms" ? {category_ids: form.socialPageCategories} : {})};
    } else delete baseSettings.social_page;
    payload.settings = JSON.stringify(baseSettings);
    if (editingId.value) {
      const { error } = await updateSupplyConnection(editingId.value, payload);
      if (error) return;
      window.$message?.success("连接已更新，已有商品将在执行价格同步时按规则处理");
    } else {
      const { error } = await createSupplyConnection(payload as any);
      if (error) return;
      window.$message?.success("连接已创建");
    }
    showForm.value = false;
    load();
  } finally {
    saving.value = false;
  }
}

// ── 测试连接 ──
const pinging = reactive<Record<number, boolean>>({});
const connectionCurrencies = reactive<Record<number, string>>({});
async function handlePing(row: any) {
  if (rowProblem(row)) return;
  pinging[row.id] = true;
  try {
    const { data, error } = await pingSupplyConnection(row.id);
    if (!error && data) {
      const d = data as any;
      if (d.ok === true) {
        if (d.currency) connectionCurrencies[row.id] = d.currency;
        const balance = d.balance_cents ?? d.balance ?? (d.currency ? 0 : -1);
        window.$message?.success(`连接成功：${d.site_name || "上游"}，余额 ${balance == null || balance < 0 ? "未知" : formatMoney(balance, d.currency)}`);
      } else {
        window.$message?.error(`连接失败：${d.error || "上游未确认连接成功，请重试"}`);
      }
      await load();
    }
  } finally {
    pinging[row.id] = false;
  }
}

// ── 同步任务 ──
function handleSync(row: any, scope: string, mode: string) {
  if (rowProblem(row)) return;
  createSupplySyncTask({ connection_id: row.id, scope, mode }).then(({ error }) => {
    if (!error) {
      window.$message?.success("同步任务已创建");
      openTasks(row.id);
      load();
    }
  });
}

const showTasks = ref(false);
const tasksConn = ref(0);
const selectedImportTask = ref(0);
let taskPoll: ReturnType<typeof setInterval> | undefined;
watch(showTasks, show => {
  clearInterval(taskPoll);
  if (show) taskPoll = setInterval(() => { if (!document.hidden) loadTasks(true); }, 5000);
});
onUnmounted(() => clearInterval(taskPoll));
const tasks = ref<any[]>([]);
const tasksLoading = ref(false);
function openTasks(connectionId: number) {
  selectedImportTask.value = 0;
  tasksConn.value = connectionId;
  showTasks.value = true;
  loadTasks();
}
async function loadTasks(quiet = false) {
  if (tasksLoading.value) return;
  const connectionId = tasksConn.value;
  tasksLoading.value = true;
  try {
    const { data, error } = await fetchSupplySyncTasks({ connection_id: tasksConn.value || undefined, page: 1, page_size: 20 }, quiet);
    if (!error && data && connectionId === tasksConn.value) tasks.value = (data as any).tasks || [];
  } finally {
    tasksLoading.value = false;
  }
}
function handleCancelTask(id: number) {
  cancelSupplySyncTask(id).then(() => loadTasks());
}

// 手动重跑（failed/canceled/done 均可按原参数重建任务）
const hasStockFailures = (row: any) => ["STOCK_QUERY_FAILED", "PARTIAL_STOCK_FAILED"].includes(row.error_code);
const isPartialSync = (row: any) => row.status === "failed" && ["PARTIAL_SYNC_FAILED", "PARTIAL_STOCK_FAILED"].includes(row.error_code);
async function handleRerunTask(row: any) {
  if (row.scope === "import") { selectedImportTask.value = Number(row.id); return; }
  const { error } = await createSupplySyncTask({
    connection_id: row.connection_id,
    scope: hasStockFailures(row) ? "stock" : row.scope || "collect",
    mode: hasStockFailures(row) ? "failed" : row.mode || "full",
  });
  if (!error) {
    window.$message?.success("已重新创建任务");
    loadTasks();
  }
}

const taskColumns: DataTableColumns<any> = [
  { title: "ID", key: "id", width: 48 },
  { title: "范围", key: "scope", width: 56, render: (r) => ({ collect: "采集", price: "价格", status: "状态", stock: "库存", listing: "补货检查", import: "导入" } as any)[r.scope || "collect"] || r.scope },
  { title: "模式", key: "mode", width: 64, ellipsis: { tooltip: true }, render: r => r.mode === "selected" ? "所选商品" : r.mode },
  {
    title: "状态",
    key: "status",
    width: 176,
    render: (r) =>
      h(
        NTag,
        { size: "small", type: isPartialSync(r) ? "warning" : r.status === "done" ? "success" : r.status === "failed" ? "error" : r.status === "processing" ? "info" : r.status === "canceled" ? "default" : "warning", bordered: false },
        { default: () => isPartialSync(r) ? "部分完成" : r.scope === "import" && r.error_code ? (r.status === "done" ? "部分需处理" : "需处理") : ({ done: "完成", failed: "失败", processing: "执行中", canceled: "已取消", pending: "排队中" } as any)[r.status] || r.status },
      ),
  },
  {
    title: "进度",
    key: "processed",
    width: 140,
    render: (r) =>
      h("div", { class: "flex flex-col" }, [
        h("span", `${r.processed || 0}/${r.total || 0} 件`),
        r.current_stage
          ? h("span", { class: "text-11px text-gray-400" }, `${stageText(r.current_stage)}${r.page ? ` · 第 ${r.page} 页` : ""}`)
          : null,
      ]),
  },
  {
    title: "统计",
    key: "stats",
    width: 200,
    render: (r) => r.scope === "import" ? `已保存 ${Number(r.created || 0) + Number(r.updated || 0)} · 跳过 ${r.manual_skipped || 0} · 失败 ${r.failed_count || 0} · 库存待确认 ${r.stock_pending_count || 0}` :
      h(
        "div",
        {
          class: "text-12px",
          title: `新增 ${r.created || 0} · 更新 ${r.updated || 0} · 价格变更 ${r.price_updated || 0} · 跳过（价格保护、商品锁定或不可采购）${r.manual_skipped || 0} · 隐藏 ${r.hidden || 0} · 对账下架 ${r.deleted || 0}`,
        },
        [
          h("span", { class: "text-success" }, `新${r.created || 0}`),
          " ",
          h("span", { class: "text-info" }, `更${r.updated || 0}`),
          " ",
          h("span", { class: "text-primary" }, `价${r.price_updated || 0}`),
          " ",
          h("span", { class: "text-warning" }, `跳${r.manual_skipped || 0}`),
          " ",
          h("span", { class: "text-gray-400" }, `藏${r.hidden || 0}`),
          " ",
          h("span", { class: "text-error" }, `删${r.deleted || 0}`),
        ],
      ),
  },
  {
    title: "上游调用",
    key: "error_code",
    minWidth: 150,
    ellipsis: { tooltip: true },
    render: (r) =>
      r.error_code || r.error_context
        ? h("span", { title: r.error_context || "", class: r.error_code ? "text-error" : "text-gray-500" }, r.error_context || r.error_code)
        : h("span", { class: "text-gray-400" }, r.status === "done" ? "正常" : "-"),
  },
  {
    title: "操作",
    key: "actions",
    width: 96,
    render: (r) =>
      h("div", { class: "flex gap-4px" }, [
        r.scope === "import" ? h(NButton, { size: "tiny", onClick: () => selectedImportTask.value = Number(r.id) }, { default: () => "查看进度" }) : null,
        r.scope !== "import" && (r.status === "processing" || r.status === "pending") && canWrite()
          ? h(NButton, { size: "tiny", quaternary: true, onClick: () => handleCancelTask(r.id) }, { default: () => "取消" })
          : null,
        r.scope !== "import" && ["failed", "canceled", "done"].includes(r.status) && canWrite()
          ? h(NButton, { size: "tiny", type: "primary", quaternary: true, onClick: () => handleRerunTask(r) }, { default: () => hasStockFailures(r) ? "重试库存" : "重跑" })
          : null,
      ]),
  },
];

function stageText(stage: string) {
  return (
    ({
      fetching_products: "拉取商品",
      fetching_stock: "补查库存",
      saving_products: "写入本地",
      reconciling: "删除对账",
      finalizing: "收尾",
    } as Record<string, string>)[stage] || stage
  );
}

function syncActions(row: any): DropdownOption[] {
  const disabled = !canWrite() || !!rowProblem(row);
  return [
    { label: "采集（增量）", key: "collect:incremental", disabled },
    { label: "采集（全量 + 删除对账）", key: "collect:full", disabled },
    { label: "仅补查库存", key: "stock:full", disabled },
    { label: "仅重试失败库存", key: "stock:failed", disabled },
    { label: "仅同步价格", key: "price:incremental", disabled },
    { label: "仅同步上下架/库存", key: "status:incremental", disabled },
  ];
}

// ── 交互式导入（ D）──
const showImport = ref(false);
const importConn = ref<any>(null);
function openImport(row: any) {
  if (rowProblem(row)) return;
  importConn.value = row;
  showImport.value = true;
}

// ── 定时计划对话框（settings.schedule；S2/S3 参数）──
const showSchedule = ref(false);
const scheduleConn = ref<any>(null);
const schedule = reactive({
  enabled: false,
  request_delay: 1,
  quote_request_delay_ms: 500,
  stock_concurrency: 3,
  stock_request_delay_ms: 200,
  low_stock: { enabled: false, threshold: 10, interval: 5 },
  collect: { enabled: false, interval: 360, mode: "incremental", windows: "" },
  price: { enabled: false, interval: 30, windows: "" },
  status: { enabled: false, interval: 60, windows: "" },
});

// scheduleStatus 执行状态面板数据（上次执行 + 下次预计）。
const scheduleStatus = computed(() => {
  const conn = scheduleConn.value;
  if (!conn) return [];
  const fmt = (ts?: number) => (ts ? new Date(ts * 1000).toLocaleString() : "从未执行");
  const next = (ts: number | undefined, intervalMin: number) => {
    if (!ts) return "即将（首轮）";
    const nextAt = new Date((ts + intervalMin * 60) * 1000);
    return nextAt <= new Date() ? "到期（下轮扫描派发）" : nextAt.toLocaleString();
  };
  return [
    {
      label: "采集商品",
      on: schedule.collect.enabled,
      last: fmt(conn.last_collect_at || conn.last_synced_at),
      next: next(conn.last_collect_at || conn.last_synced_at, schedule.collect.interval),
    },
    {
      label: "同步价格",
      on: schedule.price.enabled,
      last: fmt(conn.last_price_sync_at),
      next: next(conn.last_price_sync_at, schedule.price.interval),
    },
    {
      label: "上下架/库存",
      on: schedule.status.enabled,
      last: fmt(conn.last_status_sync_at),
      next: next(conn.last_status_sync_at, schedule.status.interval),
    },
  ];
});

function openSchedule(row: any) {
  scheduleConn.value = row;
  const s = JSON.parse(row.settings || "{}").schedule || {};
  schedule.enabled = !!s.enabled;
  schedule.request_delay = Number(s.request_delay ?? 1);
  schedule.quote_request_delay_ms = Number(s.quote_request_delay_ms ?? 500);
  schedule.stock_concurrency = Number(s.stock_concurrency ?? 3);
  schedule.low_stock.enabled = s.low_stock?.enabled === true;
  schedule.low_stock.threshold = Number(s.low_stock?.threshold ?? 10);
  schedule.low_stock.interval = Number(s.low_stock?.interval ?? 5);
  schedule.stock_request_delay_ms = Number(s.stock_request_delay_ms ?? 200);
  const fill = (key: "collect" | "price" | "status") => {
    const src = s[key] || {};
    schedule[key].enabled = !!src.enabled;
    schedule[key].interval = Number(src.interval ?? { collect: 360, price: 30, status: 60 }[key]);
    if (key === "collect") schedule[key].mode = src.mode || "incremental";
    schedule[key].windows = Array.isArray(src.windows)
      ? src.windows.map((w: any) => `${w.start}-${w.end}`).join(", ")
      : "";
  };
  fill("collect");
  fill("price")
  fill("status");
  showSchedule.value = true;
}

const scheduleSaving = ref(false);
const requestTimingError = computed(() => !Number.isInteger(schedule.request_delay) || schedule.request_delay < 0 || schedule.request_delay > 60
  ? "分页间隔须为 0–60 秒的整数；500ms 请设置在报价请求间隔中"
  : !Number.isInteger(schedule.quote_request_delay_ms) || schedule.quote_request_delay_ms < 100 || schedule.quote_request_delay_ms > 10000
  ? "报价请求间隔须为 100–10000 毫秒的整数" : "");
const lowStockError = computed(() => !Number.isInteger(schedule.low_stock.threshold) || schedule.low_stock.threshold < 1 || schedule.low_stock.threshold > 1000000
  ? "库存数量须为 1–1000000 的整数" : !Number.isInteger(schedule.low_stock.interval) || schedule.low_stock.interval < 5 || schedule.low_stock.interval > 1440
  ? "检查间隔须为 5–1440 分钟的整数" : "");
async function submitSchedule() {
  if (lowStockError.value || requestTimingError.value || scheduleSaving.value) return;
  scheduleSaving.value = true;
  try {
  const parseWindows = (s: string) =>
    s.split(/[,，]/)
      .map((seg) => seg.trim())
      .filter(Boolean)
      .map((seg) => {
        const [start, end] = seg.split("-").map((x) => x.trim());
        return { start: start || "00:00", end: end || "23:59" };
      });
  const settings = JSON.parse(scheduleConn.value.settings || "{}");
  settings.schedule = {
    enabled: schedule.enabled,
    request_delay: schedule.request_delay,
    quote_request_delay_ms: schedule.quote_request_delay_ms,
    stock_concurrency: schedule.stock_concurrency,
    low_stock: { ...schedule.low_stock },
    stock_request_delay_ms: schedule.stock_request_delay_ms,
    collect: {
      enabled: schedule.collect.enabled,
      interval: schedule.collect.interval,
      mode: schedule.collect.mode,
      windows: parseWindows(schedule.collect.windows),
    },
    price: { enabled: schedule.price.enabled, interval: schedule.price.interval, windows: parseWindows(schedule.price.windows) },
    status: { enabled: schedule.status.enabled, interval: schedule.status.interval, windows: parseWindows(schedule.status.windows) },
  };
  const { error } = await updateSupplyConnection(scheduleConn.value.id, { settings: JSON.stringify(settings) });
  if (!error) {
    window.$message?.success("定时计划已保存");
    showSchedule.value = false;
    load();
  }
  } finally { scheduleSaving.value = false; }
}

// ── 响应式列集：compact 只留 名称/限流/操作；mid 去掉 ID/余额/最近采集；full 全列 ──
// 为长渠道名保留列宽；空间不足时仅表格横向滚动，避免标签挤入相邻列。
function nameCol(t: TableTier) {
  return {
    title: "名称",
    key: "name",
    minWidth: t === "compact" ? 96 : 120,
    maxWidth: t === "compact" ? 220 : 300,
    render: (row: any) => {
      const sch = scheduleSummary(row);
      // compact 下被裁掉的列信息并入悬停提示
      const tip =
        t === "compact"
          ? `${row.name}${sch.on ? ` · ${sch.tip}` : ""}\n${rowDriverLabel(row)} · ${row.base_url}`
          : sch.tip;
      const problem = rowProblem(row);
      return h("div", { class: "min-w-0" }, [
        h("div", { class: "flex min-w-0 items-center gap-4px" }, [
          h("span", { class: "truncate", title: tip }, row.name),
          row.last_ping_at > 0 && !row.last_ping_ok
            ? h(NTag, { size: "small", type: "error", bordered: false, title: `最近测试：${fmtTime(row.last_ping_at)}\n${row.last_error || "连接失败"}` }, { default: () => "连接失败" })
            : null,
          sch.on ? h("span", { title: sch.tip, class: "cursor-help shrink-0" }, "⏰") : null,
        ]),
        problem ? h("div", { class: "text-12px text-warning", style: "white-space:normal;line-height:1.4", "data-driver-problem": "" }, problem) : null,
      ]);
    },
  };
}

function typeCol() {
  return {
    title: "类型",
    key: "driver",
    width: 176,
    render: (row: any) => h(NTag, { size: "small", type: rowProblem(row) ? "warning" : driverMeta[row.driver]?.tag || (isPluginDriver(row.driver) ? "info" : "default"), bordered: false, style: "max-width:100%;overflow:hidden", title: rowDriverLabel(row) }, { default: () => rowDriverLabel(row) }),
  };
}

function rateCol(t: TableTier) {
  return {
    title: "限流状态",
    key: "rate",
    align: "center" as const,
    width: t === "compact" ? 100 : t === "mid" ? 150 : 158,
    render: (row: any) => {
      const rl = rateLimitView(row);
      const delay = adaptiveDelayMs(row);
      if (t === "compact") {
        const label = !rl ? "正常" : rl.type === "warning" ? "半开探测" : rl.label.replace("限流熔断", "熔断");
        return h(NTag, { size: "tiny", type: rl?.type || "success", bordered: false }, { default: () => label });
      }
      // 居中栈：状态徽章 + 自适应间隔说明（大厂表格徽章列惯例）
      return h("div", { class: "flex flex-col items-center justify-center gap-2px" }, [
        rl
          ? h(NTag, { size: "tiny", type: rl.type, bordered: false }, { default: () => rl.label })
          : h(NTag, { size: "tiny", type: "success", bordered: false }, { default: () => "正常" }),
        delay > 0
          ? h("span", { class: "text-11px whitespace-nowrap text-gray-400" }, `自适应间隔 ${(delay / 1000).toFixed(0)}s`)
          : null,
      ]);
    },
  };
}

// 操作列：full/mid 为「测试 + 同步▾ + 任务 + 更多▾」；compact 收进单个「操作▾」（功能不减）
function moreMenu(row: any): DropdownOption[] {
  const opts: DropdownOption[] = [{ label: "⏰ 定时计划", key: "schedule" }, { label: "商品映射", key: "mappings" }];
  if (canWrite())
    opts.push(
      { label: "导入商品", key: "import", disabled: !!rowProblem(row) },
      ...(row.driver === "csn19" ? [] : [{ label: "编辑", key: "edit" }]),
      { type: "divider", key: "dv" },
      { label: "删除", key: "delete" },
    );
  return opts;
}

function compactMenu(row: any): DropdownOption[] {
  const blocked = !!rowProblem(row);
  const opts: DropdownOption[] = [{ label: "测试连接", key: "ping", disabled: blocked }];
  if (canWrite()) opts.push({ label: "同步", key: "sync", children: syncActions(row) });
  opts.push({ label: "同步任务", key: "tasks" }, { label: "⏰ 定时计划", key: "schedule" }, { label: "商品映射", key: "mappings" });
  if (canWrite())
    opts.push(
      { label: "导入商品", key: "import", disabled: blocked },
      ...(row.driver === "csn19" ? [] : [{ label: "编辑", key: "edit" }]),
      { type: "divider", key: "dv" },
      { label: "删除", key: "delete" },
    );
  return opts;
}

// 统一分发：形如 collect:incremental 的是同步子项，其余按 key 走 switch
function onRowAction(row: any, key: string) {
  if (key.includes(":")) {
    const [scope, mode] = key.split(":");
    handleSync(row, scope, mode);
    return;
  }
  switch (key) {
    case "ping":
      handlePing(row);
      break;
    case "tasks":
      openTasks(row.id);
      break;
    case "schedule":
      openSchedule(row);
      break;
    case "mappings":
      openMappings(row);
      break;
    case "import":
      openImport(row);
      break;
    case "edit":
      openEdit(row);
      break;
    case "delete":
      window.$dialog?.warning({
        title: "删除渠道",
        content: "请先在「商品映射」中解除关联。确定删除此渠道？",
        positiveText: "删除",
        negativeText: "取消",
        onPositiveClick: () => handleDelete(row.id),
      });
      break;
  }
}

function actionsCol(t: TableTier) {
  return {
    title: "操作",
    key: "actions",
    width: t === "compact" ? 96 : 300,
    render: (row: any) =>
      t === "compact"
        ? h(
            NDropdown,
            { options: compactMenu(row), trigger: "click", onSelect: (key: string) => onRowAction(row, key) },
            { default: () => h(NButton, { size: "tiny", secondary: true }, { default: () => "操作 ▾" }) },
          )
        : h("div", { class: "flex flex-nowrap items-center gap-4px" }, [
            h(NButton, { size: "tiny", loading: pinging[row.id], disabled: !!rowProblem(row), onClick: () => handlePing(row) }, { default: () => "测试" }),
            canWrite() ? h(NButton, { size: "tiny", type: "primary", secondary: true, disabled: !!rowProblem(row), onClick: () => onRowAction(row, "import") }, { default: () => "导入商品" }) : null,
            canWrite()
              ? h(
                  NDropdown,
                  { options: syncActions(row), trigger: "click", onSelect: (key: string) => onRowAction(row, key) },
                  { default: () => h(NButton, { size: "tiny", type: "primary", quaternary: true, disabled: !!rowProblem(row) }, { default: () => "同步 ▾" }) },
                )
              : null,
            h(NButton, { size: "tiny", quaternary: true, onClick: () => openTasks(row.id) }, { default: () => "任务" }),
            h(
              NDropdown,
              { options: moreMenu(row), trigger: "click", onSelect: (key: string) => onRowAction(row, key) },
              { default: () => h(NButton, { size: "tiny", quaternary: true }, { default: () => "更多 ▾" }) },
            ),
          ]),
  };
}

const columns = computed<DataTableColumns<any>>(() => {
  const t = tier.value;
  const cols: DataTableColumns<any> = [];
  if (t !== "compact") cols.push({ title: "ID", key: "id", width: 48 });
  cols.push(nameCol(t));
  if (t !== "compact") {
    cols.push(typeCol());
    cols.push({
      title: "上游地址",
      key: "base_url",
      minWidth: t === "mid" ? 130 : 150,
      maxWidth: 420,
      ellipsis: { tooltip: true },
    });
  }
  if (t === "full") {
    cols.push({
      title: "余额", key: "balance_cache", width: 110,
      render: (row: any) => {
        if (row.driver === "csn19" && !connectionCurrencies[row.id]) return "测试连接后查看";
        // JSON omits a known zero balance; an unknown balance is explicitly -1.
        const balance = row.balance_cache ?? (row.last_ping_ok ? 0 : -1);
        if (balance < 0) return "—（未取到）";
        const historical = !row.last_ping_ok;
        return h("div", {
          title: historical
            ? "上次成功获取的余额，当前未验证；最新余额以连接成功后的结果为准"
            : `最近测试：${fmtTime(row.last_ping_at)}`,
        }, [
          h("div", formatMoney(balance, connectionCurrencies[row.id])),
          historical ? h("small", { class: "text-amber-600" }, "历史余额") : null,
        ]);
      },
    });
    cols.push({ title: "最近采集", key: "last_collect_at", width: 146, render: (row: any) => fmtTime(row.last_collect_at || row.last_synced_at) });
  }
  cols.push(rateCol(t));
  cols.push(actionsCol(t));
  return cols;
});

const tableScrollWidth = computed(() => tier.value === "compact" ? 340 : tier.value === "mid" ? 1040 : 1350);

const showMappings = ref(false);
const mappingConnection = ref({ id: 0, name: "" });
const mappings = ref<any[]>([]);
const mappingsLoading = ref(false);
const mappingLoadFailed = ref(false);
const mappingPage = ref(1);
const mappingTotal = ref(0);
const mappingPageSize = 20;
const removingMapping = ref<number | null>(null);
let mappingRequest = 0;

function openMappings(row: any) {
  mappingConnection.value = { id: row.id, name: row.name };
  mappings.value = [];
  mappingPage.value = 1;
  mappingTotal.value = 0;
  showMappings.value = true;
  void loadMappings(1);
}

async function loadMappings(page: number) {
  const request = ++mappingRequest;
  mappingsLoading.value = true;
  mappingLoadFailed.value = false;
  try {
    const { data, error } = await fetchSupplyMappings({
      connection_id: mappingConnection.value.id, page, page_size: mappingPageSize,
    });
    if (request !== mappingRequest) return;
    if (error || !data) {
      mappingLoadFailed.value = true;
      return;
    }
    const result = data as any;
    mappingPage.value = page;
    mappingTotal.value = Number(result.total || 0);
    mappings.value = result.mappings || [];
  } finally {
    if (request === mappingRequest) mappingsLoading.value = false;
  }
}

async function unlinkMapping(id: number) {
  if (removingMapping.value !== null) return;
  const connection = mappingConnection.value.id;
  removingMapping.value = id;
  try {
    const { error } = await deleteSupplyMapping(id);
    if (!error) {
      window.$message?.success("已解除映射");
      if (mappingConnection.value.id === connection) {
        await loadMappings(mappings.value.length === 1 ? Math.max(1, mappingPage.value - 1) : mappingPage.value);
      }
    }
  } finally {
    removingMapping.value = null;
  }
}

const mappingColumns: DataTableColumns<any> = [
  { title: "上游商品 / SKU", key: "upstream_product", ellipsis: { tooltip: true }, render: row => [row.upstream_product, row.upstream_sku].filter(Boolean).join(" / ") || "—" },
  { title: "本地商品 / SKU ID", key: "local_product_id", render: row => [row.local_product_id, row.local_sku_id].filter(value => Number(value) > 0).join(" / ") || "—" },
  { title: "分类映射", key: "upstream_category", ellipsis: { tooltip: true }, render: row => [row.upstream_category, Number(row.local_category_id) > 0 ? row.local_category_id : ""].filter(Boolean).join(" → ") || "—" },
  { title: "操作", key: "actions", width: 90, render: row => canWrite() ? h(NPopconfirm, { onPositiveClick: () => unlinkMapping(row.id) }, {
    trigger: () => h(NButton, { size: "tiny", loading: removingMapping.value === row.id, disabled: mappingsLoading.value || removingMapping.value !== null }, { default: () => "解绑" }),
    default: () => "解除此映射？本地商品和历史订单会保留。",
  }) : null },
];

async function handleDelete(id: number) {
  const { error } = await deleteSupplyConnection(id);
  if (!error) {
    window.$message?.success("已删除");
    load();
  }
}

onMounted(load);
onMounted(loadDrivers);
</script>

<template>
  <div ref="wrapRef">
    <div class="mb-12px flex flex-wrap items-center justify-between gap-8px">
      <FilterTabs v-model:value="statusFilter" :options="statusTabs" @change="onSearch" />
      <NButton v-if="canWrite()" size="small" type="primary" @click="openCreate">新增渠道</NButton>
    </div>

    <NDataTable
      :columns="columns"
      :data="connections"
      :loading="loading"
      size="small"
      :row-key="(r: any) => r.id"
      :max-height="540"
      :scroll-x="tableScrollWidth"
    />
    <div class="mt-12px flex justify-end">
      <TablePager v-model:page="page" v-model:page-size="pageSize" :total="total" @change="load" />
    </div>

    <!-- 新增/编辑 -->
    <NModal v-model:show="showForm" :closable="!saving" :mask-closable="!saving" :close-on-esc="!saving" preset="card" :title="editingId ? '编辑渠道' : '新增渠道'" style="width: 560px; max-width: 96vw">
      <NForm label-placement="left" label-width="110">
        <NFormItem label="名称" required>
          <NInput v-model:value="form.name" placeholder="如：主站独角" />
        </NFormItem>
        <NFormItem label="渠道类型" required>
          <NSelect
            v-model:value="form.driver"
            :disabled="!!editingId"
            :options="driverOptions"
          />
        </NFormItem>
        <NAlert v-if="pluginFormProblem" type="warning" class="mb-16px">{{ pluginFormProblem }}</NAlert>
        <NAlert v-if="isPlugin && !editingId" type="warning" class="mb-16px">{{ $t("plugin.driverSingleProcess") }}</NAlert>
        <NAlert v-if="pluginSpec?.instructions" type="info" class="mb-16px">{{ pluginSpec.instructions }}</NAlert>
        <NAlert v-if="form.driver === 'mcy_shop'" type="info" :bordered="false" class="mb-12px">
          上游需启用 OpenApi 插件，地址填写网站根地址。使用上游的对接 ID 和密钥；采购结果无法确认时转人工核对。
        </NAlert>
        <NFormItem label="上游地址" required>
          <NInput v-model:value="form.base_url" placeholder="https://up.example.com" />
        </NFormItem>
        <NFormItem v-for="f in credFields" :key="(isPlugin ? PLUGIN_DRIVER_PREFIX : '') + f.key" :label="f.label" :required="f.required ?? editingId === 0">
          <NInput v-model:value="credDraft[f.key]" :type="isPlugin && f.secret !== false ? 'password' : 'text'" :show-password-on="isPlugin && f.secret !== false ? 'click' : undefined" :placeholder="editingId ? '留空 = 不修改' : ''" />
        </NFormItem>
        <NFormItem label="汇率">
          <NInputNumber v-model:value="form.exchange_rate" :min="0.00000001" class="w-full" />
        </NFormItem>
        <NFormItem label="加价规则">
          <div class="w-full">
            <div class="flex flex-wrap items-center gap-8px">
              <span class="w-64px shrink-0 text-13px">比例上浮</span>
              <NInputNumber v-model:value="form.price_markup_percent" :min="0" size="small" class="w-110px" placeholder="0">
                <template #suffix>%</template>
              </NInputNumber>
              <span class="text-12px text-gray-400">＋</span>
              <span class="w-64px shrink-0 text-13px">固定加价</span>
              <NInputNumber v-model:value="form.markupAmountYuan" :min="0" :precision="2" size="small" class="w-120px" placeholder="0.00">
                <template #suffix>{{ currencyUnit() }}</template>
              </NInputNumber>
            </div>
            <div class="mt-4px text-11px text-gray-400">
              本店售价 = 上游价 × 汇率 ×（1 + 比例上浮%）＋ 固定加价；0 表示不加价。用于跟随渠道的导入及后续价格同步，保存设置不会立即重算已有商品。
            </div>
          </div>
        </NFormItem>
        <NFormItem v-if="form.driver === 'zcard'" label="独立服务页面">
          <div class="w-full">
            <NSwitch v-model:value="form.socialPageEnabled" aria-label="启用独立服务页面" />
            <template v-if="form.socialPageEnabled">
              <NSelect v-if="form.driver === 'zcard'" v-model:value="form.socialPageKind" class="mt-8px" :options="[{label:'社交服务页面',value:'social'},{label:'短信接码页面',value:'sms'}]" aria-label="独立页面类型" />
              <NInput v-model:value="form.socialPageSlug" class="mt-8px" maxlength="48" :placeholder="form.socialPageKind === 'sms' ? '路由后缀，例如 jiema' : '路由后缀，例如 haoma'" aria-label="服务页面路由后缀"><template #prefix>/</template></NInput>
              <NInput v-model:value="form.socialPageTitle" class="mt-8px" maxlength="80" placeholder="页面标题，例如 在线服务" aria-label="服务页面标题" />
              <template v-if="form.socialPageKind !== 'sms'">
                <NSwitch v-model:value="form.socialPageAllCategories" class="mt-8px" aria-label="展示全部分类"><template #checked>展示全部分类</template><template #unchecked>仅展示所选分类</template></NSwitch>
                <NSelect v-if="!form.socialPageAllCategories" v-model:value="form.socialPageCategories" class="mt-8px" multiple filterable clearable :options="pageCategoryOptions" placeholder="选择展示的商品分类" aria-label="展示商品分类" />
                <p class="mt-4px text-12px text-gray-500">分类名称和图标沿用商品分类设置，包含所选分类的子分类；未选择分类时不展示商品。游客可直接购买。</p>
              </template>
              <p class="mt-4px text-12px text-gray-500">仅展示当前渠道已采集且上架的服务，每个路由绑定一个渠道。短信接码仍须登录。</p>

              <a v-if="editingId && form.socialPageSlug" :href="'/' + encodeURIComponent(form.socialPageSlug.trim())" target="_blank" rel="noopener noreferrer">打开 /{{ form.socialPageSlug.trim() }}（保存后生效）</a>
            </template>
          </div>
        </NFormItem>
        <NFormItem label="上游网站地址">
          <NInput v-model:value="form.websiteUrl" placeholder="可选，如 https://shop.example.com；网站与 API 地址不同时填写" />
        </NFormItem>
        <NFormItem label="商品链接模板">
          <div class="w-full">
            <NInput v-model:value="form.productUrlTemplate" placeholder="可选，如 {base}/product/{product_id}" />
            <p class="text-12px text-gray-500">支持 {base} 网站地址、{code} 原始编码、{product_id} 商品编号、{sku_id} 规格编号。ZCard、萌次元留空时使用已知商品路由；其他渠道显示网站与编号。只影响之后的来源记录，历史快照保留原链接。</p>
          </div>
        </NFormItem>
        <NFormItem label="采购失败策略">
          <NSelect
            v-model:value="form.failAction"
            :options="[
              { label: '自动退款（默认）', value: 'auto_refund' },
              { label: '转人工处理', value: 'manual' },
            ]"
          />
        </NFormItem>
        <NFormItem label="取整模式">
          <NSelect
            v-model:value="form.price_rounding_mode"
            :options="[
              { label: '不取整（两位小数）', value: 'none' },
              { label: `向上取整到整数 ${currencyUnit()}`, value: 'ceil_int' },
              { label: `向上取整到 0.1 ${currencyUnit()}`, value: 'ceil_tenth' },
            ]"
          />
        </NFormItem>
        <NFormItem v-if="form.driver === 'acg_faka'" label="ACG 库存来源">
          <div class="w-full">
            <NSelect v-model:value="form.acgStockSource" aria-label="ACG 库存来源" :options="[{ label: '优先列表库存', value: 'catalog' }, { label: '逐件实时补查', value: 'live' }]" />
            <p class="mt-4px text-12px text-gray-500">默认采用列表中有效的非负总库存，缺失或无效时补查。总库存不代表各规格库存，购买前仍实时校验；列表库存不可靠的渠道可选逐件补查。</p>
          </div>
        </NFormItem>
        <NFormItem label="同步自动改价">
          <div>
            <NSpace align="center">
              <NSwitch v-model:value="form.auto_sync_price" />
              <span class="text-12px text-gray-400">关闭后保留本地价；开启后仍遵循固定覆盖价和手动改价保护</span>
            </NSpace>
            <div class="text-12px opacity-70">按商品已保存的定价规则同步。历史商品缺少规则时保留现价，可在导入商品中重新选择策略；手工商品价和规格价会受到保护。</div>
          </div>
        </NFormItem>
      </NForm>
      <template #footer>
        <NButton size="small" class="mr-8px" :disabled="saving" @click="showForm = false">取消</NButton>
        <NButton size="small" type="primary" :loading="saving" @click="submitForm">
          {{ editingId ? "保存" : "创建" }}
        </NButton>
      </template>
    </NModal>

    <!-- 定时计划 -->
    <NModal v-model:show="showSchedule" preset="card" title="定时同步计划" style="width: 620px; max-width: 96vw" content-style="max-height: 70vh; overflow-y: auto">
      <NAlert type="info" :bordered="false" class="mb-12px">商品列表中开启的自动上下架独立运行；关闭本页定时计划不会暂停它，请在商品列表暂停自动管理。</NAlert>
      <NAlert v-if="scheduleConn" :type="scheduleConn.rate_limit_until > Date.now() / 1000 ? 'warning' : 'info'" :show-icon="false" class="mb-12px">
        <div>低库存检查：{{ scheduleConn.low_stock_scanned_at ? new Date(scheduleConn.low_stock_scanned_at * 1000).toLocaleString() : '尚未运行' }}</div>
        <div>{{ scheduleConn.low_stock_message || '保存开启后在下一轮扫描开始检查，每分钟调度一次。' }}</div>
        <div v-if="scheduleConn.status !== 'active'">此货源已停用，自动检查暂停。</div>
      </NAlert>
      <!-- 执行状态（锚点来自连接行数据；下次 = 上次 + 间隔，窗口内生效） -->
      <div v-if="scheduleConn" class="mb-12px rounded-6px bg-gray-50 p-10px dark:bg-gray-800">
        <div class="mb-6px text-13px font-500">自动任务执行状态</div>
        <div class="flex flex-col gap-3px text-12px text-gray-600 dark:text-gray-300">
          <div v-for="s in scheduleStatus" :key="s.label" class="flex flex-wrap items-center gap-8px">
            <span class="w-70px shrink-0">{{ s.label }}</span>
            <NTag size="tiny" :type="s.on ? 'success' : 'default'" :bordered="false">{{ s.on ? "已启用" : "未启用" }}</NTag>
            <span>上次：{{ s.last }}</span>
            <span v-if="s.on" class="text-primary">下次：{{ s.next }}</span>
          </div>
        </div>
      </div>
      <NAlert type="info" :bordered="false" class="mb-12px">
        采集过快可能被上游封锁 IP：遇 429/WAF 拦截会自动降速并熔断冷却（界面列表可见倒计时），
        请求间隔为自适应下限。三类任务各自独立间隔，均在时间窗口内执行。保存后由系统每分钟检查到期自动派发。
      </NAlert>
      <NForm label-placement="left" label-width="130" :disabled="!canWrite() || scheduleSaving">
        <NFormItem label="低库存加速检查">
          <NSwitch v-model:value="schedule.low_stock.enabled" aria-label="低库存加速检查" />
        </NFormItem>
        <NFormItem label="库存不超过" :validation-status="lowStockError ? 'error' : undefined" :feedback="lowStockError">
          <NInputNumber v-model:value="schedule.low_stock.threshold" :min="1" :max="1000000" :precision="0" :input-props="{ 'aria-label': '加速检查库存阈值' }" class="w-full" />
        </NFormItem>
        <NFormItem label="检查间隔（分钟）">
          <NInputNumber v-model:value="schedule.low_stock.interval" :min="5" :max="1440" :precision="0" :input-props="{ 'aria-label': '低库存检查间隔' }" class="w-full" />
        </NFormItem>
        <NAlert type="info" :show-icon="false" class="mb-16px">
          对本货源已导入、仍由上游发货的规格全天检查，包含零库存；与下方采集、调价开关独立。查询失败会退避重试，上游限流会延后。新发现低库存后进入加速，不能代替下单时的实时校验。提醒阈值在「系统设置 → 货源」单独配置。
        </NAlert>
        <NFormItem label="启用常规同步">
          <NSwitch v-model:value="schedule.enabled" />
        </NFormItem>
        <NFormItem label="分页请求间隔(秒)">
          <NInputNumber v-model:value="schedule.request_delay" :min="0" :max="60" class="w-full" />
        </NFormItem>
        <NFormItem label="报价请求间隔(ms)">
          <NInputNumber v-model:value="schedule.quote_request_delay_ms" :min="100" :max="10000" :precision="0" class="w-full" :input-props="{ 'aria-label': '报价请求间隔（毫秒）' }" />
        </NFormItem>
        <p class="mb-16px text-12px">报价间隔作用于同步中的库存配置读取和逐规格报价，默认 500ms。上方分页间隔单位为秒，不能代替报价限速；库存补查使用下方独立参数。</p>
        <NAlert v-if="requestTimingError" type="warning" class="mb-16px" role="alert">{{ requestTimingError }}</NAlert>
        <NFormItem label="库存补查并发">
          <NInputNumber v-model:value="schedule.stock_concurrency" :min="1" :max="10" class="w-full" />
        </NFormItem>
        <NFormItem label="库存批次间隔(ms)">
          <NInputNumber v-model:value="schedule.stock_request_delay_ms" :min="0" :max="10000" class="w-full" />
        </NFormItem>
        <NFormItem label="采集商品">
          <NSpace align="center" class="w-full">
            <NSwitch v-model:value="schedule.collect.enabled" size="small" />
            <NInputNumber v-model:value="schedule.collect.interval" :min="5" size="small" class="w-100px" />
            <span class="text-12px">分钟</span>
            <NSelect
              v-model:value="schedule.collect.mode"
              size="small"
              class="w-110px"
              :options="[
                { label: '增量', value: 'incremental' },
                { label: '全量', value: 'full' },
              ]"
            />
          </NSpace>
        </NFormItem>
        <NFormItem label="同步价格">
          <NSpace align="center">
            <NSwitch v-model:value="schedule.price.enabled" size="small" />
            <NInputNumber v-model:value="schedule.price.interval" :min="5" size="small" class="w-100px" />
            <span class="text-12px">分钟</span>
          </NSpace>
        </NFormItem>
        <NFormItem label="同步上下架/库存">
          <NSpace align="center">
            <NSwitch v-model:value="schedule.status.enabled" size="small" />
            <NInputNumber v-model:value="schedule.status.interval" :min="5" size="small" class="w-100px" />
            <span class="text-12px">分钟</span>
          </NSpace>
        </NFormItem>
        <NFormItem label="执行时间窗">
          <NInput v-model:value="schedule.collect.windows" placeholder="如 01:00-05:00, 22:00-06:00（空=全天）" />
        </NFormItem>
      </NForm>
      <template #footer>
        <NButton size="small" class="mr-8px" @click="showSchedule = false">取消</NButton>
        <NButton size="small" type="primary" :loading="scheduleSaving" :disabled="!canWrite() || !!lowStockError || !!requestTimingError" @click="submitSchedule">保存计划</NButton>
      </template>
    </NModal>

    <!-- 交互式导入 -->
    <ImportModal v-if="showImport" v-model:show="showImport" :connection="importConn" @imported="load" @task-created="id => { openTasks(importConn.id); selectedImportTask = id; }" />

    <NDrawer v-model:show="showMappings" width="min(760px, 100%)">
      <NDrawerContent :title="`商品映射 · ${mappingConnection.name}`" closable>
        <p class="mb-12px text-13px text-gray-500">删除渠道前需解除映射。在售或启用自动上架的关联商品需先下架并关闭自动上架。</p>
        <NAlert v-if="mappingLoadFailed" type="error" class="mb-12px">
          映射读取失败 <NButton size="tiny" @click="loadMappings(mappingPage)">重试</NButton>
        </NAlert>
        <NDataTable
          remote
          :columns="mappingColumns"
          :data="mappings"
          :loading="mappingsLoading"
          :row-key="row => row.id"
          :scroll-x="520"
          :pagination="{ page: mappingPage, pageSize: mappingPageSize, itemCount: mappingTotal, onUpdatePage: loadMappings }"
        />
      </NDrawerContent>
    </NDrawer>

    <!-- 同步任务抽屉：桌面端加宽到 960 让全列一屏可见；小屏回退 100%，窄屏内部横向滚动 -->
    <NDrawer v-model:show="showTasks" width="min(960px, 100%)">
      <NDrawerContent :title="selectedImportTask ? '商品导入进度' : '同步任务'" closable>
        <template v-if="selectedImportTask">
          <NButton class="mb-16px" size="small" @click="selectedImportTask = 0">返回任务列表</NButton>
          <ImportTaskProgress :task-id="selectedImportTask" @changed="loadTasks" @configure="() => { const conn = connections.find((r: any) => Number(r.id) === Number(tasksConn)); if (conn) { showTasks = false; openEdit(conn); } }" />
        </template>
        <NDataTable v-else
          :max-height="540"
          size="small"
          :data="tasks"
          :loading="tasksLoading"
          :columns="taskColumns"
          :scroll-x="840"
        />
      </NDrawerContent>
    </NDrawer>
  </div>
</template>
