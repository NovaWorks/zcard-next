<script setup lang="ts">
import UpstreamSource from "@/components/common/upstream-source.vue";
import { request as shippingRequest } from "@/service/request";
import { countryOptions, type RegionData } from "../../../../packages/shipping";
const shippingRegions = ref<RegionData>({});
onMounted(async () => {
  const r = await shippingRequest<{ data_json: string }>({
    url: "/api/v1/storefront/shipping/regions",
  });
  if (r.data)
    try {
      shippingRegions.value = JSON.parse(r.data.data_json);
    } catch {}
});
/**
 * 商品管理（/ 前端面，2026-08-17 表单补全）：
 * 全字段表单（分类/描述/封面+图集 media 上传/排序/上下架三态/发货模式/库存显示/积分价）
 * + SKU 规格管理子表格 + 下单控件配置（独立弹窗）。
 */
import ListingManagement from "./components/listing-management.vue";
import ProductExtensions from "@/components/plugin/product-extensions.vue";
import { $t } from "@/locales";
import { ref, reactive, computed, onMounted, onBeforeUnmount, h, watch } from "vue";
import { onBeforeRouteLeave, useRoute, useRouter } from "vue-router";
import { NButton, NTag, NSpace, NPopconfirm, NInputNumber, NPopover, NDropdown } from "naive-ui";
import type { DataTableColumns } from "naive-ui";
import {
  fetchProducts,
  createSupplySyncTask,
  fetchSupplySyncTask,
  setProductLock,
  fetchProduct,
  createProduct,
  updateProduct,
  deleteProduct,
  batchUpdateProductStatus,
  batchUpdateProductCategory,
  batchUpdateProductSort,
  fetchCategories,
  fetchSupplyConnectionOptions,
} from "@/service/api";
import { formatMoney, centsToYuan, currencyUnit, yuanToFen } from "@/utils/money";
import { checkAuth } from "@/directives";
import { useAppStore } from "@/store/modules/app";
import MediaField from "@/components/common/media-picker/media-field.vue";
import RichEditor from "@/components/common/rich-editor/index.vue";
import TablePager from "@/components/common/table-pager.vue";
import FilterTabs from "@/components/common/filter-tabs.vue";
import ClassifyProducts from "./components/classify-products.vue";
import DeliverySources from "./components/delivery-sources.vue";
import SkuPanel from "./components/sku-panel.vue";
import ControlPanel from "./components/control-panel.vue";
import CategoryModal from "./components/category-modal.vue";
import CategoryIcon from "@/components/common/category-icon.vue";
import ReviewsDrawer from "./components/reviews-drawer.vue";
import DeleteProductModal from "./components/delete-product-modal.vue";
import BatchContentModal from "./components/batch-content-modal.vue";
import CategoryPlacements from "./components/category-placements.vue";

const deleteTarget = ref<{ id: number; name: string } | null>(null);

defineOptions({ name: "ProductManagement" });

const route = useRoute();
const router = useRouter();
const appStore = useAppStore();

const loading = ref(false);
const saving = ref(false);
const showCreate = ref(false);
const categoryCollapsed = ref(window.innerWidth < 1024);
const advancedFilters = ref(false);
const advancedFilterCount = computed(() => [
  supplyFilter.value !== null, lockFilter.value !== null, autoListingFilter.value !== null, restockedOnly.value,
].filter(Boolean).length);
const skuPanel = ref<InstanceType<typeof SkuPanel> | null>(null);
const pluginPanel = ref<InstanceType<typeof ProductExtensions> | null>(null);
const editingId = ref(0);
const copying = ref(false);
const copySourceId = ref(0);
const copySKUs = computed(() => checkAuth("catalog:sku_read") && checkAuth("catalog:sku_write"));
const copyControls = computed(() => checkAuth("catalog:control_read") && checkAuth("catalog:control_write"));
const openingProduct = ref(false);
const deliveryProduct = ref<any>(null);
const showDeliverySources = ref(false);
function openDeliverySources(row: any) {
  deliveryProduct.value = row;
  showDeliverySources.value = true;
}
async function deliverySaved() {
  loadList();
  independentlySaved.value = true;
  if (editingId.value === deliveryProduct.value?.id) {
    const { data } = await fetchProduct(editingId.value);
    if (data) {
      formData.fulfillment_mode = (data as any).fulfillment_mode || "auto";
      editingProduct.value = data;
      await skuPanel.value?.refreshDeliveryModes();
    }
  }
}
const editingProduct = ref<any>(null);
const acgProduct = computed(() => editingProduct.value?.upstream_source?.driver === "acg_faka");
const editorLocked = computed(() => !!editingProduct.value?.is_locked);
const lockFilter = ref<string | null>(null);
const showPlacements = ref(false);
const batchReport = ref("");
const batchFailures = ref<string[]>([]);
const lockBusy = ref<number | null>(null);
const pageLockedCount = computed(() => products.value.filter((p) => p.is_locked).length);
const selectedCategoryName = computed(
  () => categories.value.find((c) => c.id === categoryFilter.value)?.name || "当前分类",
);
async function changeLock(row: any) {
  if (lockBusy.value !== null) return;
  const next = !row.is_locked;
  window.$dialog?.warning({
    title: next ? "锁定商品？" : "解锁商品？",
    content: next
      ? `「${row.name}」锁定后不能修改或删除，批量操作及上游资料、价格、上下架同步会自动跳过。正常订单履约不受影响。`
      : `「${row.name}」将恢复编辑，并按原有规则参与后续上游同步。`,
    positiveText: next ? "锁定商品" : "解锁商品",
    negativeText: "取消",
    onPositiveClick: async () => {
      lockBusy.value = row.id;
      try {
        const { data, error } = await setProductLock(row.id, next, Number(row.lock_version || 0));
        if (error || !data) {
          await loadList();
          return false;
        }
        checkedKeys.value = checkedKeys.value.filter((id) => id !== row.id);
        if (editingId.value === row.id) {
          editingProduct.value = { ...editingProduct.value, ...data };
        }
        window.$message?.success(next ? "商品已锁定，批量操作将自动跳过" : "商品已解锁");
        await loadList();
      } finally {
        lockBusy.value = null;
      }
    },
  });
}

const controlPanel = ref<InstanceType<typeof ControlPanel> | null>(null);
const initialProduct = ref("");
const independentlySaved = ref(false);
const editorBusy = computed(
  () => saving.value || !!skuPanel.value?.saving || !!controlPanel.value?.saving || !!pluginPanel.value?.saving,
);
const hasUnsaved = computed(
  () =>
    !!initialProduct.value &&
    (JSON.stringify(buildPayload()) !== initialProduct.value ||
      !!skuPanel.value?.hasPending ||
      !!controlPanel.value?.hasPending ||
      !!pluginPanel.value?.hasPending),
);
let discardPrompt: Promise<boolean> | undefined;
function confirmDiscard(): Promise<boolean> {
  if (!hasUnsaved.value) return Promise.resolve(true);
  if (discardPrompt) return discardPrompt;
  discardPrompt = new Promise<boolean>((resolve) => {
    const dialog = window.$dialog;
    if (!dialog) {
      resolve(false);
      return;
    }
    dialog.warning({
      title: "放弃未保存修改？",
      content: independentlySaved.value
        ? "关闭将放弃尚未保存的内容。已单独保存或删除的规格、控件仍然生效。"
        : "本次尚未保存的商品、规格及控件输入将被放弃。",
      positiveText: "放弃修改",
      negativeText: "继续编辑",
      maskClosable: false,
      onPositiveClick: () => resolve(true),
      onNegativeClick: () => resolve(false),
      onClose: () => resolve(false),
      onEsc: () => resolve(false),
    });
  }).finally(() => {
    discardPrompt = undefined;
  });
  return discardPrompt;
}
async function requestClose() {
  if (editorBusy.value) return;
  if (await confirmDiscard()) showCreate.value = false;
}
function afterEditorLeave() {
  if (!showCreate.value) resetForm();
}
onBeforeRouteLeave(async () => {
  if (!showCreate.value) return true;
  if (editorBusy.value) {
    window.$message?.warning("正在保存，请稍后离开");
    return false;
  }
  if (!(await confirmDiscard())) return false;
  showCreate.value = false;
  resetForm();
  return true;
});
function beforeUnload(event: BeforeUnloadEvent) {
  if ((showCreate.value && (hasUnsaved.value || editorBusy.value)) || sortDraftCount.value || sortSaving.value) {
    event.preventDefault();
    event.returnValue = "";
  }
}
onMounted(() => window.addEventListener("beforeunload", beforeUnload));
onBeforeUnmount(() => window.removeEventListener("beforeunload", beforeUnload));
const showListing = ref(false);
const listingIds = ref<number[]>([]);
const listingFilter = ref<Record<string, unknown>>({});
const listingAction = ref("enable");
const listingScope = ref("");
const inventoryFilter = ref("");
const restockedOnly = ref(false);
const autoListingFilter = ref<string | null>(null);
const inventoryTabs = [
  { label: "全部", value: "" },
  { label: "有库存", value: "available" },
  { label: "库存告急", value: "low" },
  { label: "无库存", value: "empty" },
  { label: "待确认", value: "unknown" },
];
function currentFilters() {
  return {
    keyword: keyword.value || undefined,
    is_locked: lockFilter.value === null ? undefined : lockFilter.value === "locked",
    status: statusFilter.value || undefined,
    inventory: inventoryFilter.value || undefined,
    restocked_only: restockedOnly.value || undefined,
    auto_listing:
      autoListingFilter.value === null ? undefined : autoListingFilter.value === "enabled",
    category_id: categoryFilter.value || undefined,
    upstream_source_id: (supplyFilter.value ?? 0) > 0 ? supplyFilter.value! : undefined,
    local_only: supplyFilter.value === 0 || undefined,
  };
}
function openListing(ids: number[] = [], action = "enable") {
  listingIds.value = [...ids];
  listingAction.value = action;
  listingFilter.value = { ...currentFilters() };
  listingScope.value = ids.length
    ? `已选 ${ids.length} 件商品`
    : `当前全部筛选结果（${total.value} 件，包含其他页）`;
  showListing.value = true;
}
function listingSaved() {
  checkedKeys.value = [];
  void loadList();
}
function showRestocked() {
  const next = !restockedOnly.value;
  if (next) {
    statusFilter.value = -1;
    inventoryFilter.value = "available";
  }
  restockedOnly.value = next;
  onSearch();
}

const checkingStock = ref(false);
const stockCheckMessage = ref("");
let stockCheckTimer: ReturnType<typeof setTimeout> | undefined;
let stockCheckSequence = 0;
async function checkChannelStock() {
  if (!supplyFilter.value || checkingStock.value) return;
  checkingStock.value = true;
  stockCheckMessage.value = "正在创建后台检查任务…";
  const seq = ++stockCheckSequence;
  const r = await createSupplySyncTask({
    connection_id: supplyFilter.value,
    scope: "listing",
    mode: "full",
  });
  if (seq !== stockCheckSequence) return;
  if (r.error) {
    checkingStock.value = false;
    stockCheckMessage.value = "检查任务未能启动，请到货源任务列表查看是否已有任务运行。";
    return;
  }
  const task = (r.data as any)?.task || r.data;
  const id = (task as any)?.id;
  if (!id) {
    checkingStock.value = false;
    stockCheckMessage.value = "任务已提交，请在货源任务列表查看进度。";
    return;
  }
  const poll = async () => {
    if (seq !== stockCheckSequence) return;
    const x = await fetchSupplySyncTask(id);
    if (seq !== stockCheckSequence) return;
    const t = (x.data as any)?.task || x.data;
    if (x.error) {
      checkingStock.value = false;
      stockCheckMessage.value = `任务 #${id} 在后台继续，可到货源任务列表查看。`;
      return;
    }
    stockCheckMessage.value = `库存与补货检查 #${id} · ${t?.processed || 0} 件已处理。仅自动管理商品会按规则修改上下架，其他商品只更新库存信息。`;
    if (["done", "failed", "canceled"].includes(t?.status)) {
      checkingStock.value = false;
      stockCheckMessage.value = `检查 #${id} ${t.status === "done" ? "已完成" : "有未完成项，请到货源任务列表查看"}；已刷新列表。`;
      void loadList();
      return;
    }
    stockCheckTimer = setTimeout(poll, 3000);
  };
  void poll();
}
onBeforeUnmount(() => {
  stockCheckSequence++;
  clearTimeout(stockCheckTimer);
});
const keyword = ref("");
const products = ref<any[]>([]);
const categories = ref<any[]>([]);
const supplyConnections = ref<any[]>([]);
const total = ref(0);
const page = ref(1);
const pageSize = ref(20);

// 快捷筛选卡片（后端 status 口径：0=全部 1=上架 2=隐藏 -1=仅下架；low_stock=库存告急）
const statusFilter = ref<number>(0);
watch(
  [statusFilter, inventoryFilter],
  () => {
    if (restockedOnly.value && (statusFilter.value !== -1 || inventoryFilter.value !== "available"))
      restockedOnly.value = false;
  },
  { flush: "sync" },
);
const categoryFilter = ref<number | null>(null); // 分类筛选（null=全部）
const supplyFilter = ref<number | null>(null); // 渠道筛选（null=全部 0=自营 >0=渠道ID）
const statusTabs = [
  { label: "全部", value: 0, type: "default" as const },
  { label: "已上架", value: 1, type: "success" as const },
  { label: "已隐藏", value: 2, type: "warning" as const },
  { label: "已下架", value: -1, type: "error" as const },
];

// 列表多选（批量上下架）
const showReviews = ref(false);
const reviewProduct = ref<any>(null);

function openReviews(row: any) {
  reviewProduct.value = row;
  showReviews.value = true;
}

const checkedKeys = ref<number[]>([]);
const showBatchContent = ref(false);
const batchContentIDs = ref<number[]>([]);
const batchContentCategory = ref<number | null>(null);
const offPageSelected = computed(
  () => checkedKeys.value.filter((id) => !products.value.some((p) => p.id === id)).length,
);
const contentProtection = ref({ cover: false, description: false });
watch(
  [
    keyword,
    categoryFilter,
    supplyFilter,
    statusFilter,
    lockFilter,
    inventoryFilter,
    restockedOnly,
    autoListingFilter,
  ],
  () => {
    checkedKeys.value = [];
  },
  { flush: "sync" },
);
function updateCheckedKeys(keys: Array<string | number>) {
  if (loading.value) return;
  const pageIDs = new Set(products.value.map((p) => p.id));
  checkedKeys.value = [
    ...new Set([
      ...checkedKeys.value.filter((id) => !pageIDs.has(id)),
      ...keys.map(Number),
    ]),
  ];
}
function openBatchContent() {
  batchContentIDs.value = [...checkedKeys.value];
  batchContentCategory.value = categoryFilter.value;
  showBatchContent.value = true;
}
function contentSaved() {
  checkedKeys.value = [];
  loadList();
}

// 排序草稿跨页保留，统一提交；使用专用接口，避免商品全量更新覆盖其他字段。
const sortDrafts = ref<Record<number, { id: number; sort: number | null; expected_sort: number }>>({});
const sortSaving = ref(false);
const sortError = ref("");
const sortDraftCount = computed(() => Object.keys(sortDrafts.value).length);
const sortOffPageCount = computed(
  () => Object.values(sortDrafts.value).filter((item) => !products.value.some((p) => p.id === item.id)).length,
);
const sortInvalid = computed(() => Object.values(sortDrafts.value).some(
  (item) => item.sort === null || !Number.isInteger(item.sort) || item.sort < 0 || item.sort > 2147483647,
));
function editSort(row: any, value: number | null) {
  if (sortSaving.value || row.is_locked || !checkAuth("catalog:write")) return;
  const original = sortDrafts.value[row.id]?.expected_sort ?? Number(row.sort || 0);
  if (value === original) {
    delete sortDrafts.value[row.id];
  } else {
    if (!sortDrafts.value[row.id] && sortDraftCount.value >= 1000) {
      window.$message?.warning("每次最多调整 1000 件商品，请先保存当前排序");
      return;
    }
    sortDrafts.value[row.id] = { id: row.id, sort: value, expected_sort: original };
  }
  sortError.value = "";
}
function resetSortDrafts() {
  sortDrafts.value = {};
  sortError.value = "";
}
async function saveSort() {
  if (!sortDraftCount.value || sortSaving.value || sortInvalid.value || !checkAuth("catalog:write")) return;
  sortSaving.value = true;
  sortError.value = "";
  try {
    const items = Object.values(sortDrafts.value).map((item) => ({ ...item, sort: item.sort! }));
    const { data, error } = await batchUpdateProductSort(items);
    if (error || !data) {
      sortError.value = (error as any)?.response?.data?.message || "排序保存未成功，修改已保留，请重试。";
      return;
    }
    resetSortDrafts();
    batchReport.value = `已保存 ${data.updated || 0} 件商品的排序，跳过锁定商品 ${data.skipped_locked || 0} 件`;
    batchFailures.value = [];
    window.$message?.success(batchReport.value);
    await loadList();
  } finally {
    sortSaving.value = false;
  }
}
onBeforeRouteLeave(async () => {
  if (sortSaving.value) {
    window.$message?.warning("正在保存排序，请稍后离开");
    return false;
  }
  if (!sortDraftCount.value) return true;
  return new Promise<boolean>((resolve) => {
    if (!window.$dialog) return resolve(false);
    window.$dialog.warning({
      title: "放弃未保存的排序？",
      content: `还有 ${sortDraftCount.value} 件商品的排序尚未保存。`,
      positiveText: "放弃修改",
      negativeText: "继续编辑",
      onPositiveClick: () => {
        resetSortDrafts();
        resolve(true);
      },
      onNegativeClick: () => resolve(false),
      onClose: () => resolve(false),
      onEsc: () => resolve(false),
    });
  });
});

// ── 单元格价格编辑（售价/成本）：铅笔图标 → 气泡输入（大厂轻量编辑模式）──
// 金额纯文本居中展示；点笔弹 NPopover（受控显隐），气泡内输入金额 → 确定/Enter 保存、Esc 关闭。
const cellDraft = reactive<Record<string, number>>({});
const cellPopover = reactive<Record<string, boolean>>({}); // 受控气泡显隐

function draftKey(row: any, field: "price" | "cost") {
  return `${row.id}:${field}`;
}

async function commitCellEdit(row: any, field: "price" | "cost") {
  if (row.is_locked) return;
  const key = draftKey(row, field);
  const draft = cellDraft[key];
  cellPopover[key] = false; // 无论成败先收气泡
  if (draft === undefined) return; // 未输入
  cellDraft[key] = undefined as any; // 清草稿防连发
  const centsKey = field === "price" ? "price_cents" : "factory_price_cents";
  const current = row[centsKey] || 0;
  if (field === "price" && draft <= 0) {
    window.$message?.warning("售价必须大于 0");
    return;
  }
  if (yuanToFen(draft) === current) return; // 值未变
  const payload: Record<string, any> = {
    // 携带行内既有字段（服务端 PUT 全量语义——防零值覆盖积分价等）
    factory_price_cents: row.factory_price_cents || 0,
    points_required: row.points_required || 0,
    status: row.status,
    sort: row.sort || 0,
    stock_visible: row.stock_visible !== false,
    delivery_mode: row.delivery_mode || "",
    is_recommend: !!row.is_recommend,
  };
  payload[centsKey] = yuanToFen(draft);
  const { error } = await updateProduct(row.id, payload);
  if (!error) {
    window.$message?.success(`「${row.name}」${field === "price" ? "售价" : "成本"}已更新`);
    loadList();
  }
}

// 推荐开关（列表快速设置）：同改价套路——携带行内既有字段防全量语义清零
// （status/sort/factory_price/points_required/stock_visible 在服务端恒写入，缺省即被置零）
async function toggleRecommend(row: any) {
  if (row.is_locked) return;
  const v = !row.is_recommend;
  const payload: Record<string, any> = {
    factory_price_cents: row.factory_price_cents || 0,
    points_required: row.points_required || 0,
    status: row.status,
    sort: row.sort || 0,
    stock_visible: row.stock_visible !== false,
    delivery_mode: row.delivery_mode || "",
    is_recommend: v,
  };
  const { error } = await updateProduct(row.id, payload);
  if (!error) {
    window.$message?.success(`「${row.name}」已${v ? "设为首页推荐" : "取消推荐"}`);
    loadList();
  }
}

// priceLine 单条价格行：金额文本 + 铅笔（点击弹气泡输入改价）
function priceLine(row: any, field: "price" | "cost") {
  const centsKey = field === "price" ? "price_cents" : "factory_price_cents";
  const cents = row[centsKey] || 0;
  const key = draftKey(row, field);
  const label = field === "price" ? "售价" : "成本";
  return h("div", { class: "money-cell group inline-flex items-center gap-4px" }, [
    h("span", {}, cents ? formatMoney(cents) : "-"),
    // 改价铅笔仅 catalog:write 可见（渲染函数内求值，权限变更后随表格重渲染生效）
    checkAuth("catalog:write") && !row.is_locked
      ? h(
          NPopover,
          {
            show: !!cellPopover[key],
            placement: "left",
            trigger: "click", // click 触发：点外部/再点铅笔 → onUpdateShow(false) 自动收起
            onUpdateShow: (v: boolean) => {
              cellPopover[key] = v;
              if (v) cellDraft[key] = cents ? Number(centsToYuan(cents)) : 0; // 开气泡带入当前值
            },
          },
          {
            trigger: () =>
              h(
                "span",
                {
                  class:
                    "cursor-pointer text-12px text-gray-400 transition-colors hover:text-primary",
                  title: `修改${label}`,
                },
                "✎",
              ),
            default: () =>
              h("div", { class: "flex items-center gap-8px" }, [
                h("span", { class: "text-13px whitespace-nowrap" }, `${label}(${currencyUnit()})`),
                h(NInputNumber, {
                  value: cellDraft[key] ?? 0,
                  size: "small",
                  min: field === "price" ? 0.01 : 0,
                  precision: 2,
                  showButton: false,
                  placeholder: label,
                  style: "width: 110px",
                  autofocus: true,
                  inputProps: {
                    onKeyup: (e: KeyboardEvent) => {
                      if (e.key === "Enter") commitCellEdit(row, field);
                      else if (e.key === "Escape") {
                        cellDraft[key] = undefined as any;
                        cellPopover[key] = false;
                      }
                    },
                  },
                  onUpdateValue: (v: number | null) => {
                    cellDraft[key] = v ?? 0;
                  },
                }),
                h(
                  NButton,
                  { size: "small", type: "primary", onClick: () => commitCellEdit(row, field) },
                  { default: () => "确定" },
                ),
              ]),
          },
        )
      : null,
  ]);
}

// priceCell 价格块：售价/成本/加价三行合一（标签与数值紧邻，行内铅笔气泡改价）
function priceCell(row: any) {
 if(row.product_kind=== "sms_channel") return h("span",{class:"text-primary"},"商品页实时选价");
 if(row.product_kind=== "social_service") return h("span",{class:"text-primary"},"商品页动态报价");
  const price = row.price_cents || 0;
  const cost = row.factory_price_cents || 0;
  // (售价 − 成本) / 成本（成本基准；成本 0 无法计算）
  const markup = cost > 0 && price > 0 ? Math.round(((price - cost) / cost) * 100) : null;
  // 行结构：灰标签(定宽对齐) + 数值紧邻其后（大厂 definition-list 式，不两端撑开）
  const line = (label: string, value: any) =>
    h("div", { class: "flex items-center gap-6px leading-20px" }, [
      h("span", { class: "w-30px shrink-0 text-12px text-gray-400" }, label),
      value,
    ]);
  return h("div", { class: "flex flex-col gap-2px" }, [
    line("售价", priceLine(row, "price")),
    line("成本", h("span", { class: "inline-flex items-center gap-6px" }, [
      priceLine(row, "cost"),
      markup === null ? null : h(
            NTag,
            { size: "tiny", title: "毛利（成本基准）", bordered: false, type: markup >= 0 ? "success" : "error" },
            { default: () => `${markup >= 0 ? "+" : ""}${markup}%` },
          ),
    ])),
  ]);
}

// statsCell 库存/已售块：两行，标签定宽 + 数值紧邻（与价格块视觉一致）
function statsCell(row: any) {
 if(row.product_kind === "sms_channel")return h("span",{},"按选项库存");
  const stock =
    row.stock ?? (row.stock_status === "unknown" || row.stock_status === "stale" ? -2 : 0); // -1 = 不限（链接/兑换码类不入卡池；代发上游无限）
  const sold = row.sold_count ?? 0;
  const line = (label: string, value: any) =>
    h("div", { class: "flex items-center gap-6px leading-20px" }, [
      h("span", { class: "w-30px shrink-0 text-12px text-gray-400" }, label),
      value,
    ]);
  // 预警按后台阈值和实际规格计算，不能用商品合计掩盖缺货规格。
  const stockNode =
    (row.product_property || row.goods_type) === "physical" && row.track_inventory === false
      ? h("span", {}, "不管理库存")
      : row.stock_status === "stale"
      ? h(
          "span",
          {
            class: "text-12px",
            title: `上次同步：${row.stock_checked_at ? new Date(row.stock_checked_at * 1000).toLocaleString() : "未知"}。仅供参考，买家进入详情时重新查询。`,
          },
          row.stock_reference === -1 ? "上次不限" : `参考 ${row.stock_reference ?? 0} 件`,
        )
      : stock < -1
        ? h(
            "span",
            {
              class: "text-12px",
              title: "上游暂未返回库存，可到货源渠道执行同步；买家进入商品详情时会重新查询。",
            },
            "上游未返回",
          )
        : stock === -1
          ? h("span", {}, "不限")
          : stock <= 0
            ? h("span", { class: "font-medium text-red-500" }, "0 件")
            : h("span", { class: row.low_stock_message ? "text-orange-500" : "" }, `${stock} 件`);
  return h("div", { class: "flex flex-col gap-2px py-2px" }, [
    line("库存", stockNode),
    line("已售", h("span", {}, `${sold} 件`)),
    row.low_stock_message
      ? h(
          "span",
          { class: "text-12px text-orange-500 max-w-180px truncate", title: row.low_stock_message },
          `预警：${row.low_stock_message}`,
        )
      : null,
  ]);
}

// 分类管理弹窗态
const showCategory = ref(false);

// 分步表单（大厂发布商品模式：基础 → 价格库存 → 商品描述 → 规格与控件 → 高级设置）
const step = ref(1);
const specsVisited = ref(false);
// 末尾追加“插件扩展”步骤；前面的步骤数随商品形态变化
const pluginStep = computed(() => (formData.product_kind === "social_service" ? 3 : formData.product_property === "physical" ? 4 : 5) + 1);
const stepCount = pluginStep;

const formData = reactive({
 product_kind:"standard",
  name: "",
  category_id: null as number | null,
  description: "",
  cover: [] as string[],
  images: [] as string[],
  price_yuan: 0,
  factory_price_yuan: 0,
  points_required: 0,
  product_property: "virtual" as "virtual" | "physical",
  track_inventory: true,
  sales_visible: true,
  shipping_mode: "free",
  shipping_fee_yuan: 0,
  shipping_countries: [] as string[],
  physical_stock: 0,
  stock_type: "card",
  fulfillment_mode: "auto",
  manual_stock: -1,
  direct_content: "",
  acg_whole_delivery: false,
  delivery_mode: "status",
  stock_visible: true,
  dedup: true,
  sort: 0,
  status: 1,
  is_recommend: false,
});
const isSocialProduct = computed(() => formData.product_kind === "social_service");
const isDynamicProduct = computed(() => isSocialProduct.value || formData.product_kind === "sms_channel");
const directContentSet = ref(false); // 编辑时已配置直发内容（不回显明文，留空=不变）
const savedInventoryTracked = computed(() => editingProduct.value?.track_inventory !== false);
const inventoryModePending = computed(() =>
  !!editingId.value && formData.product_property === "physical" &&
  formData.track_inventory !== savedInventoryTracked.value,
);
watch(stepCount, (count) => { if (step.value > count) step.value = count; });
watch([showCreate, step, isDynamicProduct], ([open, currentStep, dynamic]) => {
  if (!open) specsVisited.value = false;
  else if (currentStep === 4 && !dynamic) specsVisited.value = true;
});

const stockTypeOptions = [
  { label: "卡密（一卡一卖，导入卡池发货）", value: "card" },
  { label: "链接（直发 · 同一链接反复卖，如网盘资源）", value: "url" },
  { label: "兑换码（直发 · 同一码反复卖，如口令/激活指引）", value: "code" },
];
const deliveryModeOptions = [
  { label: "标记发货（卡密保留）", value: "status" },
  { label: "即删发货（发出即删）", value: "delete" },
];

// 分类树（NTreeSelect 层级数据：label/key/children，无限深度——parent_id 建链）
const categoryTreeOptions = computed(() => {
  const map = new Map<number, any>();
  for (const c of categories.value)
    map.set(c.id, {
      label: c.name,
      key: c.id,
      icon: c.icon,
      parent_id: c.parent_id || 0,
      children: [],
    });
  const roots: any[] = [];
  for (const node of map.values()) {
    const parent = map.get(node.parent_id);
    if (parent) parent.children.push(node);
    else roots.push(node);
  }
  return roots;
});

function stepPrev() {
  if (step.value > 1) step.value -= 1;
}

// 分步守卫：离开「基础信息」须有名称；离开「价格库存」须有售价
function stepNext() {
  if (step.value === 1 && !formData.name.trim()) {
    window.$message?.warning("请先填写商品名称");
    return;
  }
  if (step.value === 2 && (!isDynamicProduct.value && formData.price_yuan <= 0)) {
    window.$message?.warning("请先填写有效售价");
    return;
  }
  if (step.value < stepCount.value) step.value += 1;
}

const columns = computed<DataTableColumns<any>>(() => [
  { type: "selection" },
  { title: "ID", key: "id", width: 56 },
  {
    title: "排序",
    key: "sort",
    width: 104,
    render: (row) => !checkAuth("catalog:write")
      ? String(row.sort || 0)
      : h(NInputNumber, {
          value: sortDrafts.value[row.id] ? sortDrafts.value[row.id].sort : Number(row.sort || 0),
          size: "small",
          min: 0,
          max: 2147483647,
          updateValueOnInput: true,
          showButton: false,
          disabled: row.is_locked || sortSaving.value || loading.value,
          status: sortDrafts.value[row.id] ? "warning" : undefined,
          title: row.is_locked ? "商品已锁定，请先解锁后修改排序" : "商城综合排序生效，分类置顶优先；修改后点击保存排序",
          inputProps: { "aria-label": `商品 ${row.name} 的排序` },
          "onUpdate:value": (value: number | null) => editSort(row, value),
        }),
  },
  {
    title: "封面",
    key: "cover",
    width: 72,
    render: (row) => {
      const canEdit = checkAuth("catalog:write");
      const label = row.cover ? "更换封面" : "补封面";
      return h(
        canEdit ? "button" : "div",
        {
          ...(canEdit ? {
            type: "button",
            disabled: row.is_locked,
            onClick: () => handleEdit(row, 3),
            "aria-label": `${label}：${row.name}`,
          } : {}),
          title: canEdit ? row.is_locked ? "商品已锁定，请先解锁后修改封面" : label : "商品封面",
          class: "block h-44px w-44px rounded-4px p-0 disabled:cursor-not-allowed disabled:opacity-60",
        },
        row.cover
        ? h("img", { src: row.cover, alt: `${row.name}封面`, class: "h-44px w-44px rounded-4px object-cover" })
        : // 暂无主图占位（大厂缩略图占位惯例：浅灰底 + 相机 SVG + 提示文案）
          h(
            "div",
            {
              class:
                "flex h-44px w-44px flex-col items-center justify-center gap-2px rounded-4px border border-dashed border-gray-300 bg-gray-50 dark:border-gray-600 dark:bg-gray-800",
            },
            [
              h(
                "svg",
                {
                  viewBox: "0 0 24 24",
                  width: "14",
                  height: "14",
                  fill: "none",
                  stroke: "currentColor",
                  "stroke-width": "1.5",
                },
                [
                  h("path", {
                    d: "M3 8.5A2.5 2.5 0 0 1 5.5 6h1.2a2 2 0 0 0 1.7-1l.5-.8A2 2 0 0 1 10.6 3h2.8a2 2 0 0 1 1.7 1.2l.5.8a2 2 0 0 0 1.7 1h1.2A2.5 2.5 0 0 1 21 8.5v8A2.5 2.5 0 0 1 18.5 19h-13A2.5 2.5 0 0 1 3 16.5v-8Z",
                    "stroke-linejoin": "round",
                  }),
                  h("circle", { cx: "12", cy: "12.5", r: "3.2" }),
                ],
              ),
              h("span", { class: "text-11px leading-12px text-gray-500" }, canEdit ? "补封面" : "暂无封面"),
            ],
          ),
      );
    },
  },
  {
    title: "商品名",
    key: "name",
    minWidth: 140,
    render: (row) =>
      h("div", { class: "flex flex-col gap-4px" }, [
        h("span", { class: "line-clamp-2 break-all", title: row.name }, row.name),
        row.is_locked
          ? h(
              NTag,
              { size: "small", bordered: false },
              { default: () => "已锁定 · 编辑和同步受保护" },
            )
          : null,
        row.is_recommend
          ? h(
              NTag,
              { size: "small", type: "warning", bordered: false },
              { default: () => "首页推荐" },
            )
          : null,
      ]),
  },
  {
    title: "分类",
    key: "category_id",
    width: 84,
    ellipsis: { tooltip: true },
    render: (row) => categories.value.find((c: any) => c.id === row.category_id)?.name || "-",
  },
  {
    // 售价、成本分两行；加价比例紧邻成本，保留行内改价入口。
    title: "价格",
    key: "pricing",
    width: 188,
    render: (row) => priceCell(row),
  },
  {
    // 库存/已售块（与价格块同风格）：卡密类=可用数（0 红）；链接/兑换码类=不限
    title: "库存 / 已售",
    key: "stats",
    width: 112,
    render: (row) => statsCell(row),
  },
  {
    title: "货源",
    key: "upstream_source_id",
    width: 220,
    render: (row) => row.upstream_source_id ? h(UpstreamSource, { source: row.upstream_source, compact: true }) : "自营",
  },
  {
    title: "类型",
    key: "stock_type",
    width: 64,
    render: (row) => {
      if ((row.product_property || row.goods_type) === "physical") return "实体";
      if (row.product_kind === "sms_channel") return "接码";
      if (row.fulfillment_mode === "manual") return "人工服务";
      const map: Record<string, string> = { card: "卡密", url: "链接", code: "兑换码" };
      return map[row.stock_type] || row.stock_type;
    },
  },
  {
    title: "自动管理 / 原因",
    key: "auto_listing",
    width: 230,
    render: (row) =>
      h("div", { class: "flex flex-col gap-4px" }, [
        h(
          NButton,
          {
            size: "small",
            text: true,
            type: row.auto_listing ? "primary" : "default",
            disabled: row.is_locked || !checkAuth("catalog:write"),
            onClick: () => openListing([row.id], row.auto_listing ? "disable" : "enable"),
          },
          {
            default: () =>
              row.is_locked
                ? "已锁定 · 不自动调整"
                : row.auto_listing
                  ? "自动上下架 · 已开启"
                  : "自动上下架 · 未开启",
          },
        ),
        row.listing_observed_at
          ? h(
              "span",
              { class: "text-12px" },
              `检查于 ${new Date(Number(row.listing_observed_at) * 1000).toLocaleString()}`,
            )
          : null,
        h(
          "span",
          { class: "text-12px" },
          row.listing_message ||
            (
              {
                manual: "人工设置",
                stock_out: "缺货自动下架",
                upstream_unavailable: row.auto_listing ? "上游不可售，等待恢复" : "上游不可售，需人工核实",
                upstream_recheck: "上游恢复有货，等待再次确认",
                stock_recovered: "补货自动恢复",
              } as Record<string, string>
            )[row.listing_reason] ||
            "人工管理",
        ),
      ]),
  },
  {
    title: "状态",
    key: "status",
    width: 84,
    render: (row) =>
      row.is_locked || !checkAuth("catalog:write")
        ? h(
            NTag,
            { size: "small", bordered: false },
            {
              default: () => (row.status === 1 ? "已上架" : row.status === 2 ? "已隐藏" : "已下架"),
            },
          )
        : // 标签即开关（大厂模式）：点击标签 Popconfirm 确认上下架
          h(
            NPopconfirm,
            {
              onPositiveClick: () =>
                handleBatchStatus(
                  [row.id],
                  row.status === 1 ? 0 : 1,
                  row.status === 1 ? "下架" : "上架",
                ),
            },
            {
              trigger: () =>
                h(
                  NTag,
                  {
                    type: row.status === 1 ? "success" : row.status === 2 ? "warning" : "default",
                    size: "small",
                    class: "cursor-pointer",
                    style: "cursor: pointer",
                  },
                  {
                    default: () =>
                      `${row.status === 1 ? "上架" : row.status === 2 ? "隐藏" : "下架"}${row.status === 2 ? " ↻" : ""}`,
                  },
                ),
              default: () =>
                `是否${row.status === 1 ? "下架" : "上架"}「${row.name}」？此操作会暂停自动上下架。`,
            },
          ),
  },
  {
    // 推荐列（标签即开关，与状态列同款）：点击切换首页推荐——列表直接可设，无需进编辑表单
    title: "首页推荐",
    key: "is_recommend",
    width: 84,
    render: (row) => {
      if (row.is_locked || !checkAuth("catalog:write")) {
        return h(
          NTag,
          { type: row.is_recommend ? "warning" : "default", size: "small", bordered: false },
          { default: () => (row.is_recommend ? "已推荐" : "-") },
        );
      }
      return h(
        NPopconfirm,
        { onPositiveClick: () => toggleRecommend(row) },
        {
          trigger: () =>
            h(
              NTag,
              {
                type: row.is_recommend ? "warning" : "default",
                size: "small",
                bordered: !!row.is_recommend,
                class: "cursor-pointer",
                style: "cursor: pointer",
              },
              { default: () => (row.is_recommend ? "⭐ 已推荐" : "设推荐") },
            ),
          default: () =>
            row.is_recommend
              ? `取消「${row.name}」的首页推荐？`
              : `将「${row.name}」设为首页推荐（storefront 首页推荐位展示）？`,
        },
      );
    },
  },
  {
    title: "操作",
    key: "actions",
    width: 166,
    fixed: appStore.isMobile ? undefined : "right",
    render: (row) => {
      const actions: { key: string; label: string; disabled?: boolean; run: () => void }[] = [];
      if (checkAuth("inventory:import") && row.stock_type === "card" && row.product_kind !== "social_service" && (row.product_property || row.goods_type) !== "physical") {
        actions.push({ key: "import", label: "导入卡密", disabled: row.is_locked, run: () => { router.push({ name: "inventory", query: { product_id: row.id, open_import: "1" } }); } });
      }
      if (checkAuth("catalog:write") && row.upstream_source_id && row.product_kind !== "social_service") {
        actions.push({ key: "delivery", label: "发货设置", run: () => openDeliverySources(row) });
      }
      if (checkAuth("catalog:lock")) {
        actions.push({ key: "lock", label: row.is_locked ? "解锁" : "锁定", disabled: lockBusy.value !== null, run: () => { changeLock(row); } });
      }
      if (checkAuth("catalog:review_read")) {
        actions.push({ key: "reviews", label: "评价", run: () => openReviews(row) });
      }
      if (checkAuth("catalog:delete")) {
        actions.push({ key: "delete", label: "删除", run: () => { deleteTarget.value = row; } });
      }
      return h(NSpace, { size: 6, wrap: false }, {
        default: () => [
          checkAuth("catalog:write")
            ? h(NButton, { size: "small", onClick: () => handleEdit(row) }, { default: () => row.is_locked ? "查看" : "编辑" })
            : null,
          checkAuth("catalog:write") && canCopyProduct(row)
            ? h(NButton, { size: "small", disabled: openingProduct.value, onClick: () => openProduct(row, 1, true) }, { default: () => "复制" })
            : null,
          actions.length
            ? h(NDropdown, {
                trigger: "click",
                options: actions,
                menuProps: () => ({ role: "menu", "aria-label": `商品操作：${row.name}` }),
                nodeProps: (option: { disabled?: boolean }) => ({ role: "menuitem", "aria-disabled": option.disabled ? "true" : "false" } as const),
                onSelect: (key: string) => actions.find(action => action.key === key)?.run(),
              }, { default: () => h(NButton, { size: "small", "aria-haspopup": "menu", "aria-label": `更多操作：${row.name}` }, { default: () => "更多" }) })
            : null,
        ],
      });
    },
  },
]);

let listSequence = 0;
async function loadList() {
  const sequence = ++listSequence;
  loading.value = true;
  try {
    const { data, error } = await fetchProducts({
      ...currentFilters(),
      page: page.value,
      page_size: pageSize.value,
    });
    if (sequence !== listSequence) return;
    if (!error && data) {
      products.value = (data as any).products || [];

      total.value = (data as any).total || 0;
    }
  } finally {
    if (sequence === listSequence) loading.value = false;
  }
}

// 筛选/搜索变化：回第 1 页重查（停留旧页可能超出范围显示空列表）
function onSearch() {
  page.value = 1;
  loadList();
}

// ── 左侧分类树（含「全部分类」根节点；大厂交互：左树右列表）──
const filterCategoryTree = computed(() => [
  { key: 0, label: "全部分类" },
  ...categoryTreeOptions.value,
]);
const selectedCatKeys = ref<Array<string | number>>([0]);

function onTreeSelect(keys: Array<string | number>) {
  selectedCatKeys.value = keys.length ? keys : [0];
  const k = keys[0];
  categoryFilter.value = typeof k === "number" && k > 0 ? k : null;
  keyword.value = "";
  onSearch();
}

// 悬停显示完整分类名（长名不截断可读）+ 单行省略 class（CSS 收口）
function catNodeProps({ option }: { option: any }) {
  return { title: option.label || "", class: "cat-node" };
}

// 优先展示分类自定义图标，缺省或图片加载失败时按节点类型回退。
function catRenderPrefix({ option }: { option: any }) {
  const icon = option.key === 0 ? "🏠" : option.children?.length ? "📁" : "🏷️";
  return h(CategoryIcon, { icon: option.icon, fallback: icon, class: "cat-prefix" });
}

// ── 展开/收缩全部（分类多时快速导航）──
const expandedCatKeys = ref<Array<string | number>>([]);

function collectAllKeys(nodes: any[]): Array<string | number> {
  const keys: Array<string | number> = [];
  const walk = (list: any[]) => {
    for (const n of list) {
      keys.push(n.key);
      if (n.children?.length) walk(n.children);
    }
  };
  walk(nodes);
  return keys;
}

function expandAllCats() {
  expandedCatKeys.value = collectAllKeys(filterCategoryTree.value);
}

function collapseAllCats() {
  expandedCatKeys.value = [];
}

async function loadCategories() {
  const { data, error } = await fetchCategories();
  if (!error && data) categories.value = (data as any).categories || [];
  expandAllCats(); // 分类加载完默认全部展开
}

async function loadConnections() {
  // catalog.ts 只读别名；无权限时静默降级为空（货源列回落渠道 #ID，下拉仅剩「自营」）
  const { data, error } = await fetchSupplyConnectionOptions();
  if (!error && data) supplyConnections.value = (data as any).connections || [];
}

// 渠道筛选下拉选项（自营 + 各供货渠道）
const supplyOptions = computed(() => [
  ...supplyConnections.value.map((c: any) => ({ label: c.name, value: c.id })),
]);

// 批量上下架（多选工具栏与行内切换共用；status 1=上架 0=下架）
async function handleBatchStatus(ids: number[], status: number, label: string) {
  if (!ids.length) return;
  const { data, error } = await batchUpdateProductStatus(ids, status);
  if (!error) {
    batchReport.value = `已${label} ${data?.updated || 0} 件，跳过锁定商品 ${data?.skipped_locked || 0} 件`;
    batchFailures.value = [];
    batchReport.value += "；人工设置已暂停相关商品自动上下架";
    window.$message?.success(batchReport.value);
    checkedKeys.value = [];
    loadList();
  }
}

// 弹窗固定本次所选商品；取消或请求失败均保留原选择。
const showClassifyProducts = ref(false);
const showBatchCategory = ref(false);
const batchCategorySaving = ref(false);
const batchCategoryIds = ref<number[]>([]);
const batchCategoryId = ref<number | null>(null);
const batchCategoryOptions = computed(() => {
  const byId = new Map(categories.value.map((c) => [c.id, c]));
  return categories.value.map((c) => {
    const names: string[] = [];
    const seen = new Set<number>();
    let node = c;
    let hidden = false;
    while (node && !seen.has(node.id)) {
      seen.add(node.id);
      names.unshift(node.name);
      hidden ||= Boolean(node.hide);
      node = byId.get(node.parent_id);
    }
    return { label: names.join(" / ") + (hidden ? "（已隐藏）" : ""), value: c.id, hidden };
  });
});
const batchCategoryTarget = computed(() =>
  batchCategoryOptions.value.find((c) => c.value === batchCategoryId.value),
);
async function openBatchCategory() {
  if (!checkedKeys.value.length) return;
  batchCategoryIds.value = [...checkedKeys.value];
  batchCategoryId.value = null;
  await loadCategories();
  showBatchCategory.value = true;
}
async function saveBatchCategory() {
  if (!batchCategoryId.value || batchCategorySaving.value) return;
  batchCategorySaving.value = true;
  try {
    const { data, error } = await batchUpdateProductCategory(
      batchCategoryIds.value,
      batchCategoryId.value,
    );
    if (!error && data) {
      batchReport.value = `已将 ${data.updated || 0} 件商品移至「${batchCategoryTarget.value?.label}」，跳过锁定商品 ${data.skipped_locked || 0} 件`;
      batchFailures.value = [];
      window.$message?.success(batchReport.value);
      showBatchCategory.value = false;
      checkedKeys.value = [];
      await loadList();
    }
  } finally {
    batchCategorySaving.value = false;
  }
}

// ── 批量删除（保留订单快照及履约记录）──
const batchDeleting = ref(false);
async function handleBatchDelete() {
  if (!checkedKeys.value.length || batchDeleting.value) return;
  const ids = [...checkedKeys.value];
  batchDeleting.value = true;
  try {
    // 顺序提交，避免 SQLite 写锁竞争；过程中改变选择不影响本次删除范围。
    const results: Awaited<ReturnType<typeof deleteProduct>>[] = [];
    for (const id of ids) results.push(await deleteProduct(id));
    const ok = results.filter((r) => !r.error).length;
    batchFailures.value = results.flatMap((r, i) => r.error ? [
      `${products.value.find((p) => p.id === ids[i])?.name || `商品 ${ids[i]}`}：${(r.error as any)?.response?.data?.message || "删除未成功，请刷新后重试"}`,
    ] : []);
    batchReport.value = `已删除 ${ok} 件，保留订单记录，失败 ${batchFailures.value.length} 件`;
    checkedKeys.value = ids.filter((_, i) => !!results[i].error);
    await loadList();
    await loadCategories();
  } finally {
    batchDeleting.value = false;
  }
}

function resetForm() {
  copying.value = false;
  copySourceId.value = 0;
  editingProduct.value = null;
  independentlySaved.value = false;
  contentProtection.value = { cover: false, description: false };
  editingId.value = 0;
  step.value = 1; // 新开弹窗回到第一步
  Object.assign(formData, {
    name: "",
    category_id: null,
    description: "",
    cover: [],
    images: [],
    product_kind:"standard",
    price_yuan: 0,
    factory_price_yuan: 0,
    points_required: 0,
    product_property: "virtual",
    track_inventory: true,
    sales_visible: true,
    shipping_mode: "free",
    shipping_fee_yuan: 0,
    shipping_countries: [] as string[],
    physical_stock: 0,
    stock_type: "card",
    fulfillment_mode: "auto",
    manual_stock: -1,
    direct_content: "",
    acg_whole_delivery: false,
    delivery_mode: "status",
    stock_visible: true,
    dedup: true,
    sort: 0,
    status: 1,
    is_recommend: false,
  });
  directContentSet.value = false;
  initialProduct.value = JSON.stringify(buildPayload());
}

function canCopyProduct(p: any) {
  return (!p.product_kind || p.product_kind === "standard") && p.delivery_kind !== "social_service";
}

function handleEdit(row: any, initialStep = 1) {
  return openProduct(row, initialStep, false);
}

async function openProduct(row: any, initialStep: number, copy: boolean) {
  if (openingProduct.value || showCreate.value) return;
  openingProduct.value = true;
  try {
    // 列表可能不含详情和完整交付设置。
    const { data, error } = await fetchProduct(row.id);
    if (error || !data || showCreate.value) return;
    if (copy && !canCopyProduct(data)) {
      window.$message?.warning("此商品由货源动态报价，请从货源管理添加");
      return;
    }
    fillProductForm(data, copy);
    copying.value = copy;
    copySourceId.value = copy && (copySKUs.value || copyControls.value) ? data.id : 0;
    step.value = initialStep;
    independentlySaved.value = false;
    initialProduct.value = JSON.stringify(buildPayload());
    showCreate.value = true;
  } finally {
    openingProduct.value = false;
  }
}

function fillProductForm(p: any, copy: boolean) {
  editingProduct.value = copy ? null : p;
  editingId.value = copy ? 0 : p.id;
  contentProtection.value = { cover: !copy && !!p.cover_protected, description: !copy && !!p.description_protected };
  Object.assign(formData, {
    name: copy ? `${p.name}（副本）` : p.name,
    category_id: p.category_id || null,
    description: p.description || "",
    cover: p.cover ? [p.cover] : [],
    images: [...(p.images || [])],
    product_kind:p.product_kind || (p.delivery_kind === "social_service" ? "social_service" : "standard"),
    price_yuan: Number(centsToYuan(p.price_cents)),
    factory_price_yuan: p.factory_price_cents ? Number(centsToYuan(p.factory_price_cents)) : 0,
    points_required: p.points_required || 0,
    product_property: p.product_property || p.goods_type || "virtual",
    track_inventory: p.track_inventory !== false,
    sales_visible: p.sales_visible !== false,
    shipping_mode: p.shipping_mode || "free",
    shipping_fee_yuan: centsToYuan(p.shipping_fee_cents || 0),
    shipping_countries: [...(p.shipping_countries || [])],
    physical_stock: Number(p.physical_stock || 0),
    stock_type: p.stock_type,
    fulfillment_mode: p.fulfillment_mode || "auto",
    manual_stock: Number(p.manual_stock ?? -1),
    direct_content: "",
    acg_whole_delivery: !copy && !!p.acg_whole_delivery,
    delivery_mode: p.delivery_mode || "status",
    stock_visible: p.stock_visible !== false,
    dedup: p.dedup !== false,
    sort: p.sort || 0,
    status: p.status,
    is_recommend: !!p.is_recommend,
  });
  if (copy) {
    const manual = p.fulfillment_mode === "manual";
    Object.assign(formData, {
      physical_stock: 0,
      fulfillment_mode: manual ? "manual" : "auto",
      manual_stock: manual ? 0 : -1,
      status: 0,
      is_recommend: false,
    });
  }
  directContentSet.value = !copy && !!p.has_direct_content;
}

function buildPayload() {
  // 元 → 分（铁律 15：提交统一 *100，经 utils/money 防浮点）
  const physical = formData.product_property === "physical";
  return {
    ...(copySourceId.value ? { copy_from_product_id: copySourceId.value } : {}),
    name: formData.name,
    category_id: formData.category_id || 0,
    description: formData.description,
    cover: formData.cover[0] || "",
    images: formData.images,
    images_set: true,
    price_cents: isDynamicProduct.value ? 0 : yuanToFen(formData.price_yuan),
    factory_price_cents: isDynamicProduct.value ? 0 : yuanToFen(formData.factory_price_yuan || 0),
    points_required: physical || isDynamicProduct.value ? 0 : formData.points_required || 0,
    product_property: formData.product_property,
    goods_type: formData.product_property,
    track_inventory: physical ? formData.track_inventory : true,
    sales_visible: formData.sales_visible,
    shipping_mode: formData.shipping_mode,
    shipping_fee_cents: physical && formData.shipping_mode === "fixed" ? yuanToFen(formData.shipping_fee_yuan || 0) : 0,
    shipping_countries: formData.shipping_countries,
    ...(physical && formData.track_inventory
      ? {
          physical_stock: formData.physical_stock,
          expected_physical_stock: Number(editingProduct.value?.physical_stock || 0),
        }
      : {}),
    stock_type: physical ? "card" : formData.stock_type,
    fulfillment_mode: physical ? "auto" : formData.fulfillment_mode,
    ...(!physical && !isSocialProduct.value ? { manual_stock: formData.manual_stock } : {}),
    ...(!physical && !isDynamicProduct.value && formData.direct_content ? { direct_content: formData.direct_content } : {}),
    delivery_mode: physical ? "status" : formData.delivery_mode,
    ...(acgProduct.value ? { acg_whole_delivery: formData.acg_whole_delivery } : {}),
    stock_visible: formData.stock_visible,
    dedup: physical ? false : formData.dedup,
    sort: formData.sort || 0,
    status: formData.status,
    is_recommend: formData.is_recommend,
  };
}

async function handleSave() {
  if (editorLocked.value) return;
  if (editorBusy.value) return;
  if (controlPanel.value?.hasPending) {
    window.$message?.warning("下单控件还有未保存输入，请先点击创建/更新控件或取消编辑");
    return;
  }
  if (pluginPanel.value?.hasPending) { window.$message?.warning($t("plugin.saveDraftFirst")); return; }
  if (!formData.name.trim()) {
    step.value = 1;
    window.$message?.warning("请先填写商品名称");
    return;
  }
  if (!isDynamicProduct.value && formData.price_yuan <= 0) {
    step.value = 2;
    window.$message?.warning("请先填写有效售价");
    return;
  }
  saving.value = true;
  try {
    if (skuPanel.value && !(await skuPanel.value.savePending())) return;
    const payload = buildPayload();
    const { error } = editingId.value
      ? await updateProduct(editingId.value, payload)
      : await createProduct(payload);
    if (!error) {
      window.$message?.success(editingId.value ? "更新成功" : "创建成功");
      showCreate.value = false;
      resetForm();
      loadList();
    } else if (
      (error as any)?.response?.data?.reason === "catalog.PRODUCT_LOCKED" &&
      editingId.value
    ) {
      const { data: latest } = await fetchProduct(editingId.value);
      if (latest) editingProduct.value = latest as any;
      window.$message?.warning("商品已被锁定，未提交的输入仍保留在当前页面。");
    }
  } finally {
    saving.value = false;
  }
}

// 创建态「保存并配置」（第 4 步 CTA）：先建商品（SKU/控件 API 依赖 product_id），
// 弹窗原地转编辑态并停留在本步——规格/控件面板随即激活，一次流程走完
async function saveAndContinue() {
  if (editorBusy.value) return;
  if (!formData.name || (!isDynamicProduct.value && formData.price_yuan <= 0)) {
    window.$message?.warning("请先完成商品名称与售价");
    return;
  }
  saving.value = true;
  try {
    const { data, error } = await createProduct(buildPayload());
    if (!error) {
      const created = (data as any) || {};
      if (created.id) {
        editingId.value = created.id;
        copying.value = false;
        copySourceId.value = 0;
        editingProduct.value = created;
        initialProduct.value = JSON.stringify(buildPayload());
        independentlySaved.value = true;
        window.$message?.success("商品已创建，可继续配置规格与控件");
        loadList();
      }
    }
  } finally {
    saving.value = false;
  }
}

onMounted(() => {
  if (route.query.low_stock === "1") {
    statusFilter.value = 0;
    inventoryFilter.value = "low";
  }
  loadList();
  loadCategories();
  loadConnections();
});
</script>

<template>
  <div class="product-management flex flex-1 gap-12px">
    <ListingManagement
      v-model:show="showListing"
      :ids="listingIds"
      :filter="listingFilter"
      :initial-action="listingAction"
      :scope-label="listingScope"
      @saved="listingSaved"
    />
    <DeleteProductModal
      :show="!!deleteTarget"
      :product="deleteTarget"
      @update:show="!$event && (deleteTarget = null)"
      @deleted="loadList(); loadCategories()"
    />
    <!-- 左侧：分类树（大厂后台交互——左树筛选 + 右列表；悬停显示完整分类名） -->
    <NCard
      v-show="!categoryCollapsed"
      title="商品分类"
      class="product-category-card shrink-0"
      :content-style="{
        display: 'flex',
        flexDirection: 'column',
        minHeight: 0,
        overflow: 'hidden',
      }"
    >
      <template #header-extra>
        <NButton
          v-auth="'catalog:category_write'"
          size="tiny"
          quaternary
          @click="showCategory = true"
          >管理</NButton
        >
      </template>
      <!-- 展开/收起独立成行（放 header 时窄屏与标题/管理按钮挤在一行会换行错位） -->
      <div class="mb-8px flex shrink-0 items-center gap-8px">
        <NButton size="tiny" quaternary class="flex-1" @click="expandAllCats">展开全部</NButton>
        <NButton size="tiny" quaternary class="flex-1" @click="collapseAllCats">收起全部</NButton>
      </div>
      <div class="product-category-scroll">
        <NTree
          block-line
          :indent="14"
          :data="filterCategoryTree"
          :selected-keys="selectedCatKeys"
          v-model:expanded-keys="expandedCatKeys"
          :node-props="catNodeProps"
          :render-prefix="catRenderPrefix"
          @update:selected-keys="onTreeSelect"
        />
      </div>
    </NCard>
    <!-- 右侧：商品列表 -->
    <NCard
      title="商品管理"
      class="product-list-card min-w-0 flex-1"
      :content-style="{
        display: 'flex',
        flexDirection: 'column',
        minHeight: 0,
        overflow: 'hidden',
      }"
    >
      <template #header-extra>
        <NButton size="small" :aria-expanded="!categoryCollapsed" @click="categoryCollapsed = !categoryCollapsed">
          {{ categoryCollapsed ? "展开分类" : "收起分类" }}
        </NButton>
      </template>
      <div class="product-primary-tools mb-10px flex shrink-0 flex-wrap items-center gap-8px">
        <NButton
          v-auth="'catalog:write'"
          type="primary"
          @click="
            resetForm();
            showCreate = true;
          "
        >
          新增商品
        </NButton>
        <NInput
          v-model:value="keyword"
          placeholder="搜索商品名"
          clearable
          style="width: 200px; max-width: 100%"
          @keyup.enter="onSearch"
          @clear="onSearch"
        />
        <NButton @click="onSearch">搜索</NButton>
        <NButton :aria-expanded="advancedFilters" aria-controls="product-advanced-filters" @click="advancedFilters = !advancedFilters">
          {{ advancedFilters ? "收起筛选" : "更多筛选" }}{{ advancedFilterCount ? `（${advancedFilterCount}）` : "" }}
        </NButton>
      </div>
      <div v-if="categoryFilter" class="mb-8px flex flex-wrap items-center gap-8px shrink-0">
        <span>{{ selectedCategoryName }} · 包含子分类</span>
        <NButton v-auth="'catalog:category_read'" size="small" @click="showPlacements = true">置顶与推荐</NButton>
      </div>
      <div v-show="advancedFilters" id="product-advanced-filters" class="product-advanced-filters mb-8px shrink-0">
        <div class="mb-8px flex flex-wrap items-center gap-8px">
        <NSelect
          v-model:value="supplyFilter"
          :options="supplyOptions"
          placeholder="全部渠道"
          clearable
          style="width: 170px; max-width: 100%"
          @update:value="onSearch"
        />
        <NButton
          size="small"
          quaternary
          :type="supplyFilter === 0 ? 'primary' : 'default'"
          @click="((supplyFilter = supplyFilter === 0 ? null : 0), onSearch())"
        >
          {{ supplyFilter === 0 ? "✓ 仅自营" : "仅自营" }}
        </NButton>
        <NSelect
          v-model:value="lockFilter"
          :options="[
            { label: '已锁定', value: 'locked' },
            { label: '未锁定', value: 'unlocked' },
          ]"
          placeholder="全部锁定状态"
          clearable
          style="width: 170px"
          @update:value="onSearch"
        />
        <NButton
          v-auth="'catalog:write'"
          @click="loadCategories().then(() => (showClassifyProducts = true))"
          >按关键词分类</NButton
        >
        </div>
        <p v-if="pageLockedCount" class="text-12px">本页 {{ pageLockedCount }} 件已锁定，编辑和同步会跳过。</p>
      </div>
      <NAlert
        v-if="batchReport"
        :type="batchFailures.length ? 'warning' : 'success'"
        closable
        class="mb-12px"
        @close="batchReport = ''"
        >{{ batchReport }}
        <ul v-if="batchFailures.length">
          <li v-for="failure in batchFailures" :key="failure">{{ failure }}</li>
        </ul></NAlert
      >
      <div class="product-quick-filters shrink-0">
      <div class="mb-8px flex flex-wrap items-center gap-8px">
        <span>上架状态</span
        ><FilterTabs v-model:value="statusFilter" :options="statusTabs" @change="onSearch" />
      </div>
      <div class="mb-8px flex flex-wrap items-center gap-8px">
        <span>库存状态</span
        ><FilterTabs v-model:value="inventoryFilter" :options="inventoryTabs" @change="onSearch" />
      </div>
      </div>
      <div v-show="advancedFilters" class="product-advanced-filters mb-8px flex flex-wrap items-center gap-8px shrink-0">
        <NButton :type="restockedOnly ? 'primary' : 'default'" @click="showRestocked"
          >{{ restockedOnly ? "✓ " : "" }}补货待上架</NButton
        >
        <NSelect
          v-model:value="autoListingFilter"
          :options="[
            { label: '自动管理已开启', value: 'enabled' },
            { label: '自动管理未开启', value: 'disabled' },
          ]"
          clearable
          placeholder="全部管理方式"
          style="width: 180px"
          @update:value="onSearch"
        />
        <NButton v-auth="'catalog:write'" :disabled="loading || !total" @click="openListing()"
          >管理全部筛选结果（{{ total }} 件）</NButton
        >
        <NButton
          v-auth="'supply:sync'"
          :disabled="!supplyFilter || supplyFilter < 0 || checkingStock"
          :loading="checkingStock"
          @click="checkChannelStock"
          >检查该货源库存与补货</NButton
        >
        <span class="text-12px"
          >{{
            supplyFilter ? "按所选货源后台检查" : "选择一个货源后可检查库存"
          }}；待确认包含过期或查询失败，不能当作缺货。</span
        >
        <NButton
          v-if="restockedOnly"
          text
          @click="
            restockedOnly = false;
            onSearch();
          "
          >取消补货限定</NButton
        >
      </div>
      <NAlert
        v-if="stockCheckMessage"
        type="info"
        class="mb-12px"
        role="status"
        aria-live="polite"
        >{{ stockCheckMessage }}</NAlert
      >

      <!-- 批量操作条（勾选后出现） -->
      <div
        v-if="checkedKeys.length"
        class="mb-12px flex shrink-0 flex-wrap items-center gap-8px rounded-6px bg-primary-50 px-12px py-8px dark:bg-gray-800"
      >
        <span class="text-13px"
          >已选 <b>{{ checkedKeys.length }}</b> 件<span v-if="pageLockedCount"
            >，编辑操作会跳过本页 {{ pageLockedCount }} 件锁定商品</span
          ><span v-if="offPageSelected">（其他页 {{ offPageSelected }} 件）</span></span
        >
        <NPopconfirm @positive-click="handleBatchStatus([...checkedKeys], 1, '上架')">
          <template #trigger>
            <NButton
              v-auth="'catalog:write'"
              size="small"
              type="success"
              :disabled="!checkedKeys.length"
              >批量上架</NButton
            >
          </template>
          确定上架选中的 {{ checkedKeys.length }} 件商品？同时暂停这些商品的自动上下架。
        </NPopconfirm>
        <NPopconfirm @positive-click="handleBatchStatus([...checkedKeys], 0, '下架')">
          <template #trigger>
            <NButton
              v-auth="'catalog:write'"
              size="small"
              type="warning"
              :disabled="!checkedKeys.length"
              >批量下架</NButton
            >
          </template>
          确定下架选中的 {{ checkedKeys.length }} 件商品？同时暂停这些商品的自动上下架。
        </NPopconfirm>
        <NButton
          v-auth="'catalog:write'"
          size="small"
          :disabled="!checkedKeys.length"
          @click="openListing(checkedKeys)"
          >自动上下架设置</NButton
        >
        <NButton v-auth="'catalog:write'" size="small" type="primary" @click="openBatchContent"
          >批量修改内容</NButton
        >
        <NButton
          v-auth="'catalog:write'"
          size="small"
          type="primary"
          :disabled="!checkedKeys.length"
          @click="openBatchCategory"
          >修改分类</NButton
        >
        <NPopconfirm @positive-click="handleBatchDelete">
          <template #trigger>
            <NButton
              v-auth="'catalog:delete'"
              size="small"
              type="error"
              :loading="batchDeleting"
              :disabled="!checkedKeys.length"
              >批量删除</NButton
            >
          </template>
          确定删除选中的
          {{ checkedKeys.length }}
          件商品？商品立即从商城和供货目录移除，剩余库存归档，历史订单保留；失败不影响其余商品。
        </NPopconfirm>
        <NButton v-if="checkedKeys.length" size="small" quaternary @click="checkedKeys = []"
          >取消选择</NButton
        >
      </div>

      <div v-if="checkAuth('catalog:write')" class="mb-8px flex shrink-0 flex-wrap items-center gap-8px text-12px">
        <span>商品通用排序，数字越小越靠前；可筛选分类后批量修改。</span>
        <template v-if="sortDraftCount">
          <span role="status" aria-live="polite">待保存 {{ sortDraftCount }} 件<span v-if="sortOffPageCount">（其他页或筛选外 {{ sortOffPageCount }} 件）</span></span>
          <NButton size="small" type="primary" :loading="sortSaving" :disabled="sortInvalid || loading" @click="saveSort">保存排序（{{ sortDraftCount }}）</NButton>
          <NButton size="small" :disabled="sortSaving" @click="resetSortDrafts">取消排序修改</NButton>
        </template>
      </div>
      <NAlert v-if="sortError || sortInvalid" type="warning" class="mb-8px shrink-0" role="alert">
        {{ sortInvalid ? "排序不能为空，请输入 0～2147483647 的整数。" : sortError }}
      </NAlert>

      <NDataTable
        size="small"
        flex-height
        :scroll-x="1304"
        class="min-h-0 flex-1"
        :columns="columns"
        :data="products"
        :loading="loading"
        :row-key="(row: any) => row.id"
        :checked-row-keys="checkedKeys"
        @update:checked-row-keys="updateCheckedKeys"
      />

      <!-- 可复用分页条（共N条/首页/页码/每页条数/跳页/末页） -->
      <TablePager
        class="shrink-0"
        v-model:page="page"
        v-model:page-size="pageSize"
        :total="total"
        @change="loadList"
      />
    </NCard>

    <CategoryPlacements
      v-model:show="showPlacements"
      :category-id="categoryFilter || 0"
      :category-name="selectedCategoryName"
      :categories="categories"
    />
    <ClassifyProducts
      v-model:show="showClassifyProducts"
      :categories="batchCategoryOptions"
      @saved="loadList"
    />
    <BatchContentModal
      v-model:show="showBatchContent"
      :ids="batchContentIDs"
      :category-id="batchContentCategory"
      :categories="batchCategoryOptions"
      @saved="contentSaved"
    />

    <NModal
      v-model:show="showBatchCategory"
      preset="card"
      title="批量修改分类"
      class="w-560px max-w-[calc(100vw-32px)]"
      :mask-closable="!batchCategorySaving"
      :closable="!batchCategorySaving"
      :close-on-esc="!batchCategorySaving"
    >
      <p class="mb-16px">
        将选中的 <b>{{ batchCategoryIds.length }}</b> 件商品移至同一个分类。
      </p>
      <NFormItem label="目标分类" required>
        <NSelect
          v-model:value="batchCategoryId"
          :options="batchCategoryOptions"
          filterable
          placeholder="搜索分类名称或完整路径"
          :disabled="batchCategorySaving"
        />
      </NFormItem>
      <p v-if="batchCategoryTarget" class="mb-12px break-words">
        目标：{{ batchCategoryTarget.label }}
      </p>
      <NAlert v-if="batchCategoryTarget?.hidden" type="warning" class="mb-12px">
        目标分类或其上级已隐藏，移入后这些商品将不在前台展示。
      </NAlert>
      <p class="text-13px text-gray-500">仅修改分类，商品价格、库存、规格和上下架状态保持不变。</p>
      <template #footer>
        <div class="flex justify-end gap-8px">
          <NButton :disabled="batchCategorySaving" @click="showBatchCategory = false">取消</NButton>
          <NButton
            type="primary"
            :loading="batchCategorySaving"
            :disabled="!batchCategoryId"
            @click="saveBatchCategory"
            >确认修改</NButton
          >
        </div>
      </template>
    </NModal>

    <DeliverySources
      v-if="deliveryProduct"
      v-model:show="showDeliverySources"
      :product-id="deliveryProduct.id"
      :readonly="deliveryProduct.is_locked"
      @saved="deliverySaved"
    />
    <!-- 新增/编辑弹窗（分步表单：基础 → 价格库存 → 商品描述 → 规格与控件 → 高级设置） -->
    <NModal
      :show="showCreate"
      @update:show="!$event && requestClose()"
      :closable="!editorBusy"
      :mask-closable="!editorBusy"
      :close-on-esc="!editorBusy"
      @after-leave="afterEditorLeave"
      preset="card"
      :title="editingId ? '编辑商品' : copying ? '复制商品' : '新增商品'"
      class="w-780px"
      :style="{
        width: step === 3 || step === 4 ? '880px' : undefined,
        maxWidth: 'calc(100vw - 24px)',
      }"
      :class="step === 3 ? 'product-editor-step-modal' : undefined"
    >
      <NAlert v-if="editorLocked" type="info" class="mb-12px"
        >商品已锁定，编辑和同步受保护；仍可在列表删除并保留订单记录。
        <span v-if="editingProduct.locked_at"
          >锁定时间：{{ new Date(editingProduct.locked_at * 1000).toLocaleString() }}。</span
        >
        <NButton
          v-if="checkAuth('catalog:lock')"
          text
          :loading="lockBusy === editingId"
          @click="changeLock(editingProduct)"
          >解锁商品</NButton
        ><span v-else>请联系有解锁权限的管理员。</span>
      </NAlert>
      <div :inert="editorBusy || undefined">
        <NAlert v-if="copying" type="info" class="mb-12px">
          核对资料后保存为新商品，默认下架。
          <template v-if="copySKUs && copyControls">SKU 规格和下单控件会随商品保存。</template>
          <template v-else-if="copySKUs">SKU 规格会随商品保存。</template>
          <template v-else-if="copyControls">下单控件会随商品保存。</template>
          库存、货源和直发内容需单独配置。
        </NAlert>
        <NAlert v-if="independentlySaved" type="info" class="mb-12px"
          >已有内容单独保存并生效；关闭只放弃尚未保存的输入。</NAlert
        >
        <NSteps
          :current="step"
          size="small"
          class="mb-20px px-12px"
          @update:current="(v: number) => (step = v)"
        >
          <NStep title="基础信息" />
          <NStep title="价格库存" />
          <NStep title="图片与详情" description="商品描述" />
          <NStep v-if="!isSocialProduct" title="规格与控件" />
          <NStep v-if="formData.product_property !== 'physical' && !isSocialProduct" title="高级设置" />
          <NStep :title="$t('plugin.extensions')" />
        </NSteps>

        <div
          v-if="showCreate"
          v-show="step === pluginStep"
          class="px-12px"
          style="max-height: 60vh; overflow-y: auto"
        >
          <ProductExtensions
            ref="pluginPanel"
            :key="editingId"
            :product-id="
              editingId && Number.isSafeInteger(editingId)
                ? String(editingId)
                : ''
            "
            :readonly="editorLocked"
            @persisted="independentlySaved = true"
          />
          <NButton
            v-if="!editingId"
            class="mt-12px"
            type="primary"
            :loading="saving"
            @click="saveAndContinue"
            >保存并配置插件扩展</NButton
          >
        </div>

        <!-- 商品描述步：完全展开（编辑器整高可见，不内滚）；其余步骤限高内滚 -->
        <NScrollbar v-if="step !== 3" class="max-h-460px px-12px">
          <!-- 第 1 步：基础信息 -->
          <NForm
            v-if="step === 1"
            :model="formData"
            :disabled="editorLocked"
            label-placement="left"
            label-width="100"
          >
            <NFormItem label="商品名称" path="name" :rule="{ required: true }">
              <NInput v-model:value="formData.name" placeholder="请输入商品名称" />
            </NFormItem>
            <NFormItem label="商品分类">
              <div class="flex w-full items-center gap-8px">
                <NTreeSelect
                  v-model:value="formData.category_id"
                  :options="categoryTreeOptions"
                  placeholder="按层级选择分类（可空）"
                  clearable
                  default-expand-all
                  class="flex-1"
                />
                <NButton
                  v-auth="'catalog:category_write'"
                  :disabled="editorLocked"
                  size="small"
                  quaternary
                  type="primary"
                  @click="showCategory = true"
                >
                  管理分类
                </NButton>
              </div>
            </NFormItem>
            <NFormItem label="商品属性"
              ><NSelect
                v-model:value="formData.product_property"
                :disabled="!!editingId || !!copySourceId || formData.product_kind==='sms_channel'"
                :options="[
                  { label: '虚拟商品', value: 'virtual' },
                  { label: '实体商品（快递配送）', value: 'physical' },
                ]"
            /></NFormItem>
            <template v-if="formData.product_property === 'physical'">
              <NFormItem label="运费方式"
                ><NSelect
                  v-model:value="formData.shipping_mode"
                  :options="[
                    { label: '包邮', value: 'free' },
                    { label: '固定运费', value: 'fixed' },
                    { label: '运费到付', value: 'collect' },
                  ]"
              /></NFormItem>
              <NAlert v-if="formData.shipping_mode === 'collect'" type="info" class="mb-12px">
                买家收货时向快递支付运费。发货时请向承运公司选择运费到付。
              </NAlert>
              <NFormItem v-if="formData.shipping_mode === 'fixed'" :label="`运费（${currencyUnit()}）`"
                ><NInputNumber
                  v-model:value="formData.shipping_fee_yuan"
                  :min="0.01"
                  :precision="2"
              /></NFormItem>
              <NFormItem label="配送国家"
                ><NSelect
                  v-model:value="formData.shipping_countries"
                  multiple
                  filterable
                  :options="countryOptions(shippingRegions)"
                  placeholder="选择可配送的国家或地区"
              /></NFormItem>
              <NFormItem label="库存管理">
                <NSwitch v-model:value="formData.track_inventory" />
                <span class="ml-8px text-12px text-gray-400">关闭后不限制下单数量，保留已有库存记录</span>
              </NFormItem>
              <NAlert v-if="inventoryModePending" type="info" class="mb-12px">
                库存管理切换将在保存商品后生效。规格库存暂按已保存的设置处理，请先保存商品再调整规格。
              </NAlert>
              <NFormItem v-if="formData.track_inventory" label="可售库存"
                ><div>
                  <NInputNumber
                    v-model:value="formData.physical_stock"
                    :min="0"
                    :max="100000000"
                    :precision="0"
                  />
                  <p class="text-12px opacity-60">
                    无规格商品使用此库存；多规格请在规格中调整。新增首个规格前须清空此库存；已有无规格订单请新建商品。数量不含待付款预占。
                  </p>
                  <p v-if="inventoryModePending && formData.track_inventory" class="text-12px text-orange-500">
                    重新开启前，请核对可售数量；多规格商品保存后请逐个核对规格库存。
                  </p>
                </div></NFormItem
              >
              <p class="mb-12px text-12px opacity-60">
                同一商品多件或多规格，每单只收一次运费。多个商品的运费相加。
              </p>
            </template>
            <NButton
              v-if="formData.product_property !== 'physical' && !isDynamicProduct && editingId && checkAuth('catalog:write')"
              class="mb-12px"
              @click="openDeliverySources(editingProduct)"
              >发货设置：上游采购 / 我的卡密 / 重复发货</NButton
            >
            <NFormItem v-if="formData.product_property !== 'physical' && !isDynamicProduct" label="交付方式"
              ><NSelect
                v-model:value="formData.fulfillment_mode"
                :disabled="['local', 'reuse'].includes(formData.fulfillment_mode)"
                :options="[
                  { label: '自动交付', value: 'auto' },
                  { label: '人工服务', value: 'manual' },
                  { label: '我的卡密（请在发货设置修改）', value: 'local', disabled: true },
                  { label: '重复发货（请在发货设置修改）', value: 'reuse', disabled: true },
                ]"
            /></NFormItem>
            <NFormItem v-if="formData.product_property !== 'physical' && !isSocialProduct" label="人工可售总量"
              ><div class="w-full">
                <NInputNumber v-model:value="formData.manual_stock" :min="-1" :precision="0" />
                <p class="text-12px opacity-60">
                  -1 不限；包含已售及待付款占用，所有人工规格共享。取消或全额退款释放额度。
                </p>
              </div></NFormItem
            >
            <NFormItem
              v-if="formData.product_property !== 'physical' && !isSocialProduct && formData.fulfillment_mode !== 'manual'"
              label="库存类型"
            >
              <NSelect v-model:value="formData.stock_type" :options="stockTypeOptions" />
            </NFormItem>
            <NFormItem
              v-if="
                formData.product_property !== 'physical' &&
                formData.fulfillment_mode !== 'manual' &&
                formData.stock_type !== 'card'
              "
              label="直发内容"
            >
              <div class="w-full">
                <NInput
                  v-model:value="formData.direct_content"
                  type="textarea"
                  :rows="3"
                  :placeholder="
                    directContentSet
                      ? '已设置（加密存储不回显）——留空保持不变，填写则覆盖'
                      : '买家支付后直接收到的内容，例如网盘链接、兑换码、资源口令等。同一内容会发给每个买家，可反复售卖。'
                  "
                />
                <div class="mt-4px text-11px text-gray-400">
                  链接/兑换码商品无需导入卡密，买家付款后系统自动把该内容直接交付（库存显示「不限」）
                </div>
              </div>
            </NFormItem>
            <NFormItem label="状态">
              <NRadioGroup v-model:value="formData.status">
                <NSpace>
                  <NRadio :value="1">上架</NRadio>
                  <NRadio :value="0">下架</NRadio>
                  <NRadio :value="2">隐藏（会员可见）</NRadio>
                </NSpace>
              </NRadioGroup>
            </NFormItem>
          </NForm>

          <!-- 第 2 步：价格库存 -->
          <NForm
            v-else-if="step === 2"
            :model="formData"
            :disabled="editorLocked"
            label-placement="left"
            label-width="100"
          >
            <NAlert v-if="formData.product_kind==='sms_channel'" type="info" class="mb-12px">接码渠道商品按用户选择实时定价。加价沿用货源导入/映射中保存的比例或固定加价规则；修改规则后立即用于新报价。</NAlert>
            <NAlert v-if="isSocialProduct" type="info" class="mb-12px">社交服务按货源购买规则动态报价；可编辑商品名称、分类、推荐和图片详情。</NAlert>
            <NFormItem v-if="!isDynamicProduct" :label="`售价（${currencyUnit()}）`" path="price_yuan" :rule="{ required: true }">
              <NInputNumber
                v-model:value="formData.price_yuan"
                :min="0.01"
                :precision="2"
                :step="0.01"
                class="w-full"
              />
            </NFormItem>
            <NFormItem v-if="!isDynamicProduct" :label="`成本价（${currencyUnit()}）`">
              <NInputNumber
                v-model:value="formData.factory_price_yuan"
                :min="0"
                :precision="2"
                :step="0.01"
                class="w-full"
              />
            </NFormItem>
            <NFormItem v-if="formData.product_property !== 'physical' && !isDynamicProduct" label="积分价">
              <NInputNumber
                v-model:value="formData.points_required"
                :min="0"
                :precision="0"
                class="w-full"
              />
              <span class="ml-8px text-12px text-gray-400 whitespace-nowrap"
                >0 = 不参与积分商城</span
              >
            </NFormItem>
            <NFormItem label="前台显示库存">
              <NSwitch v-model:value="formData.stock_visible" />
              <span class="ml-8px text-12px text-gray-400">控制买家是否看到库存数量，与库存管理独立</span>
            </NFormItem>
            <NFormItem label="前台显示销量">
              <NSwitch v-model:value="formData.sales_visible" />
              <span class="ml-8px text-12px text-gray-400">关闭后前台不显示已售数量</span>
            </NFormItem>
            <NFormItem label="首页推荐">
              <NSwitch v-model:value="formData.is_recommend" />
              <span class="ml-8px text-12px text-gray-400"
                >开启后商品进入 storefront 首页「推荐商品」区块</span
              >
            </NFormItem>
            <NFormItem label="排序">
              <NInputNumber v-model:value="formData.sort" :precision="0" class="w-full" />
              <span class="ml-8px text-12px text-gray-400 whitespace-nowrap">小值靠前</span>
            </NFormItem>
          </NForm>

          <!-- 高级设置（第 5 步，内滚容器内） -->
          <NForm
            v-else-if="step === 5 && formData.product_property !== 'physical'"
            :model="formData"
            :disabled="editorLocked"
            label-placement="left"
            label-width="100"
          >
            <NFormItem label="发货模式">
              <NSelect v-model:value="formData.delivery_mode" :options="deliveryModeOptions" />
            </NFormItem>
            <NFormItem v-if="acgProduct" label="多件整单交付">
              <NSwitch v-model:value="formData.acg_whole_delivery" aria-label="异次元多件整单交付" />
              <span class="ml-8px text-12px text-gray-500">
                单件始终保留换行。开启后，异次元确认发货的多件内容合并展示，按购买件数标记已发货。
                请仅对每张卡含多行的商品开启。仅影响新订单，行数不足或缺少发货确认时转人工。
              </span>
            </NFormItem>
            <NFormItem label="导入去重">
              <NSwitch v-model:value="formData.dedup" />
              <span class="ml-8px text-12px text-gray-400">卡密导入时按内容去重</span>
            </NFormItem>
          </NForm>
        </NScrollbar>

        <!-- 第 3 步：商品描述（完全展开——封面/图集/编辑器整高可见，不内滚；弹窗整体上移） -->
        <div v-if="step === 3" class="px-12px">
          <NAlert
            v-if="contentProtection.cover || contentProtection.description"
            type="info"
            class="mb-12px"
          >
            本地内容保护：{{
              [
                contentProtection.cover ? "封面" : "",
                contentProtection.description ? "产品介绍" : "",
              ]
                .filter(Boolean)
                .join("、")
            }}。 可在「批量修改内容」中选择该商品并恢复跟随上游。
          </NAlert>
          <NForm :model="formData" :disabled="editorLocked" label-placement="top">
            <div class="flex flex-col gap-16px sm:flex-row sm:gap-24px">
              <NFormItem label="封面图" class="w-full sm:w-240px">
                <MediaField
                  :disabled="editorLocked"
                  v-model:value="formData.cover"
                  tip="建议 1:1，列表缩略图"
                />
              </NFormItem>
              <NFormItem label="详情图集" class="min-w-0 flex-1">
                <MediaField
                  :disabled="editorLocked"
                  v-model:value="formData.images"
                  multiple
                  tip="详情页轮播，可多选"
                />
              </NFormItem>
            </div>
            <NFormItem label="商品描述">
              <div class="w-full">
                <div v-if="editorLocked" class="break-words" v-html="formData.description" />
                <RichEditor
                  v-else
                  v-model="formData.description"
                  height="420px"
                  placeholder="商品详情（所见即所得；插图走素材库）"
                />
                <div class="mt-4px text-12px text-gray-400">
                  输出 HTML 入库前经服务端白名单 sanitize（防 XSS）；图片统一素材库可复用。
                </div>
              </div>
            </NFormItem>
          </NForm>
        </div>

        <NAlert v-if="step===4 && formData.product_kind==='sms_channel'" type="info">此商品的国家、服务和价格选项由供货端按页提供，无需创建 SKU 或下单控件。</NAlert>
        <!-- 第 4 步：规格与控件（面板内嵌——编辑态直接生效；创建态先保存商品） -->
        <div v-if="specsVisited && !isDynamicProduct" v-show="step === 4" class="px-12px">
          <template v-if="editingId">
            <NAlert type="info" class="mb-12px"
              >规格的「保存/全部保存/删除」及控件的「创建/更新/删除」会立即生效，关闭商品窗口不会撤销。其余未保存输入可通过取消放弃。</NAlert
            >
            <NCard size="small" title="SKU 多规格" class="mb-12px">
              <NAlert v-if="inventoryModePending" type="info" class="mb-12px">
                请先保存商品的库存管理设置，再重新打开规格调整库存。
              </NAlert>
              <SkuPanel
                ref="skuPanel"
                :key="editingId"
                :product-id="editingId"
                :physical="formData.product_property === 'physical'"
                :inventory-tracked="savedInventoryTracked"
                :base-physical-stock="Number(editingProduct?.physical_stock || 0)"
                :readonly="editorLocked"
                @persisted="independentlySaved = true"
              />
            </NCard>
            <NCard size="small" title="下单填写信息">
              <ControlPanel
                ref="controlPanel"
                :product-id="editingId"
                :physical="formData.product_property === 'physical'"
                :readonly="editorLocked"
                @persisted="independentlySaved = true"
              />
            </NCard>
          </template>
          <NCard v-else size="small" class="py-40px">
            <NEmpty :description="copySourceId ? '保存副本后可查看和修改复制的配置' : 'SKU 规格与下单控件挂在已保存的商品上'">
              <template #extra>
                <NButton type="primary" :loading="saving" @click="saveAndContinue">
                  保存商品并配置
                </NButton>
              </template>
            </NEmpty>
          </NCard>
        </div>
      </div>
      <template #footer>
        <div class="flex flex-col gap-8px sm:flex-row sm:items-center sm:justify-between">
          <span class="shrink-0 text-12px text-gray-400">第 {{ step }} / {{ stepCount }} 步</span>
          <NSpace justify="end">
            <NButton :disabled="editorBusy" @click="requestClose">取消</NButton>
            <NButton v-if="step > 1" :disabled="editorBusy" @click="stepPrev">上一步</NButton>
            <NButton v-if="step < stepCount" :disabled="editorBusy" :type="editingId && step === 3 ? 'default' : 'primary'" @click="stepNext"
              >下一步</NButton
            >
            <NButton
              v-if="!editorLocked && (step === stepCount || step === pluginStep - 1 || (editingId && step === 3))"
              type="primary"
              :disabled="editorBusy"
              :loading="saving"
              @click="handleSave"
            >
              {{ editingId ? "保存" : "创建" }}
            </NButton>
          </NSpace>
        </div>
      </template>
    </NModal>

    <!-- 分类管理（新建后自动选中当前表单分类） -->
    <CategoryModal
      v-model:show="showCategory"
      @refresh="loadCategories"
      @created="(id: number) => (formData.category_id = id)"
    />
    <!-- 评价管理抽屉 -->
    <ReviewsDrawer v-model:show="showReviews" :product="reviewProduct" />
  </div>
</template>

<style>
.product-management {
  min-height: 0;
}
.product-category-card {
  width: clamp(210px, 18vw, 260px);
  min-height: 0;
  align-self: flex-start;
  /* 使用后台实际的顶栏、标签栏和页脚尺寸，避免小高度窗口中被页脚遮挡。 */
  max-height: calc(
    100dvh - var(--soy-header-height, 56px) - var(--soy-tab-height, 48px) -
      var(--soy-footer-height, 72px) - 32px
  );
}

.product-quick-filters {
  display: flex;
  flex-wrap: wrap;
  column-gap: 16px;
}
.product-list-card .n-data-table {
  min-height: 260px;
}
.product-list-card > .n-card__content {
  padding: 12px 16px;
}
.product-advanced-filters {
  max-height: 150px;
  overflow-y: auto;
}
.product-list-card {
  min-height: 480px;
}
.product-category-scroll {
  flex: 1;
  min-height: 0;
  overflow: auto;
  scrollbar-width: thin;
  scrollbar-gutter: stable;
  padding-bottom: 4px;
}

@media (max-width: 767px) {
  .product-management {
    flex-direction: column;
    overflow: visible;
  }
  .product-category-card {
    width: 100%;
    max-height: 200px;
  }
  .product-list-card {
    flex: none;
    min-height: 600px;
  }
  .product-list-card .n-data-table {
    min-height: 260px;
  }
}

/* 商品描述步（第 3 步）：编辑器整高展开后弹窗整体上移，保证底部按钮可见 */
.product-editor-step-modal {
  transform: translateY(-4vh);
}

/* 分类树：图标前缀对齐 + 长名单行省略（悬停 title 看全名），多分类不眼花 */
.cat-node .n-tree-node-content__prefix {
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
}
.cat-node .n-tree-node-content {
  min-width: 0;
}
.cat-node.n-tree-node {
  height: auto;
}
.cat-prefix {
  font-size: 13px;
  line-height: 1;
}
.cat-node .n-tree-node-content__text {
  display: block;
  min-width: 0;
  max-width: none;
  white-space: normal;
  overflow-wrap: anywhere;
  line-height: 1.6;
  padding: 4px 0;
}
</style>
