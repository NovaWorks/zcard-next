<script setup lang="ts">
import {formatBaseExact} from "../api/client";
import { amountUnits, sameAmount, fractionalCent } from "../../../packages/money/precise";
import { computed, onBeforeUnmount, onMounted, nextTick, ref, watch } from "vue";
import { api, getToken, formatBaseDecimalTotal, formatBaseMoney } from "@/api/client";
import {
  quotePayment,
  createPayment,
  fetchPaymentChannels,
  getBalance,
  getMyLevel,
  me,
  getOrder,
  orderAccessLink,
  type Product,
  type CategoryItem,
} from "@/api";
import {
  buySocial,
  socialQuote,
  socialSchema,
  socialSchemaSupported,
  type SocialSchema,
  type SocialQuote,
} from "@/api/social";
import { applyLocaleConfig, t as $t, uiText } from "@/i18n";
import { newRequestId } from "../../../packages/request-id";
import { useBranding } from "@/branding";
import CategoryIcon from "@/components/CategoryIcon.vue";
import CaptchaInput from "@/components/CaptchaInput.vue";
import { guestCheckoutAllowed, publicConfig } from "@/config";
import brandIllustration from "@/assets/login-brand.svg";
import {
  batchParameters,
  importProductLinks,
  supportsProductBatch,
  randomQuantity,
  MAX_BATCH_ROWS,
  type ProductBatchRow,
  quoteTotal, quoteExact, quoteUnits,
  walletQuoteMatches,
  validateParameters,
  type PurchaseIntent,
} from "./model";

const { siteName, siteLogo } = useBranding();
const descriptionInitiallyOpen = window.matchMedia("(min-width: 601px)").matches;

interface ServicePage {
  slug: string;
  page_key: string;
  title: string;
  items: Product[];
  categories: CategoryItem[];
  total: number;
  page: number;
  page_size: number;
}
const slug = window.location.pathname.endsWith("/service.html")
  ? new URLSearchParams(window.location.search).get("slug") || ""
  : decodeURIComponent(window.location.pathname).replace(/^\/+|\/+$/g, "");
const mode = ref<"single" | "batch">("single"),
  directory = ref<ServicePage>(),
  loading = ref(true),
  busy = ref(false),
  error = ref("");
const keyword = ref(""),
  categoryId = ref(0),
  page = ref(1),
  selectedId = ref(0),
  schema = ref<SocialSchema>();
const values = ref<Record<string, string>>({}),
  fieldsError = ref<Record<string, string>>({}),
  batchRows = ref<ProductBatchRow[]>([{ id: newRequestId(), link: "", quantity: "" }]);
const batchQuantityMode = ref<"different" | "random" | "same">("same"),
  fixedQuantity = ref(""),
  randomMin = ref(""),
  randomMax = ref(""),
  importText = ref("");
const quoting = ref(false),
  guestContact = ref(""),
  legacyPurchase = ref(false),
  paymentMode = ref<"wallet" | "online">(getToken() ? "wallet" : "online"),
  captchaID = ref(""),
  captchaCode = ref(""),
  captchaInput = ref<InstanceType<typeof CaptchaInput>>();
const captchaRequired = computed(() => {
  if (loggedIn.value || requiresPurchaseLogin.value) return false;
  try {
    const value = publicConfig.value?.entries.find(entry => entry.key === "security.captcha_order")?.value_json;
    return JSON.parse(value || "false") === true;
  } catch { return false; }
});
const batchAvailable = computed(() => !!schema.value && supportsProductBatch(schema.value));
let quoteVersion = 0,
  quoteTimer: ReturnType<typeof setTimeout> | undefined;
const rows = ref<PurchaseIntent[]>([]),
  validationErrors = ref<string[]>([]),
  committed = ref(false),
  now = ref(Date.now());
const username = ref(""),
  userId = ref(""),
  memberLevel = ref(""),
  balance = ref<number>(),
  memberReady = ref(false);
const ownerToken = getToken();
let closed = false,
  requestVersion = 0,
  schemaVersion = 0,
  searchTimer: ReturnType<typeof setTimeout> | undefined,
  clock: ReturnType<typeof setInterval> | undefined;
const loggedIn = computed(() => !!userId.value && !!ownerToken);
const selected = computed(() =>
  directory.value?.items.find((item) => Number(item.id) === selectedId.value),
);
const locked = computed(
  () => committed.value && rows.value.some((row) => !row.paid && !row.terminal),
);
const total = computed(() => {
  try {
    return quoteTotal(rows.value);
  } catch {
    return 0;
  }
});
const balanceExact = ref<string>();
const totalExact=computed(()=>quoteExact(rows.value));
const requiresWallet=computed(()=>fractionalCent(totalExact.value));
const money = (cents: number) => formatBaseMoney(cents, 2);
const calculatedTotal = computed(() => formatBaseDecimalTotal(rows.value.map(row => row.calculatedAmount)));
const paidTotal = computed(() => quoteTotal(rows.value.filter((row) => row.paid)));
const allPaid = computed(() => rows.value.length > 0 && rows.value.every((row) => row.paid));
const stale = computed(
  () => !committed.value && rows.value.some((row) => Number(row.expiresAt) * 1000 <= now.value),
);
const requiresPurchaseLogin = computed(() => !loggedIn.value && !committed.value && !guestCheckoutAllowed());
const canPay = computed(
  () =>
    memberReady.value &&
    !requiresPurchaseLogin.value &&
    rows.value.length > 0 &&
    !busy.value &&
    !loading.value &&
    !quoting.value &&
    !allPaid.value &&
    (committed.value ? rows.value.some((row) => !row.paid && !row.terminal) : !stale.value) &&
    (loggedIn.value
      ? paymentMode.value !== "wallet" ||
        committed.value ||
        (balance.value !== undefined && amountUnits(balanceExact.value,balance.value)! >= quoteUnits(rows.value))
      : !requiresWallet.value && /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(guestContact.value.trim()) &&
        (!captchaRequired.value || committed.value || !!captchaCode.value)),
);
const loginURL = computed(() => "/login?redirect=" + encodeURIComponent("/" + slug));
const storageKey = computed(
  () => `zcard_social_page:${userId.value || "guest"}:${slug}:${directory.value?.page_key || ""}`,
);
const publicSchema = computed(
  () => selected.value?.social_schema as unknown as SocialSchema | undefined,
);
const reference = (product: Product) => {
  const display = (product.social_schema as any)?.display_price;
  return display?.amount_cents > 0 && display?.quantity > 0
    ? `${money(Number(display.amount_cents))} / ${Number(display.quantity)}`
    : $t("实时报价");
};
function sameOwner() {
  return !closed && (getToken() || "") === (ownerToken || "");
}
function assertOwner() {
  if (!sameOwner()) throw new Error($t("登录账号已变化，请重新打开页面"));
}
function save() {
  assertOwner();
  try {
    sessionStorage.setItem(
      storageKey.value,
      JSON.stringify({
        version: 2,
        legacy: legacyPurchase.value,
        guestContact: guestContact.value,
        paymentMode: paymentMode.value,
        rows: rows.value,
        mode: mode.value,
      }),
    );
  } catch {
    throw new Error($t("无法保存订单请求，请允许浏览器存储后重试"));
  }
}
function restore() {
  try {
    const saved = JSON.parse(sessionStorage.getItem(storageKey.value) || "null");
    if (
      ![1, 2].includes(saved?.version) ||
      !Array.isArray(saved.rows) ||
      !saved.rows.length ||
      saved.rows.length > 20
    )
      return;
    if (
      !saved.rows.every(
        (row: PurchaseIntent) =>
          Number.isSafeInteger(row.productId) &&
          row.productId > 0 &&
          typeof row.quoteId === "string" &&
          typeof row.requestId === "string" &&
          Number.isSafeInteger(row.amount) &&
          row.amount > 0 &&
          (row.orderNo === undefined || typeof row.orderNo === "string"),
      )
    )
      return;
    quoteTotal(saved.rows);
    rows.value = saved.rows;
    legacyPurchase.value = saved.version === 1 || saved.legacy === true;
    guestContact.value = typeof saved.guestContact === "string" ? saved.guestContact : "";
    paymentMode.value = saved.paymentMode === "online" || !ownerToken ? "online" : "wallet";
    selectedId.value = saved.rows[0].productId;
    committed.value = true;
    mode.value = saved.mode === "batch" ? "batch" : "single";
  } catch {
    /* A malformed draft is never submitted. */
  }
}
function reset() {
  if (busy.value || locked.value) return;
  rows.value = [];
  committed.value = false;
  error.value = "";
  validationErrors.value = [];
  legacyPurchase.value = false;
  try {
    sessionStorage.removeItem(storageKey.value);
  } catch {}
  scheduleQuote();
}
function invalidate() {
  if (committed.value) return;
  quoteVersion++;
  if (quoteTimer) clearTimeout(quoteTimer);
  quoting.value = false;
  rows.value = [];
  error.value = "";
  validationErrors.value = [];
  scheduleQuote();
}
function scheduleQuote() {
  if (quoteTimer) clearTimeout(quoteTimer);
  if (closed || committed.value || busy.value || loading.value || !schema.value?.purchasable)
    return;
  const version = quoteVersion;
  quoteTimer = setTimeout(() => {
    if (version !== quoteVersion) return;
    void (mode.value === "single" ? quoteSingle() : quoteBatch());
  }, 450);
}
function changeMode(next: "single" | "batch") {
  if (busy.value || locked.value || (next === "batch" && !batchAvailable.value)) return;
  if (committed.value) reset();
  mode.value = next;
  invalidate();
}
function addBatchRow() {
  if (batchRows.value.length >= MAX_BATCH_ROWS) return;
  const id = newRequestId();
  batchRows.value.push({
    id,
    link: "",
    quantity: schema.value ? values.value[schema.value.quantity.field || "quantity"] || "" : "",
  });
  void nextTick(() => document.getElementById("batch-link-" + id)?.focus());
  assignQuantities();
  invalidate();
}
function assignQuantities() {
  if (batchQuantityMode.value !== "random" || !schema.value) return;
  try {
    for (const row of batchRows.value)
      row.quantity = randomQuantity(schema.value, randomMin.value, randomMax.value);
  } catch {
    /* The range is validated before requesting quotes. */
  }
}
function importBatch() {
  try {
    const imported = importProductLinks(importText.value);
    const existing = batchRows.value.filter((row) => row.link.trim());
    if (existing.length + imported.length > MAX_BATCH_ROWS)
      throw new Error($t("每批最多 20 单，请分批提交"));
    if (imported.some((row) => row.quantity)) batchQuantityMode.value = "different";
    batchRows.value = [
      ...existing,
      ...imported.map((row) => ({
        ...row,
        id: newRequestId(),
        quantity: row.quantity || fixedQuantity.value,
      })),
    ];
    assignQuantities();
    importText.value = "";
    invalidate();
  } catch (e) {
    error.value = e instanceof Error ? uiText(e.message) : $t("导入失败");
  }
}
function quantityFor(row: ProductBatchRow) {
  return batchQuantityMode.value === "same" ? fixedQuantity.value : row.quantity;
}
watch([batchQuantityMode, fixedQuantity, randomMin, randomMax], () => {
  assignQuantities();
  invalidate();
});
async function refreshMember() {
  if (!ownerToken) {
    memberReady.value = true;
    return;
  }
  const identity = await me();
  if (!sameOwner()) return;
  if (identity.data) {
    username.value = identity.data.username;
    userId.value = String(identity.data.user_id);
  }
  const [wallet, level] = await Promise.all([getBalance(), getMyLevel()]);
  if (!sameOwner()) return;
  if (wallet.data) {balance.value = Number(wallet.data.available_cents);balanceExact.value=wallet.data.available_amount;}
  memberLevel.value = level.data?.current?.name || $t("普通会员");
  memberReady.value = true;
}
async function loadDirectory() {
  const version = ++requestVersion;
  loading.value = true;
  error.value = "";
  const result = await api.get<ServicePage>(`/social-pages/${encodeURIComponent(slug)}`, {
    keyword: keyword.value,
    category_id: categoryId.value,
    page: page.value,
    page_size: 100,
  });
  if (closed || version !== requestVersion) return;
  loading.value = false;
  if (!result.data) {
    error.value = result.error || $t("无法读取服务页面");
    return;
  }
  result.data.items ??= [];
  result.data.categories ??= [];
  result.data.total ??= 0;
  if (directory.value?.page_key && directory.value.page_key !== result.data.page_key) {
    if (locked.value) {
      error.value = $t("页面绑定已变更，请重新打开页面");
      return;
    }
    reset();
    selectedId.value = 0;
  }
  directory.value = result.data;
  document.title = result.data.title;
  if (!locked.value && !result.data.items.some((item) => Number(item.id) === selectedId.value))
    selectedId.value = Number(result.data.items[0]?.id || 0);
  if (!locked.value) scheduleQuote();
}
async function selectService() {
  const version = ++schemaVersion;
  schema.value = undefined;
  values.value = {};
  fieldsError.value = {};
  invalidate();
  if (!selectedId.value) return;
  const result = await socialSchema(selectedId.value, slug);
  if (!sameOwner() || version !== schemaVersion) return;
  if (result.data && socialSchemaSupported(result.data)) {
    schema.value = result.data;
    const quantity = result.data.quantity;
    if (quantity.mode === "explicit")
      values.value[quantity.field || "quantity"] = String(
        quantity.min ??
          result.data.fields.find((field) => field.key === (quantity.field || "quantity"))?.min ??
          1,
      );
    fixedQuantity.value = values.value[quantity.field || "quantity"] || "";
    randomMin.value = fixedQuantity.value;
    randomMax.value = fixedQuantity.value;
    batchRows.value = [{ id: newRequestId(), link: "", quantity: fixedQuantity.value }];
    if (!supportsProductBatch(result.data)) mode.value = "single";
    scheduleQuote();
  } else error.value = result.error || $t("暂不支持此服务规则");
}
function update(key: string, value: string) {
  values.value = { ...values.value, [key]: value };
  fieldsError.value = { ...fieldsError.value, [key]: "" };
  invalidate();
}
function intent(
  productId: number,
  name: string,
  quote: SocialQuote,
): PurchaseIntent {
  const row = {
    productId,
    name,
    quoteId: quote.quote_id,
    requestId: newRequestId(),
    amount: Number(quote.amount_cents),
    calculatedAmount: quote.calculated_amount,
    payableAmount: quote.payable_amount,
    expiresAt: Number(quote.expires_at),
    details: [] as { label: string; value: string }[],
  };
  quoteTotal([row]);
  return row;
}
async function quoteSingle() {
  if (requiresPurchaseLogin.value) return;
  if (
    !schema.value ||
    busy.value ||
    quoting.value ||
    loading.value ||
    committed.value ||
    !schema.value.purchasable
  )
    return;
  const version = schemaVersion,
    quoteID = quoteVersion,
    productId = selectedId.value,
    name = selected.value?.name || `S${selectedId.value}`;
  const invalid = validateParameters(schema.value, values.value);
  fieldsError.value = Object.fromEntries(
    Object.entries(invalid).filter(([key]) => !!values.value[key]),
  );
  if (Object.keys(invalid).length) return;
  quoting.value = true;
  error.value = "";
  try {
    const params: Record<string, string> = {};
    for (const field of schema.value.fields) {
      const value = values.value[field.key];
      if (value !== undefined && (value !== "" || field.required)) params[field.key] = value;
    }
    const result = await socialQuote(selectedId.value, schema.value.revision, params, slug);
    assertOwner();
    if (quoteID !== quoteVersion || version !== schemaVersion || productId !== selectedId.value)
      return;
    if (!result.data) throw new Error(result.error || $t("报价失败，请重试"));
    const row = intent(productId, name, result.data);
    row.details = schema
      .value!.fields.filter((field) => params[field.key] !== undefined)
      .map((field) => ({ label: field.label, value: params[field.key] }));
    rows.value = [row];
    now.value = Date.now();
  } catch (e) {
    if (sameOwner() && quoteID === quoteVersion)
      error.value = e instanceof Error ? e.message : $t("报价失败，请重试");
  } finally {
    if (quoteID === quoteVersion) quoting.value = false;
  }
}
async function quoteBatch() {
  if (requiresPurchaseLogin.value) return;
  if (
    !schema.value ||
    !selected.value ||
    !batchAvailable.value ||
    busy.value ||
    quoting.value ||
    loading.value ||
    committed.value
  )
    return;
  const version = quoteVersion,
    productId = selectedId.value,
    rules = schema.value;
  const inputs = batchRows.value.filter((row) => row.link.trim());
  if (!inputs.length) return;
  if (inputs.length > MAX_BATCH_ROWS) {
    error.value = $t("每批最多 20 单，请分批提交");
    return;
  }
  try {
    if (batchQuantityMode.value === "random")
      randomQuantity(rules, randomMin.value, randomMax.value, () => 0);
    const parameters = inputs.map((row, index) => {
      try {
        return batchParameters(rules, {
          productId,
          line: index + 1,
          link: row.link.trim(),
          quantity: quantityFor(row),
        });
      } catch (e) {
        throw new Error(
          `${$t("第 {0} 行", [index + 1])}：${e instanceof Error ? uiText(e.message) : $t("校验失败")}`,
        );
      }
    });
    quoting.value = true;
    error.value = "";
    const prepared: PurchaseIntent[] = [];
    for (const params of parameters) {
      if (version !== quoteVersion || !sameOwner()) return;
      const result = await socialQuote(productId, rules.revision, params, slug);
      assertOwner();
      if (version !== quoteVersion) return;
      if (!result.data) throw new Error(result.error || $t("报价失败，请重试"));
      const row = intent(productId, selected.value!.name, result.data);
      row.details = rules.fields
        .filter((field) => params[field.key] !== undefined)
        .map((field) => ({ label: field.label, value: params[field.key] }));
      prepared.push(row);
    }
    quoteTotal(prepared);
    rows.value = prepared;
    now.value = Date.now();
  } catch (e) {
    if (sameOwner() && version === quoteVersion)
      error.value = e instanceof Error ? e.message : $t("报价失败，请重试");
  } finally {
    if (version === quoteVersion) quoting.value = false;
  }
}
async function purchaseLegacy() {
  if (!canPay.value) return;
  busy.value = true;
  error.value = "";
  try {
    assertOwner();
    const currentPage = await api.get<ServicePage>(`/social-pages/${encodeURIComponent(slug)}`, {
      page_size: 1,
    });
    assertOwner();
    if (!currentPage.data || currentPage.data.page_key !== directory.value?.page_key)
      throw new Error($t("页面绑定已变更，请重新打开页面"));
    const channels = await fetchPaymentChannels();
    assertOwner();
    const wallet = channels.data?.channels?.find(
      (channel) => channel.driver === "wallet" && !Number(channel.fee || 0),
    );
    if (!wallet) throw new Error(channels.error || $t("请联系商户启用免手续费余额支付"));
    committed.value = true;
    save();
    for (const row of rows.value) {
      if (row.paid || row.terminal) continue;
      assertOwner();
      row.error = "";
      save();
      try {
        if (!row.orderNo) {
          const created = await buySocial(row.productId, row.quoteId, row.requestId, slug);
          assertOwner();
          if (!created.data) {
            if (created.status === 400 || created.status === 404) row.terminal = true;
            throw new Error(created.error || $t("结果尚未确认，请使用原请求重试"));
          }
          row.orderNo = created.data.order_no;
          save();
          if ((Number(created.data.total_cents) !== row.amount || (row.payableAmount!==undefined && !sameAmount(created.data.total_amount,row.payableAmount))))
            throw new Error($t("订单金额与报价不一致，请联系客服核对"));
        }
        const order = await api.get<{ status: string; total_amount?:string; total_cents: number }>(
          `/orders/${encodeURIComponent(row.orderNo)}`,
        );
        assertOwner();
        if (!order.data) throw new Error(order.error || $t("无法读取订单，请重试"));
        if (["canceled", "expired"].includes(order.data.status)) {
          row.terminal = true;
          throw new Error($t("原订单已取消或过期，请重新报价"));
        }
        if (order.data.status !== "pending_payment") {
          row.paid = true;
          save();
          continue;
        }
        if ((Number(order.data.total_cents) !== row.amount || (row.payableAmount!==undefined && !sameAmount(order.data.total_amount,row.payableAmount))))
          throw new Error($t("订单金额与报价不一致，请联系客服核对"));
        row.channel = wallet.code;
        save();
        const paymentQuote = await quotePayment({
          order_no: row.orderNo,
          channel: row.channel,
        });
        assertOwner();
        if (!paymentQuote.data) throw new Error(paymentQuote.error || $t("无法确认付款金额"));
        if (!walletQuoteMatches(paymentQuote.data, row.amount, row.payableAmount))
          throw new Error($t("付款金额已变化，请核对订单后重试"));
        const paid = await createPayment(
          row.orderNo,
          row.channel,
          undefined,
          paymentQuote.data.quote_key,
        );
        assertOwner();
        if (paid.error) throw new Error(paid.error);
        // The wallet response can be lost; the next retry reads this same order first.
        const confirmed = await api.get<{ status: string }>(
          `/orders/${encodeURIComponent(row.orderNo)}`,
        );
        assertOwner();
        if (!confirmed.data || confirmed.data.status === "pending_payment")
          throw new Error(confirmed.error || $t("付款结果待确认，请继续原订单"));
        if (["canceled", "expired"].includes(confirmed.data.status)) {
          row.terminal = true;
          throw new Error($t("原订单已取消或过期"));
        }
        row.paid = true;
      } catch (e) {
        assertOwner();
        row.error = e instanceof Error ? e.message : $t("结果尚未确认，请使用原请求重试");
      }
      save();
    }
    const walletBalance = await getBalance();
    if (sameOwner() && walletBalance.data)
      {balance.value = Number(walletBalance.data.available_cents);balanceExact.value=walletBalance.data.available_amount;}
  } catch (e) {
    if (sameOwner()) error.value = e instanceof Error ? e.message : $t("请使用原请求重试");
  } finally {
    busy.value = false;
  }
}
async function purchase() {
  if (legacyPurchase.value) {
    await purchaseLegacy();
    return;
  }
  if (!canPay.value) return;
  const group = rows.value[0],
    amount = total.value;
  if (rows.value.some((row) => row.productId !== group.productId)) return;
  busy.value = true;
  error.value = "";
  try {
    assertOwner();
    if (!committed.value) {
      const current = await api.get<ServicePage>(`/social-pages/${encodeURIComponent(slug)}`, {
        page_size: 1,
      });
      assertOwner();
      if (current.data?.page_key !== directory.value?.page_key)
        throw new Error($t("页面绑定已变更，请重新打开页面"));
    }
    // Persist the original request before sending; keep verification mounted until the reply.
    save();
    if (!group.orderNo) {
      const extra = {
        guest_contact: guestContact.value.trim().toLowerCase(),
        captcha_id: captchaID.value,
        captcha_code: captchaCode.value,
        ...(rows.value.length > 1 ? { quote_ids: rows.value.map((row) => row.quoteId) } : {}),
      };
      const created = await buySocial(
        group.productId,
        rows.value.length === 1 ? group.quoteId : "",
        group.requestId,
        slug,
        extra,
      );
      assertOwner();
      committed.value = true;
      if (!created.data) {
        if (/(captcha|turnstile|geetest)/i.test(created.reason || "")) {
          captchaCode.value = "";
          captchaInput.value?.refresh();
        } else if (created.status === 400 || created.status === 404)
          rows.value.forEach((row) => (row.terminal = true));
        throw new Error(created.error || $t("结果尚未确认，请使用原请求重试"));
      }
      rows.value.forEach((row) => (row.orderNo = created.data!.order_no));
      save();
      if ((Number(created.data.total_cents) !== amount || (totalExact.value!==undefined && !sameAmount(created.data.total_amount,totalExact.value))))
        throw new Error($t("订单金额与报价不一致，请联系客服核对"));
    }
    const order = await getOrder(group.orderNo!);
    assertOwner();
    if (!order.data) throw new Error(order.error || $t("无法读取订单，请重试"));
    if (["canceled", "expired"].includes(order.data.status)) {
      rows.value.forEach((row) => (row.terminal = true));
      throw new Error($t("原订单已取消或过期，请重新报价"));
    }
    if (order.data.status !== "pending_payment") {
      rows.value.forEach((row) => (row.paid = true));
      save();
      return;
    }
    if ((Number(order.data.total_cents) !== amount || (totalExact.value!==undefined && !sameAmount(order.data.total_amount,totalExact.value))))
      throw new Error($t("订单金额与报价不一致，请联系客服核对"));
    if (!loggedIn.value || paymentMode.value === "online" && !requiresWallet.value) {
      save();
      window.location.assign(`/payment/${encodeURIComponent(group.orderNo!)}`);
      return;
    }
    const channels = await fetchPaymentChannels();
    assertOwner();
    const wallet = channels.data?.channels?.find(
      (channel) => channel.driver === "wallet" && !Number(channel.fee || 0),
    );
    if (!wallet) throw new Error(channels.error || $t("请联系商户启用免手续费余额支付"));
    const quote = await quotePayment({ order_no: group.orderNo!, channel: wallet.code });
    assertOwner();
    if (!quote.data || !walletQuoteMatches(quote.data, amount, totalExact.value))
      throw new Error(quote.error || $t("付款金额已变化，请核对订单后重试"));
    const paid = await createPayment(group.orderNo!, wallet.code, undefined, quote.data.quote_key);
    assertOwner();
    if (paid.error) throw new Error(paid.error);
    const confirmed = await getOrder(group.orderNo!);
    assertOwner();
    if (
      !confirmed.data ||
      ["pending_payment", "canceled", "expired"].includes(confirmed.data.status)
    )
      throw new Error(confirmed.error || $t("付款结果待确认，请继续原订单"));
    rows.value.forEach((row) => (row.paid = true));
    save();
    const walletBalance = await getBalance();
    if (sameOwner() && walletBalance.data)
      {balance.value = Number(walletBalance.data.available_cents);balanceExact.value=walletBalance.data.available_amount;}
  } catch (e) {
    if (sameOwner()) {
      error.value = e instanceof Error ? e.message : $t("请使用原请求重试");
      if (committed.value) {
        try { save(); } catch {}
      }
    }
  } finally {
    busy.value = false;
  }
}
function search() {
  if (busy.value || locked.value) return;
  if (searchTimer) clearTimeout(searchTimer);
  searchTimer = setTimeout(() => {
    page.value = 1;
    void loadDirectory();
  }, 250);
}
function filter() {
  if (busy.value || locked.value) return;
  page.value = 1;
  invalidate();
  void loadDirectory();
}
function tokenChanged(event: StorageEvent) {
  if (event.key === "zcard_token" && !sameOwner()) window.location.reload();
}
watch(selectedId, () => {
  if (!locked.value) void selectService();
});
watch(stale, (value) => {
  if (value && !committed.value) invalidate();
});
watch(loggedIn, () => {
  if (!locked.value) void selectService();
});
onMounted(async () => {
  window.addEventListener("storage", tokenChanged);
  clock = setInterval(() => (now.value = Date.now()), 1000);
  const config = await api.get<{
    entries: { key: string; value_json: string }[];
  }>("/config");
  if (config.data) applyLocaleConfig(config.data.entries);
  await Promise.all([refreshMember(), loadDirectory()]);
  if (directory.value?.page_key) restore();
});
onBeforeUnmount(() => {
  closed = true;
  requestVersion++;
  schemaVersion++;
  if (searchTimer) clearTimeout(searchTimer);
  if (quoteTimer) clearTimeout(quoteTimer);
  quoteVersion++;
  if (clock) clearInterval(clock);
  window.removeEventListener("storage", tokenChanged);
});
</script>

<template>
  <main class="service-page" :aria-label="directory?.title || $t('在线服务')">
    <nav class="service-breadcrumb">
      <a href="/"><img src="/service-page/icons/arrow-left.svg" alt="" />{{ $t("返回商城") }}</a
      ><span>/</span><span>{{ directory?.title || $t("在线服务") }}</span>
    </nav>
    <aside class="service-brand" :aria-label="$t('会员信息')">
      <img class="service-brand-art" :src="brandIllustration" alt="" aria-hidden="true" />
      <a class="service-brand-identity" href="/">
        <img v-if="siteLogo" :src="siteLogo" alt="" />
        <span v-else class="service-brand-monogram" aria-hidden="true">{{
          siteName.slice(0, 1)
        }}</span>
        <strong>{{ siteName }}</strong>
      </a>
      <div class="service-brand-heading">
        <p class="service-brand-label">{{ $t("在线服务") }}</p>
        <h1>{{ directory?.title || $t("在线服务") }}</h1>
        <p>{{ $t("选择服务，填写资料，确认价格后下单。") }}</p>
      </div>
      <section class="service-account" :aria-label="$t('会员信息')">
        <div class="account-card">
          <span class="account-icon"><img src="/service-page/icons/user.svg" alt="" /></span>
          <div>
            <small>{{ $t("会员账号") }}</small
            ><strong v-if="loggedIn">{{ username }}</strong
            ><a v-else :href="loginURL">{{ memberReady ? $t("登录") : $t("读取中…") }}</a>
            <span class="account-mobile-level">{{ loggedIn ? memberLevel : $t("无需注册") }}</span>
          </div>
        </div>
        <div class="account-card">
          <span class="account-icon"><img src="/service-page/icons/award.svg" alt="" /></span>
          <div>
            <small>{{ $t("会员等级") }}</small
            ><strong>{{ loggedIn ? memberLevel : $t("无需注册") }}</strong>
          </div>
        </div>
        <div class="account-card">
          <span class="account-icon"><img src="/service-page/icons/tag.svg" alt="" /></span>
          <div>
            <small>{{ $t("服务价格") }}</small
            ><strong>{{ $t("以实时报价为准") }}</strong>
          </div>
        </div>
        <div class="account-card">
          <span class="account-icon"><img src="/service-page/icons/wallet.svg" alt="" /></span>
          <div>
            <small>{{ loggedIn ? $t("账户余额") : $t("付款方式") }}</small
            ><strong>{{
              loggedIn ? (balance === undefined ? "—" : formatBaseExact(balanceExact,balance)) : $t("在线支付")
            }}</strong>
          </div>
          <a
            v-if="loggedIn"
            class="recharge-link"
            href="/member?tab=recharge"
            :aria-label="$t('余额充值')"
            ><img src="/service-page/icons/plus.svg" alt=""
          /></a>
        </div>
      </section>
      <a
        class="service-brand-orders"
        :href="loggedIn ? '/member?tab=orders' : '/fetch'"
        :aria-label="$t('订单记录')"
      >
        <img src="/service-page/icons/list.svg" alt="" />
        <span>{{ $t("订单记录") }}</span>
        <img src="/service-page/icons/arrow-right.svg" alt="" />
      </a>
    </aside>
    <section class="service-panel" :aria-busy="busy || loading">
      <header class="service-panel-heading">
        <div>
          <p>{{ $t("自动获取最新价格") }}</p>
          <h2>{{ $t("服务下单") }}</h2>
        </div>
        <span class="service-panel-label">{{ loggedIn ? $t("会员下单") : $t("游客下单") }}</span>
      </header>
      <p v-if="error" class="service-error" role="alert">
        {{ uiText(error) }}
        <button
          v-if="!committed && !quoting"
          class="text-button"
          @click="directory ? scheduleQuote() : loadDirectory()"
        >
          {{ $t("重试") }}
        </button>
      </p>
      <p v-if="loading && !directory" class="service-empty" role="status">
        {{ $t("正在读取服务…") }}
      </p>
      <template v-if="directory">
        <label class="service-search"
          ><img src="/service-page/icons/search.svg" alt="" /><input
            v-model="keyword"
            :disabled="busy || locked"
            :aria-label="$t('搜索服务名称或本站编号')"
            :placeholder="$t('搜索服务名称或本站编号')"
            maxlength="100"
            @input="search"
        /></label>
        <div class="platform-grid service-categories" :aria-label="$t('商品分类')">
          <button
            :disabled="busy || locked"
            :aria-pressed="categoryId === 0"
            :class="{ selected: categoryId === 0 }"
            @click="
              categoryId = 0;
              filter();
            "
          >
            <img src="/service-page/icons/list.svg" alt="" />{{ $t("全部服务") }}
          </button>
          <button
            v-for="category in directory.categories"
            :key="category.id"
            :disabled="busy || locked"
            :aria-pressed="categoryId === Number(category.id)"
            :class="{ selected: categoryId === Number(category.id) }"
            @click="
              categoryId = Number(category.id);
              filter();
            "
          >
            <CategoryIcon :icon="category.icon" /><span>{{ category.name }}</span>
          </button>
        </div>
        <div class="service-selectors">
          <label
            >{{ $t("服务")
            }}<select v-model="selectedId" :disabled="busy || locked || loading">
              <option v-if="!directory.items.length" :value="0">{{ $t("暂无匹配服务") }}</option>
              <option
                v-for="product in directory.items"
                :key="product.id"
                :value="Number(product.id)"
              >
                {{ `S${product.id} · ${product.name} · ${reference(product)}` }}
              </option>
            </select></label
          >
        </div>
        <div v-if="directory.total > directory.page_size" class="service-pagination">
          <button
            :disabled="busy || locked || loading || page <= 1"
            @click="
              page--;
              loadDirectory();
            "
          >
            {{ $t("上一页") }}</button
          ><span>{{ page }} / {{ Math.ceil(Number(directory.total) / directory.page_size) }}</span
          ><button
            :disabled="busy || locked || loading || page * directory.page_size >= directory.total"
            @click="
              page++;
              loadDirectory();
            "
          >
            {{ $t("下一页") }}
          </button>
        </div>
        <div
          v-if="selected"
          class="service-order-layout"
          :class="{ 'has-form': schema?.purchasable && !committed }"
        >
          <section class="service-description">
            <details
              :key="selected.id"
              :open="descriptionInitiallyOpen"
              class="service-description-details"
            >
              <summary class="description-title">
                <strong>{{ $t("服务说明") }}</strong
                ><span>{{ $t("本站服务编号") }}：S{{ selected.id }}</span>
              </summary>
              <div
                v-if="selected.description"
                class="description-body"
                tabindex="0"
                :aria-label="$t('服务说明')"
                v-html="selected.description"
              ></div>
              <p v-else>{{ $t("商家尚未提供服务说明") }}</p>
            </details>
            <dl v-if="schema || publicSchema">
              <div>
                <dt>{{ $t("数量范围") }}：</dt>
                <dd>
                  {{ (schema || publicSchema)?.quantity.min ?? "—" }} –
                  {{ (schema || publicSchema)?.quantity.max ?? "—" }}
                </dd>
              </div>
              <div>
                <dt>{{ $t("补充") }}：</dt>
                <dd>
                  {{ (schema || publicSchema)?.refill ? $t("支持") : $t("不支持") }}
                </dd>
              </div>
              <div>
                <dt>{{ $t("取消") }}：</dt>
                <dd>
                  {{ (schema || publicSchema)?.cancel ? $t("支持") : $t("不支持") }}
                </dd>
              </div>
              <div>
                <dt>{{ $t("滴灌") }}：</dt>
                <dd>
                  {{
                    (schema || publicSchema)?.fields.some((field) => field.key === "runs")
                      ? $t("支持")
                      : $t("不支持")
                  }}
                </dd>
              </div>
            </dl>
          </section>

          <p v-if="schema && !schema.purchasable" class="service-error">
            {{ schema.unavailable_reason || $t("当前服务暂不可购买") }}
          </p>
          <form
            v-if="schema?.purchasable && !committed"
            class="service-order-form"
            @submit.prevent="purchase"
          >
            <div class="service-form-heading">
              <h3>{{ $t("填写下单信息") }}</h3>
              <div class="service-tabs" :aria-label="$t('下单方式')">
                <button
                  type="button"
                  :aria-pressed="mode === 'single'"
                  :disabled="busy || locked"
                  :class="{ selected: mode === 'single' }"
                  @click="changeMode('single')"
                >
                  {{ $t("单笔下单") }}</button
                ><button
                  type="button"
                  :aria-pressed="mode === 'batch'"
                  :disabled="busy || locked || !batchAvailable"
                  :class="{ selected: mode === 'batch' }"
                  @click="changeMode('batch')"
                >
                  {{ $t("批量下单") }}
                </button>
              </div>
            </div>
            <p v-if="!batchAvailable" class="batch-help">
              {{ $t("此服务需填写完整资料，请使用单笔下单。") }}
            </p>
            <div v-show="mode === 'single'" class="service-single-fields">
              <fieldset :disabled="busy || committed">
                <div v-for="field in schema.fields" :key="field.key" class="service-field">
                  <label :for="'service-' + field.key"
                    >{{ field.label
                    }}<span v-if="!field.required">（{{ $t("选填") }}）</span></label
                  >
                  <textarea
                    v-if="field.type === 'lines'"
                    :id="'service-' + field.key"
                    :value="values[field.key] || ''"
                    rows="5"
                    :maxlength="field.max_length"
                    :placeholder="field.placeholder"
                    :aria-invalid="!!fieldsError[field.key]"
                    @input="update(field.key, ($event.target as HTMLTextAreaElement).value)"
                  ></textarea>
                  <select
                    v-else-if="field.type === 'enum'"
                    :id="'service-' + field.key"
                    :value="values[field.key] || ''"
                    :aria-invalid="!!fieldsError[field.key]"
                    @change="update(field.key, ($event.target as HTMLSelectElement).value)"
                  >
                    <option value="">{{ $t("请选择") }}</option>
                    <option v-for="option in field.options" :key="option" :value="option">
                      {{ option }}
                    </option>
                  </select>
                  <input
                    v-else
                    :id="'service-' + field.key"
                    :type="
                      field.type === 'integer' ? 'number' : field.type === 'url' ? 'url' : 'text'
                    "
                    :value="values[field.key] || ''"
                    :min="field.min"
                    :max="field.max"
                    :step="field.type === 'integer' ? 'any' : undefined"
                    :maxlength="field.max_length"
                    :placeholder="
                      field.placeholder ||
                      (field.type === 'url'
                        ? $t('请输入目标 HTTP/HTTPS 链接')
                        : field.type === 'date'
                          ? 'DD/MM/YYYY'
                          : '')
                    "
                    :aria-invalid="!!fieldsError[field.key]"
                    @input="update(field.key, ($event.target as HTMLInputElement).value)"
                  />
                  <small
                    v-if="
                      field.type === 'integer' &&
                      (field.min !== undefined || field.max !== undefined)
                    "
                    >{{ $t("允许范围") }} {{ field.min ?? "—" }} – {{ field.max ?? "—" }}</small
                  ><small v-if="fieldsError[field.key]" class="field-error" role="alert">{{
                    $t(fieldsError[field.key])
                  }}</small>
                </div>
              </fieldset>
            </div>
            <div v-if="mode === 'batch'" class="product-batch">
              <fieldset class="batch-quantity-modes" :disabled="busy">
                <legend>{{ $t("购买数量") }}</legend>
                <label
                  v-for="entry in [
                    ['different', '不同数量'],
                    ['random', '随机数量'],
                    ['same', '相同数量'],
                  ]"
                  :key="entry[0]"
                  ><input v-model="batchQuantityMode" type="radio" :value="entry[0]" />{{
                    $t(entry[1])
                  }}</label
                >
              </fieldset>
              <div v-if="batchQuantityMode === 'same'" class="service-field">
                <label for="batch-fixed">{{ $t("每条链接的数量") }}</label
                ><input
                  id="batch-fixed"
                  :value="fixedQuantity"
                  @input="fixedQuantity = ($event.target as HTMLInputElement).value"
                  type="number"
                  min="1"
                  :disabled="busy"
                />
              </div>
              <div v-if="batchQuantityMode === 'random'" class="batch-range">
                <label for="batch-min"
                  >{{ $t("最小数量")
                  }}<input
                    id="batch-min"
                    :value="randomMin"
                    @input="randomMin = ($event.target as HTMLInputElement).value"
                    type="number"
                    min="1"
                    :disabled="busy" /></label
                ><label for="batch-max"
                  >{{ $t("最大数量")
                  }}<input
                    id="batch-max"
                    :value="randomMax"
                    @input="randomMax = ($event.target as HTMLInputElement).value"
                    type="number"
                    min="1"
                    :disabled="busy"
                /></label>
              </div>
              <p class="batch-help">{{ $t("每条链接独立执行，最多 20 条，合并为一笔付款。") }}</p>
              <div class="product-batch-rows">
                <div v-for="(row, index) in batchRows" :key="row.id" class="product-batch-row">
                  <span class="batch-row-number" aria-hidden="true">{{ index + 1 }}</span>
                  <input
                    :id="'batch-link-' + row.id"
                    v-model="row.link"
                    type="url"
                    :disabled="busy"
                    :aria-label="$t('第 {0} 条链接', [index + 1])"
                    :placeholder="$t('HTTP/HTTPS 链接')"
                    maxlength="4096"
                    @input="invalidate"
                  />
                  <input
                    :value="quantityFor(row)"
                    type="number"
                    :readonly="batchQuantityMode !== 'different'"
                    :disabled="busy"
                    :aria-label="$t('第 {0} 条数量', [index + 1])"
                    :placeholder="$t('数量')"
                    min="1"
                    @input="
                      row.quantity = ($event.target as HTMLInputElement).value;
                      invalidate();
                    "
                  />
                  <button
                    type="button"
                    :disabled="busy || batchRows.length === 1"
                    :aria-label="$t('删除第 {0} 条', [index + 1])"
                    @click="
                      batchRows.splice(index, 1);
                      invalidate();
                    "
                  >
                    ×
                  </button>
                </div>
              </div>
              <div class="batch-tools">
                <span>{{
                  $t("已填写 {0} 条", [batchRows.filter((row) => row.link.trim()).length])
                }}</span
                ><button
                  type="button"
                  :disabled="busy || batchRows.length >= MAX_BATCH_ROWS"
                  @click="addBatchRow"
                >
                  {{ $t("添加一行") }}</button
                ><button
                  type="button"
                  :disabled="busy"
                  @click="
                    batchRows = [{ id: newRequestId(), link: '', quantity: fixedQuantity }];
                    assignQuantities();
                    invalidate();
                  "
                >
                  {{ $t("全部清空") }}
                </button>
              </div>
              <details class="batch-import">
                <summary>{{ $t("批量导入链接") }}</summary>
                <label for="batch-import">{{
                  $t("每行一个链接；不同数量可填写 链接 | 数量")
                }}</label
                ><textarea
                  id="batch-import"
                  v-model="importText"
                  rows="4"
                  maxlength="100000"
                  :disabled="busy"
                  :placeholder="$t('每行一个 HTTP/HTTPS 链接')"
                ></textarea
                ><button type="button" :disabled="busy || !importText.trim()" @click="importBatch">
                  {{ $t("导入链接") }}
                </button>
              </details>
            </div>
            <div class="service-cost" aria-live="polite" :aria-busy="quoting">
              <span
                >{{ $t("本次应付")
                }}<small>{{
                  quoting
                    ? $t("正在获取最新价格…")
                    : rows.length
                      ? $t("已自动更新价格")
                      : $t("填写完整后自动计算价格")
                }}</small></span
              ><strong>{{ rows.length ? formatBaseExact(totalExact,total) : "—" }}</strong>
            </div>
            <p v-if="requiresWallet" class="muted">此金额需登录后使用余额精确付款。</p>
            <p v-if="!totalExact && calculatedTotal && calculatedTotal !== formatBaseExact(totalExact,total)" class="muted">
              {{ $t("按量金额（结算取整前）：{0}", [calculatedTotal]) }}
            </p>

            <div v-if="!loggedIn && !requiresPurchaseLogin" class="service-field guest-checkout">
              <label for="guest-contact">{{ $t("下单邮箱") }}</label>
              <input
                id="guest-contact"
                v-model="guestContact"
                type="email"
                autocomplete="email"
                maxlength="255"
                :disabled="busy || committed"
                :placeholder="$t('用于找回订单和查看服务进度')"
              />
              <small>{{ $t("无需注册，付款后请保存订单访问链接。") }}</small>
            </div>
            <div v-if="captchaRequired && !allPaid && !rows[0]?.orderNo" class="service-verification">
              <CaptchaInput
                ref="captchaInput"
                @update:code="captchaCode = $event"
                @update:captcha-id="captchaID = $event"
              />
            </div>
            <fieldset
              v-if="loggedIn && !allPaid"
              class="service-payment-mode"
              :disabled="busy || legacyPurchase"
            >
              <legend>{{ $t("付款方式") }}</legend>
              <label
                ><input v-model="paymentMode" type="radio" value="wallet" />{{
                  $t("余额支付")
                }}</label
              >
              <label
                ><input v-model="paymentMode" type="radio" value="online" />{{
                  $t("在线支付")
                }}</label
              >
            </fieldset>
            <p
              v-if="
                loggedIn && paymentMode === 'wallet' && balance !== undefined && balance < total
              "
              class="service-error"
            >
              {{ $t("余额不足，可切换在线支付或充值") }}
              <a href="/member?tab=recharge">{{ $t("余额充值") }}</a>
            </p>
            <a v-if="requiresPurchaseLogin" class="service-primary" :href="loginURL">
              {{ $t("登录后购买") }}
            </a>
            <button
              v-else-if="!allPaid && (!committed || locked)"
              class="service-primary"
              :disabled="!canPay"
              type="button"
              @click="purchase"
            >
              {{
                busy
                  ? $t("提交中，请勿关闭页面")
                  : committed
                    ? $t("继续未完成订单")
                    : $t("立即购买")
              }}<img src="/service-page/icons/arrow-right.svg" alt="" />
            </button>
          </form>
        </div>
        <p v-else-if="!loading" class="service-empty">{{ $t("暂无匹配服务，请调整筛选条件") }}</p>
        <section
          v-if="committed"
          class="service-results"
          :aria-label="$t('订单结果')"
          aria-live="polite"
        >
          <div v-for="(row, index) in rows" :key="row.requestId" class="result-row">
            <div>
              <strong>{{ index + 1 }}. {{ row.name }}</strong
              ><small v-for="(detail, i) in row.details" :key="i" class="result-detail"
                >{{ detail.label }}：{{ detail.value }}</small
              ><small v-if="row.error" class="field-error">{{ uiText(row.error) }}</small>
            </div>
            <span>{{ formatBaseExact(row.payableAmount,row.amount) }}</span
            ><b :class="{ 'result-paid': row.paid }">{{
              row.paid
                ? $t("已付款")
                : row.terminal
                  ? $t("未完成")
                  : row.orderNo
                    ? $t("待付款")
                    : $t("待确认")
            }}</b>
          </div>
          <div class="service-cost">
            <span>{{ $t("合计") }} · {{ rows.length }} {{ $t("条") }}</span
            ><strong>{{ formatBaseExact(totalExact,total) }}</strong>
          </div>
          <p v-if="requiresWallet" class="muted">此金额需登录后使用余额精确付款。</p>
            <p v-if="!totalExact && calculatedTotal && calculatedTotal !== formatBaseExact(totalExact,total)" class="muted">
            {{ $t("按量金额（结算取整前）：{0}", [calculatedTotal]) }}
          </p>

          <div v-if="!loggedIn" class="service-field guest-checkout">
            <label for="guest-contact">{{ $t("下单邮箱") }}</label>
            <input
              id="guest-contact"
              v-model="guestContact"
              type="email"
              autocomplete="email"
              maxlength="255"
              :disabled="busy || committed"
              :placeholder="$t('用于找回订单和查看服务进度')"
            />
            <small>{{ $t("无需注册，付款后请保存订单访问链接。") }}</small>
          </div>
          <div v-if="captchaRequired && !allPaid && !rows[0]?.orderNo" class="service-verification">
            <CaptchaInput
              ref="captchaInput"
              @update:code="captchaCode = $event"
              @update:captcha-id="captchaID = $event"
            />
          </div>
          <fieldset
            v-if="loggedIn && !allPaid"
            class="service-payment-mode"
            :disabled="busy || legacyPurchase"
          >
            <legend>{{ $t("付款方式") }}</legend>
            <label
              ><input v-model="paymentMode" type="radio" value="wallet" />{{
                $t("余额支付")
              }}</label
            >
            <label
              ><input v-model="paymentMode" type="radio" value="online" />{{
                $t("在线支付")
              }}</label
            >
          </fieldset>
          <p
            v-if="loggedIn && paymentMode === 'wallet' && balance !== undefined && balance < total"
            class="service-error"
          >
            {{ $t("余额不足，可切换在线支付或充值") }}
            <a href="/member?tab=recharge">{{ $t("余额充值") }}</a>
          </p>
          <button
            v-if="!allPaid && (!committed || locked)"
            class="service-primary"
            :disabled="!canPay"
            type="button"
            @click="purchase"
          >
            {{
              busy ? $t("提交中，请勿关闭页面") : committed ? $t("继续未完成订单") : $t("立即购买")
            }}<img src="/service-page/icons/arrow-right.svg" alt="" />
          </button>

          <a
            v-if="rows[0]?.orderNo"
            class="service-order-link"
            :href="orderAccessLink(rows[0].orderNo)"
            >{{ $t("查看订单并保存访问链接") }} →</a
          >
          <p v-if="allPaid" class="service-success" role="status">
            {{ $t("付款成功，可在订单记录中查看进度与填写资料") }}
          </p>
          <button v-if="!locked" class="service-primary" :disabled="busy" @click="reset">
            {{ $t("新建订单") }}
          </button>
        </section>
      </template>
    </section>
  </main>
</template>
