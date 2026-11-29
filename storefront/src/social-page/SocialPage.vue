<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { api, getToken, formatBaseMoney as money } from "@/api/client";
import {
  quotePayment,
  createPayment,
  fetchPaymentChannels,
  getBalance,
  getMyLevel,
  me,
  type Product,
  type CategoryItem,
} from "@/api";
import {
  buySocial,
  socialQuote,
  socialSchema,
  socialSchemaSupported,
  type SocialSchema,
} from "@/api/social";
import { applyLocaleConfig, t as $t, uiText } from "@/i18n";
import { newRequestId } from "../../../packages/request-id";
import {
  batchParameters,
  parseBatch,
  quoteTotal,
  walletQuoteMatches,
  validateParameters,
  type PurchaseIntent,
} from "./model";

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
  platform = ref("all"),
  categoryId = ref(0),
  page = ref(1),
  selectedId = ref(0),
  schema = ref<SocialSchema>();
const values = ref<Record<string, string>>({}),
  fieldsError = ref<Record<string, string>>({}),
  batchText = ref(""),
  batchInput = ref<HTMLTextAreaElement>();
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
const paidTotal = computed(() =>
  quoteTotal(rows.value.filter((row) => row.paid)),
);
const allPaid = computed(
  () => rows.value.length > 0 && rows.value.every((row) => row.paid),
);
const stale = computed(
  () =>
    !committed.value &&
    rows.value.some((row) => Number(row.expiresAt) * 1000 <= now.value),
);
const canPay = computed(
  () =>
    loggedIn.value &&
    rows.value.length > 0 &&
    !busy.value &&
    !allPaid.value &&
    (committed.value
      ? rows.value.some((row) => !row.paid && !row.terminal)
      : !stale.value &&
        balance.value !== undefined &&
        balance.value >= total.value),
);
const loginURL = computed(
  () => "/service-page/login?redirect=" + encodeURIComponent("/" + slug),
);
const storageKey = computed(
  () =>
    `zcard_social_page:${userId.value}:${slug}:${directory.value?.page_key || ""}`,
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
const platforms = [
  ["all", "全部服务", "list"],
  ["telegram", "Telegram", "telegram"],
  ["tiktok", "Tiktok", "tiktok"],
  ["twitter", "X-Twitter", "x"],
  ["facebook", "Facebook", "facebook"],
  ["instagram", "Instagram", "instagram"],
  ["youtube", "Youtube", "youtube"],
  ["whatsapp", "Whatsapp", "whatsapp"],
  ["threads", "Threads", "threads"],
  ["shopee", "Shopee", "shopee"],
];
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
        version: 1,
        rows: rows.value,
        mode: mode.value,
        batchText: batchText.value,
      }),
    );
  } catch {
    throw new Error($t("无法保存订单请求，请允许浏览器存储后重试"));
  }
}
function restore() {
  try {
    const saved = JSON.parse(
      sessionStorage.getItem(storageKey.value) || "null",
    );
    if (
      saved?.version !== 1 ||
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
    batchText.value =
      typeof saved.batchText === "string"
        ? saved.batchText.slice(0, 100_000)
        : "";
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
  batchText.value = "";
  if (userId.value) {
    try {
      sessionStorage.removeItem(storageKey.value);
    } catch {}
  }
}
function invalidate() {
  if (!committed.value) {
    rows.value = [];
    error.value = "";
    validationErrors.value = [];
  }
}
function changeMode(next: "single" | "batch") {
  if (busy.value || locked.value) return;
  reset();
  mode.value = next;
}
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
  if (wallet.data) balance.value = Number(wallet.data.available_cents);
  memberLevel.value = level.data?.current?.name || $t("普通会员");
  memberReady.value = true;
}
async function loadDirectory() {
  const version = ++requestVersion;
  loading.value = true;
  error.value = "";
  const result = await api.get<ServicePage>(
    `/social-pages/${encodeURIComponent(slug)}`,
    {
      keyword: keyword.value,
      platform: platform.value,
      category_id: categoryId.value,
      page: page.value,
      page_size: 100,
    },
  );
  if (closed || version !== requestVersion) return;
  loading.value = false;
  if (!result.data) {
    error.value = result.error || $t("无法读取服务页面");
    return;
  }
  result.data.items ??= [];
  result.data.categories ??= [];
  result.data.total ??= 0;
  if (
    directory.value?.page_key &&
    directory.value.page_key !== result.data.page_key
  ) {
    if (locked.value) {
      error.value = $t("页面绑定已变更，请重新打开页面");
      return;
    }
    reset();
    selectedId.value = 0;
  }
  directory.value = result.data;
  document.title = result.data.title;
  if (
    !locked.value &&
    !result.data.items.some((item) => Number(item.id) === selectedId.value)
  )
    selectedId.value = Number(result.data.items[0]?.id || 0);
}
async function selectService() {
  const version = ++schemaVersion;
  schema.value = undefined;
  values.value = {};
  fieldsError.value = {};
  invalidate();
  if (!selectedId.value || !loggedIn.value) return;
  const result = await socialSchema(selectedId.value, slug);
  if (!sameOwner() || version !== schemaVersion) return;
  if (result.data && socialSchemaSupported(result.data)) {
    schema.value = result.data;
    const quantity = result.data.quantity;
    if (quantity.mode === "explicit")
      values.value[quantity.field || "quantity"] = String(
        quantity.min ??
          result.data.fields.find(
            (field) => field.key === (quantity.field || "quantity"),
          )?.min ??
          1,
      );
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
  quote: { quote_id: string; amount_cents: number; expires_at: number },
): PurchaseIntent {
  const row = {
    productId,
    name,
    quoteId: quote.quote_id,
    requestId: newRequestId(),
    amount: Number(quote.amount_cents),
    expiresAt: Number(quote.expires_at),
    details: [] as { label: string; value: string }[],
  };
  quoteTotal([row]);
  return row;
}
async function quoteSingle() {
  if (
    !loggedIn.value ||
    !schema.value ||
    busy.value ||
    loading.value ||
    committed.value ||
    !schema.value.purchasable
  )
    return;
  const version = schemaVersion,
    productId = selectedId.value,
    name = selected.value?.name || `S${selectedId.value}`;
  fieldsError.value = validateParameters(schema.value, values.value);
  if (Object.keys(fieldsError.value).length) return;
  busy.value = true;
  error.value = "";
  try {
    const params: Record<string, string> = {};
    for (const field of schema.value.fields) {
      const value = values.value[field.key];
      if (value !== undefined && (value !== "" || field.required))
        params[field.key] = value;
    }
    const result = await socialQuote(
      selectedId.value,
      schema.value.revision,
      params,
      slug,
    );
    assertOwner();
    if (version !== schemaVersion || productId !== selectedId.value) return;
    if (!result.data) throw new Error(result.error || $t("报价失败，请重试"));
    const row = intent(productId, name, result.data);
    row.details = schema
      .value!.fields.filter((field) => params[field.key] !== undefined)
      .map((field) => ({ label: field.label, value: params[field.key] }));
    rows.value = [row];
    now.value = Date.now();
  } catch (e) {
    if (sameOwner())
      error.value = e instanceof Error ? e.message : $t("报价失败，请重试");
  } finally {
    busy.value = false;
  }
}
async function quoteBatch() {
  if (
    !loggedIn.value ||
    busy.value ||
    loading.value ||
    committed.value ||
    !directory.value
  )
    return;
  const pageKey = directory.value.page_key;
  busy.value = true;
  error.value = "";
  validationErrors.value = [];
  rows.value = [];
  try {
    const inputs = parseBatch(batchText.value),
      prepared: PurchaseIntent[] = [],
      services = new Map<number, { name: string; schema: SocialSchema }>();
    for (const input of inputs) {
      assertOwner();
      try {
        let service = services.get(input.productId);
        if (!service) {
          const found = await api.get<ServicePage>(
            `/social-pages/${encodeURIComponent(slug)}`,
            { keyword: `S${input.productId}` },
          );
          assertOwner();
          if (found.data?.page_key !== pageKey)
            throw new Error($t("页面绑定已变更，请重新打开页面"));
          const product = found.data?.items?.find(
            (product) => Number(product.id) === input.productId,
          );
          if (!product)
            throw new Error($t("本站服务编号不存在、已下架或不属于当前页面"));
          const rules = await socialSchema(input.productId, slug);
          assertOwner();
          if (!rules.data || !socialSchemaSupported(rules.data))
            throw new Error(rules.error || $t("无法读取服务规则"));
          service = { name: product.name, schema: rules.data };
          services.set(input.productId, service);
        }
        const params = batchParameters(service.schema, input);
        const result = await socialQuote(
          input.productId,
          service.schema.revision,
          params,
          slug,
        );
        assertOwner();
        if (!result.data) throw new Error(result.error || $t("报价失败"));
        const row = intent(input.productId, service.name, result.data);
        row.details = service.schema.fields
          .filter((field) => params[field.key] !== undefined)
          .map((field) => ({ label: field.label, value: params[field.key] }));
        prepared.push(row);
      } catch (e) {
        assertOwner();
        validationErrors.value.push(
          `${$t("第 {0} 行", [input.line])}：${e instanceof Error ? e.message : $t("校验失败")}`,
        );
      }
    }
    if (!validationErrors.value.length) {
      quoteTotal(prepared);
      rows.value = prepared;
      now.value = Date.now();
    }
  } catch (e) {
    if (sameOwner())
      error.value = e instanceof Error ? e.message : $t("校验失败");
  } finally {
    busy.value = false;
  }
}
async function purchase() {
  if (!canPay.value) return;
  busy.value = true;
  error.value = "";
  try {
    assertOwner();
    const currentPage = await api.get<ServicePage>(
      `/social-pages/${encodeURIComponent(slug)}`,
      { page_size: 1 },
    );
    assertOwner();
    if (
      !currentPage.data ||
      currentPage.data.page_key !== directory.value?.page_key
    )
      throw new Error($t("页面绑定已变更，请重新打开页面"));
    const channels = await fetchPaymentChannels();
    assertOwner();
    const wallet = channels.data?.channels?.find(
      (channel) => channel.driver === "wallet" && !Number(channel.fee || 0),
    );
    if (!wallet)
      throw new Error(channels.error || $t("请联系商户启用免手续费余额支付"));
    committed.value = true;
    save();
    for (const row of rows.value) {
      if (row.paid || row.terminal) continue;
      assertOwner();
      row.error = "";
      save();
      try {
        if (!row.orderNo) {
          const created = await buySocial(
            row.productId,
            row.quoteId,
            row.requestId,
            slug,
          );
          assertOwner();
          if (!created.data) {
            if (created.status === 400 || created.status === 404)
              row.terminal = true;
            throw new Error(
              created.error || $t("结果尚未确认，请使用原请求重试"),
            );
          }
          row.orderNo = created.data.order_no;
          save();
          if (Number(created.data.total_cents) !== row.amount)
            throw new Error($t("订单金额与报价不一致，请联系客服核对"));
        }
        const order = await api.get<{ status: string; total_cents: number }>(
          `/orders/${encodeURIComponent(row.orderNo)}`,
        );
        assertOwner();
        if (!order.data)
          throw new Error(order.error || $t("无法读取订单，请重试"));
        if (["canceled", "expired"].includes(order.data.status)) {
          row.terminal = true;
          throw new Error($t("原订单已取消或过期，请重新报价"));
        }
        if (order.data.status !== "pending_payment") {
          row.paid = true;
          save();
          continue;
        }
        if (Number(order.data.total_cents) !== row.amount)
          throw new Error($t("订单金额与报价不一致，请联系客服核对"));
        row.channel = wallet.code;
        save();
        const paymentQuote = await quotePayment({
          order_no: row.orderNo,
          channel: row.channel,
        });
        assertOwner();
        if (!paymentQuote.data)
          throw new Error(paymentQuote.error || $t("无法确认付款金额"));
        if (!walletQuoteMatches(paymentQuote.data, row.amount))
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
          throw new Error(
            confirmed.error || $t("付款结果待确认，请继续原订单"),
          );
        if (["canceled", "expired"].includes(confirmed.data.status)) {
          row.terminal = true;
          throw new Error($t("原订单已取消或过期"));
        }
        row.paid = true;
      } catch (e) {
        assertOwner();
        row.error =
          e instanceof Error ? e.message : $t("结果尚未确认，请使用原请求重试");
      }
      save();
    }
    const walletBalance = await getBalance();
    if (sameOwner() && walletBalance.data)
      balance.value = Number(walletBalance.data.available_cents);
  } catch (e) {
    if (sameOwner())
      error.value = e instanceof Error ? e.message : $t("请使用原请求重试");
  } finally {
    busy.value = false;
  }
}
function insertSeparator() {
  const input = batchInput.value;
  if (!input || busy.value || locked.value) return;
  const start = input.selectionStart,
    end = input.selectionEnd;
  batchText.value =
    batchText.value.slice(0, start) + " | " + batchText.value.slice(end);
  invalidate();
  requestAnimationFrame(() => {
    input.focus();
    input.setSelectionRange(start + 3, start + 3);
  });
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
  if (loggedIn.value && directory.value?.page_key) restore();
});
onBeforeUnmount(() => {
  closed = true;
  requestVersion++;
  schemaVersion++;
  if (searchTimer) clearTimeout(searchTimer);
  if (clock) clearInterval(clock);
  window.removeEventListener("storage", tokenChanged);
});
</script>

<template>
  <main class="service-page" :aria-label="directory?.title || $t('在线服务')">
    <nav class="service-breadcrumb">
      <a href="/"
        ><img src="/service-page/icons/arrow-left.svg" alt="" />{{
          $t("返回商城")
        }}</a
      ><span>/</span><span>{{ directory?.title || $t("在线服务") }}</span>
    </nav>
    <section class="service-account" :aria-label="$t('会员信息')">
      <div class="account-card">
        <span class="account-icon"
          ><img src="/service-page/icons/user.svg" alt=""
        /></span>
        <div>
          <small>{{ $t("会员账号") }}</small
          ><strong v-if="loggedIn">{{ username }}</strong
          ><a v-else :href="loginURL">{{
            memberReady ? $t("请先登录") : $t("读取中…")
          }}</a>
        </div>
      </div>
      <div class="account-card">
        <span class="account-icon"
          ><img src="/service-page/icons/award.svg" alt=""
        /></span>
        <div>
          <small>{{ $t("会员等级") }}</small
          ><strong>{{ loggedIn ? memberLevel : $t("登录后查看") }}</strong>
        </div>
      </div>
      <div class="account-card">
        <span class="account-icon"
          ><img src="/service-page/icons/tag.svg" alt=""
        /></span>
        <div>
          <small>{{ $t("服务价格") }}</small
          ><strong>{{ $t("以实时报价为准") }}</strong>
        </div>
      </div>
      <div class="account-card">
        <span class="account-icon"
          ><img src="/service-page/icons/wallet.svg" alt=""
        /></span>
        <div>
          <small>{{ $t("账户余额") }}</small
          ><strong>{{ balance === undefined ? "—" : money(balance) }}</strong>
        </div>
        <a
          class="recharge-link"
          href="/member?tab=recharge"
          :aria-label="$t('余额充值')"
          ><img src="/service-page/icons/plus.svg" alt=""
        /></a>
      </div>
    </section>
    <section class="service-panel" :aria-busy="busy || loading">
      <div class="service-tabs" role="tablist" :aria-label="$t('下单方式')">
        <button
          id="single-tab"
          role="tab"
          :aria-selected="mode === 'single'"
          aria-controls="single-panel"
          :disabled="busy || locked"
          :class="{ selected: mode === 'single' }"
          @click="changeMode('single')"
        >
          <img src="/service-page/icons/cart.svg" alt="" />{{ $t("单笔下单") }}
        </button>
        <button
          id="batch-tab"
          role="tab"
          :aria-selected="mode === 'batch'"
          aria-controls="batch-panel"
          :disabled="busy || locked"
          :class="{ selected: mode === 'batch' }"
          @click="changeMode('batch')"
        >
          <img src="/service-page/icons/list-plus.svg" alt="" />{{
            $t("批量订单")
          }}
        </button>
      </div>
      <p v-if="error" class="service-error" role="alert">
        {{ uiText(error) }}
        <button
          v-if="!directory && !loading"
          class="text-button"
          @click="loadDirectory"
        >
          {{ $t("重试") }}
        </button>
      </p>
      <p v-if="!ownerToken" class="service-login">
        <a :href="loginURL">{{ $t("登录后下单") }}</a> ·
        {{ $t("可先浏览服务与说明") }}
      </p>
      <p v-if="loading && !directory" class="service-empty" role="status">
        {{ $t("正在读取服务…") }}
      </p>
      <template v-if="directory">
        <div
          v-show="mode === 'single'"
          id="single-panel"
          role="tabpanel"
          aria-labelledby="single-tab"
        >
          <label class="service-search"
            ><img src="/service-page/icons/search.svg" alt="" /><input
              v-model="keyword"
              :disabled="busy || locked"
              :aria-label="$t('搜索服务名称或本站编号')"
              :placeholder="$t('搜索服务名称或本站编号')"
              maxlength="100"
              @input="search"
          /></label>
          <div class="platform-grid" :aria-label="$t('服务平台')">
            <button
              v-for="entry in platforms"
              :key="entry[0]"
              :disabled="busy || locked"
              :aria-pressed="platform === entry[0]"
              :class="{ selected: platform === entry[0] }"
              @click="
                platform = entry[0];
                categoryId = 0;
                filter();
              "
            >
              <img :src="`/service-page/icons/${entry[2]}.svg`" alt="" />{{
                entry[1] === "全部服务" ? $t("全部服务") : entry[1]
              }}
            </button>
          </div>
          <div class="service-selectors">
            <label
              >{{ $t("类别")
              }}<select
                v-model="categoryId"
                :disabled="busy || locked"
                @change="filter"
              >
                <option :value="0">{{ $t("全部类别") }}</option>
                <option
                  v-for="category in directory.categories"
                  :key="category.id"
                  :value="Number(category.id)"
                >
                  {{ category.name }}
                </option>
              </select></label
            >
            <label
              >{{ $t("服务")
              }}<select
                v-model="selectedId"
                :disabled="busy || locked || loading"
              >
                <option v-if="!directory.items.length" :value="0">
                  {{ $t("暂无匹配服务") }}
                </option>
                <option
                  v-for="product in directory.items"
                  :key="product.id"
                  :value="Number(product.id)"
                >
                  {{
                    `S${product.id} · ${product.name} · ${reference(product)}`
                  }}
                </option>
              </select></label
            >
          </div>
          <div
            v-if="directory.total > directory.page_size"
            class="service-pagination"
          >
            <button
              :disabled="busy || locked || loading || page <= 1"
              @click="
                page--;
                loadDirectory();
              "
            >
              {{ $t("上一页") }}</button
            ><span
              >{{ page }} /
              {{
                Math.ceil(Number(directory.total) / directory.page_size)
              }}</span
            ><button
              :disabled="
                busy ||
                locked ||
                loading ||
                page * directory.page_size >= directory.total
              "
              @click="
                page++;
                loadDirectory();
              "
            >
              {{ $t("下一页") }}
            </button>
          </div>
          <template v-if="selected">
            <section class="service-description">
              <div class="description-title">
                <strong>{{ $t("描述") }}</strong
                ><span>{{ $t("本站服务编号") }}：S{{ selected.id }}</span>
              </div>
              <div
                v-if="selected.description"
                class="description-body"
                v-html="selected.description"
              ></div>
              <p v-else>{{ $t("商家尚未提供服务说明") }}</p>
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
                    {{
                      (schema || publicSchema)?.refill
                        ? $t("支持")
                        : $t("不支持")
                    }}
                  </dd>
                </div>
                <div>
                  <dt>{{ $t("取消") }}：</dt>
                  <dd>
                    {{
                      (schema || publicSchema)?.cancel
                        ? $t("支持")
                        : $t("不支持")
                    }}
                  </dd>
                </div>
                <div>
                  <dt>{{ $t("滴灌") }}：</dt>
                  <dd>
                    {{
                      (schema || publicSchema)?.fields.some(
                        (field) => field.key === "runs",
                      )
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
              @submit.prevent="quoteSingle"
            >
              <fieldset :disabled="busy || committed">
                <div
                  v-for="field in schema.fields"
                  :key="field.key"
                  class="service-field"
                >
                  <label :for="'service-' + field.key"
                    >{{ field.label
                    }}<span v-if="!field.required"
                      >（{{ $t("选填") }}）</span
                    ></label
                  >
                  <textarea
                    v-if="field.type === 'lines'"
                    :id="'service-' + field.key"
                    :value="values[field.key] || ''"
                    rows="5"
                    :maxlength="field.max_length"
                    :placeholder="field.placeholder"
                    :aria-invalid="!!fieldsError[field.key]"
                    @input="
                      update(
                        field.key,
                        ($event.target as HTMLTextAreaElement).value,
                      )
                    "
                  ></textarea>
                  <select
                    v-else-if="field.type === 'enum'"
                    :id="'service-' + field.key"
                    :value="values[field.key] || ''"
                    :aria-invalid="!!fieldsError[field.key]"
                    @change="
                      update(
                        field.key,
                        ($event.target as HTMLSelectElement).value,
                      )
                    "
                  >
                    <option value="">{{ $t("请选择") }}</option>
                    <option
                      v-for="option in field.options"
                      :key="option"
                      :value="option"
                    >
                      {{ option }}
                    </option>
                  </select>
                  <input
                    v-else
                    :id="'service-' + field.key"
                    :type="
                      field.type === 'integer'
                        ? 'number'
                        : field.type === 'url'
                          ? 'url'
                          : 'text'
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
                    @input="
                      update(
                        field.key,
                        ($event.target as HTMLInputElement).value,
                      )
                    "
                  />
                  <small
                    v-if="
                      field.type === 'integer' &&
                      (field.min !== undefined || field.max !== undefined)
                    "
                    >{{ $t("允许范围") }} {{ field.min ?? "—" }} –
                    {{ field.max ?? "—" }}</small
                  ><small
                    v-if="fieldsError[field.key]"
                    class="field-error"
                    role="alert"
                    >{{ $t(fieldsError[field.key]) }}</small
                  >
                </div>
              </fieldset>
              <div class="service-cost">
                <span>{{ $t("费用") }}</span
                ><strong>{{ rows.length ? money(total) : "—" }}</strong>
              </div>
              <button
                v-if="!committed && !rows.length"
                class="service-primary"
                :disabled="busy || !loggedIn"
                type="submit"
              >
                {{ busy ? $t("校验报价中…") : $t("校验并确认价格")
                }}<img src="/service-page/icons/arrow-right.svg" alt="" />
              </button>
            </form>
          </template>
          <p v-else-if="!loading" class="service-empty">
            {{ $t("暂无匹配服务，请调整筛选条件") }}
          </p>
        </div>
        <div
          v-show="mode === 'batch'"
          id="batch-panel"
          role="tabpanel"
          aria-labelledby="batch-tab"
        >
          <div class="batch-intro">
            <div>
              <h1>{{ $t("批量订单") }}</h1>
              <p>
                {{
                  $t(
                    "一行一个订单，统一使用账户余额支付；每笔订单独立校验并显示结果。",
                  )
                }}
              </p>
            </div>
            <span class="account-icon"
              ><img src="/service-page/icons/receipt.svg" alt=""
            /></span>
          </div>
          <label class="batch-label" for="batch-content">{{
            $t("订单内容")
          }}</label
          ><textarea
            id="batch-content"
            ref="batchInput"
            v-model="batchText"
            class="batch-content"
            :disabled="busy || committed"
            :placeholder="
              $t('本站服务编号 | HTTP/HTTPS 链接 | 数量') +
              '\nS1 | https://t.me/example | 1000'
            "
            @input="invalidate"
          ></textarea>
          <p class="batch-help">
            {{
              $t(
                "每行格式：本站服务编号 | 链接 | 数量；最多 20 单。请使用单笔下单列表中 S 开头的本站编号，需要额外资料的服务请使用单笔下单。",
              )
            }}
          </p>
          <div class="batch-tools">
            <button
              :disabled="busy || committed || !loggedIn"
              @click="quoteBatch"
            >
              <img src="/service-page/icons/check.svg" alt="" />{{
                busy ? $t("校验报价中…") : $t("校验并估价")
              }}</button
            ><button :disabled="busy || committed" @click="insertSeparator">
              {{ $t("插入分隔符") }}</button
            ><button :disabled="busy || locked" @click="reset">
              {{ $t("清空") }}
            </button>
          </div>
          <ul v-if="validationErrors.length" class="service-error" role="alert">
            <li v-for="message in validationErrors" :key="message">
              {{ uiText(message) }}
            </li>
          </ul>
          <button v-if="!rows.length" class="service-primary" disabled>
            {{ $t("余额批量下单")
            }}<img src="/service-page/icons/check.svg" alt="" />
          </button>
        </div>
        <section
          v-if="rows.length"
          class="service-results"
          :aria-label="$t('订单结果')"
          aria-live="polite"
        >
          <div
            class="result-row"
            v-show="mode === 'batch' || committed"
            v-for="(row, index) in rows"
            :key="row.requestId"
          >
            <div>
              <strong
                >{{ index + 1 }}. S{{ row.productId }} · {{ row.name }}</strong
              ><small
                v-for="(detail, fieldIndex) in row.details"
                :key="fieldIndex"
                class="result-detail"
                >{{ detail.label }}：{{ detail.value }}</small
              ><small v-if="row.error" class="field-error">{{
                uiText(row.error)
              }}</small
              ><a
                v-if="row.orderNo"
                :href="'/order/' + encodeURIComponent(row.orderNo)"
                >{{ $t("查看订单") }} {{ row.orderNo }}</a
              >
            </div>
            <span>{{ money(row.amount) }}</span
            ><b :class="{ 'result-paid': row.paid }">{{
              row.paid
                ? $t("已付款")
                : row.terminal
                  ? $t("未完成")
                  : row.orderNo
                    ? row.error
                      ? $t("待确认")
                      : $t("待付款")
                    : $t("待提交")
            }}</b>
          </div>
          <div v-if="mode === 'batch' || committed" class="service-cost">
            <span>{{ $t("报价合计") }} · {{ rows.length }} {{ $t("单") }}</span
            ><strong>{{ money(total) }}</strong>
          </div>
          <p v-if="committed" class="batch-help">
            {{ $t("已付款") }} {{ rows.filter((row) => row.paid).length }}
            {{ $t("单") }} · {{ money(paidTotal) }}
          </p>
          <p v-if="stale" class="service-error">
            {{ $t("报价已过期，请重新校验价格") }}
            <button
              class="text-button"
              @click="mode === 'batch' ? quoteBatch() : quoteSingle()"
            >
              {{ $t("重新校验") }}
            </button>
          </p>
          <p
            v-if="!committed && balance !== undefined && balance < total"
            class="service-error"
          >
            {{ $t("余额不足，请充值后继续") }}
            <a href="/member?tab=recharge">{{ $t("余额充值") }}</a>
          </p>
          <button
            v-if="!allPaid && (!committed || locked)"
            class="service-primary"
            :disabled="!canPay"
            @click="purchase"
          >
            {{
              busy
                ? $t("提交中，请勿关闭页面")
                : committed
                  ? $t("继续未完成订单")
                  : mode === "batch"
                    ? $t("余额批量下单")
                    : $t("确认余额付款")
            }}<img src="/service-page/icons/check.svg" alt="" />
          </button>
          <p v-if="allPaid" class="service-success" role="status">
            {{ $t("付款成功，可在订单记录中查看进度与填写资料") }}
          </p>
          <button
            v-if="committed && !locked"
            class="service-primary"
            :disabled="busy"
            @click="reset"
          >
            {{ $t("新建订单") }}
          </button>
        </section>
      </template>
    </section>
  </main>
</template>
