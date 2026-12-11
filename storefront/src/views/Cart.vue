<template>
  <div class="cart-page">
    <div v-if="checkoutError" class="cart-purchase-error" role="alert">{{ uiText(checkoutError) }}<p>{{ $t('本次结算：{0}。购物车与填写内容已保留。', [selectedItems.map(item => item.product_name).join('、')]) }}</p></div>
    <div v-if="cartSettingLoaded && !cartEnabled" class="cart-empty" role="status">
      <p class="cart-empty-text">{{ cartSettingError || $t('购物车已关闭，请前往商品详情页直接购买') }}</p>
      <button v-if="cartSettingError" class="btn secondary" :disabled="retrying" @click="retrySetting">{{ retrying ? $t('读取中…') : $t('重试') }}</button>
      <router-link class="btn btn-primary" to="/products">{{ $t('浏览商品') }}</router-link>
    </div>
    <div v-else-if="!loaded || !cartSettingLoaded" class="card" style="text-align: center;"><span class="muted">{{ $t('加载中…') }}</span></div>

    <template v-else>
      <!-- 空购物车 -->
      <div v-if="!items.length" class="cart-empty">
        <div class="cart-empty-icon"><ThemeIcon name="cart" /></div>
        <div class="cart-empty-text">{{ $t('购物车还是空的') }}</div>
        <router-link class="btn btn-primary" to="/products">{{ $t('去逛逛') }}</router-link>
      </div>

      <template v-else>
        <!-- 全选栏 -->
        <div class="cart-toolbar">
          <label class="cart-check">
            <input type="checkbox" :checked="allSelected" @change="toggleAll" />
            <span>{{ $t('全选') }}</span>
            <span class="muted">{{ $t('（有效') }} {{ validItems.length }} {{ $t('项）') }}</span>
          </label>
          <span class="muted">{{ $t('失效/缺货商品不可结算') }}</span>
        </div>

        <!-- 商品列表 -->
        <div v-for="it in items" :key="it.id" class="cart-item" :class="{ invalid: !it.valid || (it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote) }">
          <input type="checkbox" :disabled="!it.valid || (it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote)" v-model="selected" :value="it.id" class="cart-item-check" />
          <router-link v-if="it.valid" :to="`/product/${it.product_id}`" class="cart-item-cover">
            <img v-if="it.product_cover" :src="it.product_cover" :alt="it.product_name" @error="onImgError" />
            <img v-else :src="NO_IMAGE" :alt="it.product_name" style="object-fit: contain;" />
          </router-link>
          <div v-else class="cart-item-cover">
            <img :src="NO_IMAGE" :alt="it.product_name" style="object-fit: contain;" />
          </div>
          <div class="cart-item-info">
            <router-link v-if="it.valid" :to="`/product/${it.product_id}`" class="cart-item-name">{{ it.product_name }}</router-link>
            <span v-else class="cart-item-name">{{ it.product_name }}</span>
            <div class="cart-item-badges">
              <span v-if="!it.valid" class="badge red">{{ $t('已失效') }}</span>
              <span v-else-if="(it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote)" class="badge orange">{{ it.stock < -1 ? $t('库存待确认') : $t('缺货') }}</span>
              <span v-if="it.points_only" class="tag">{{ $t('积分商品') }}</span>
            </div>
            <div class="cart-item-sku muted" v-if="it.sku_id">{{ skuNames[it.id] || $t('规格 #{0}', [it.sku_id]) }}</div>
          </div>
          <div class="cart-item-price">
            <div class="cart-price">{{ formatMoney(itemPrice(it)) }}</div>
            <div class="muted">{{ it.card_purchase?.dynamic_quote ? $t('参考单价') : $t('单价') }}</div>
          </div>
          <div class="cart-item-qty">
            <button class="cart-qty-btn" :disabled="(it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote)" @click="changeQty(it, it.quantity - 1)">−</button>
            <input class="cart-qty-input" type="number" :min="minimumQuantity(it)" :max="maximumQuantity(it)" step="1" v-model.number="it.quantity"
                   :disabled="(it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote)" @change="changeQty(it, it.quantity)" />
            <button class="cart-qty-btn" :disabled="(it.stock ?? 0) === 0 || (it.stock < -1 && !it.card_purchase?.dynamic_quote) || (maximumQuantity(it) !== undefined && it.quantity >= maximumQuantity(it)!)" @click="changeQty(it, it.quantity + 1)">＋</button>
          </div>
          <div class="cart-item-subtotal">
            <div class="cart-subtotal">{{ it.card_purchase?.dynamic_quote ? $t('结算时确认总价') : formatMoney(itemPrice(it) * it.quantity) }}</div>
            <div class="muted">{{ $t('小计') }}</div>
          </div>
          <button class="cart-item-del" @click="remove(it.id)" :title="$t('删除')">✕</button>
        </div>

        <!-- 结算栏（sticky） -->
        <div class="cart-checkout">
          <div class="cart-total">
            <div class="muted">{{ $t('已选') }} <b>{{ selectedItems.length }}</b> {{ $t('项') }}</div>
            <div class="cart-total-row">
              <span class="muted">{{ $t('合计：') }}</span>
              <span class="cart-total-price">{{ hasDynamicCard ? $t('结算时确认总价') : formatMoney(rawTotal) }}</span>
            </div>
            <div class="muted">{{ $t('优惠与实体运费将在结算时核算') }}</div>
          </div>
          <div class="cart-checkout-fields">
            <template v-if="!requiresPurchaseLogin">
              <input v-if="!physicalOnly" v-model="queryPwd" type="text" class="input" :placeholder="trade.queryPasswordRequired ? $t('查询密码 *（取货用，≥4 位）') : $t('查询密码（取货用，≥4 位）')" style="max-width: 170px;" />
              <input v-if="physicalOnly && isGuestCart" v-model="contact" type="email" autocomplete="email" class="input" :placeholder="$t('邮箱（订单通知与找回）')" />
              <input v-if="!physicalOnly && (isGuestCart || trade.contactScope === 'all') && trade.contactRequired !== 'none'" v-model="contact" type="text" class="input" :placeholder="$t('联系方式 *（{0}）', [contactRequiredLabel(trade.contactRequired)])" style="max-width: 170px;" />
              <input v-model="couponCode" type="text" class="input" :placeholder="$t('优惠券码（选填）')" style="max-width: 150px;" />
              <template v-if="isGuestCart && captchaCfg.order">
                <CaptchaInput ref="captchaRef" @update:code="captchaCode = $event" @update:captcha-id="captchaId = $event" />
              </template>
            </template>
            <button class="btn btn-primary cart-checkout-btn" :disabled="(isGuestCart && !tradeConfigReady) || !selectedItems.length || checkingOut" @click="checkout">
              {{ checkingOut ? $t('结算中…') : requiresPurchaseLogin ? $t('登录后购买') : $t('去结算（{0}）', [selectedItems.length]) }}
            </button>
          </div>
        </div>

        <!-- 必填控件收集 -->
        <div v-if="!requiresPurchaseLogin && controlsNeeded.length && showControls" class="cart-controls">
          <h3 class="cart-controls-title">{{ $t('核对下单资料') }}</h3>
          <div v-for="g in controlsNeeded" :key="g.key" class="cart-controls-group">
            <div class="cart-controls-name">{{ g.name }}</div>
            <OrderFields :controls="g.controls" v-model="controlAnswers[g.key]" :prefix="g.key" />
          </div>
          <button class="btn btn-primary" style="margin-top: 8px;" :disabled="!controlsComplete || checkingOut" @click="doCheckout">
            {{ checkingOut ? $t('提交中…') : $t('确认并下单') }}
          </button>
        </div>
      </template>
    </template>
  </div>
 <ShippingCheckout ref="shippingCheckout" />
</template>

<script setup lang="ts">
import { purchaseError } from '@/api/purchase-error';
import { uiText, t as $t } from '@/i18n';

import ShippingCheckout from "@/components/ShippingCheckout.vue";
const shippingCheckout=ref<InstanceType<typeof ShippingCheckout>>();
import OrderFields from '@/components/OrderFields.vue';
import { useFlashOffers } from '@/composables/flash-offers';
const flash=useFlashOffers();
import ThemeIcon from '@/components/ThemeIcon.vue';
import { ref, computed, onMounted, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { createOrder, getProduct, updateCart, rememberOrderPassword, fetchTradeConfig, contactRequiredLabel, contactValid, type CartItem, type ProductControl, type TradeConfig } from '@/api';
import { formatMoney } from '@/api/client';
import { loadCart, updateGuestQty, removeCartItem, clearPurchased, cartEnabled, cartSettingLoaded, cartSettingError, refreshCartSetting } from '@/cart';
import { NO_IMAGE, onImgError } from '@/no-image';
import { getRefCode } from '@/ref';
import { fetchCaptchaConfig, type CaptchaConfig } from '@/api';
import CaptchaInput from '@/components/CaptchaInput.vue';
import { cartPriceCents } from '@/utils/commerce';
import { minimumQuantity, maximumQuantity, validQuantity } from '@/utils/card-purchase';

const route = useRoute();
const router = useRouter();
const items = ref<CartItem[]>([]);
const skuNames = ref<Record<number, string>>({});
const selected = ref<number[]>([]);
const loaded = ref(false);
const retrying = ref(false);
async function retrySetting() {
  retrying.value = true;
  try { if (await refreshCartSetting(true)) await load(); } finally { retrying.value = false; }
}
watch(cartEnabled, enabled => { if (enabled) load(); });
const isGuestCart = ref(false);
const couponCode = ref('');
const contact = ref('');
const trade = ref<TradeConfig>({ guestCheckoutAllowed: true, queryPasswordRequired: true, contactRequired: 'any' });
const tradeConfigReady = ref(false);
const requiresPurchaseLogin = computed(() => isGuestCart.value && !trade.value.guestCheckoutAllowed);
const captchaCfg = ref<CaptchaConfig>({ login: false, register: true, order: false, reset: true });
const captchaId = ref('');
const captchaCode = ref('');
const captchaRef = ref<InstanceType<typeof CaptchaInput> | null>(null);
const checkingOut = ref(false);
const showControls = ref(false);
const controlAnswers = ref<Record<string, Record<string,string>>>({});
const controlsNeeded = ref<{ productId: number; key: string; name: string; controls: ProductControl[] }[]>([]);

// 自营/对接都按服务端各自库存判断；游客快照仍由后端下单复核。
const validItems = computed(() => items.value.filter((i) => i.valid && !(flash.active(i.flash_sale) && (i.flash_sale?.remaining || 0) <= 0) && (i.stock ?? 0) !== 0 && (i.stock >= -1 || i.card_purchase?.dynamic_quote)));
const allSelected = computed(() => validItems.value.length > 0 && selected.value.length === validItems.value.length);
const selectedItems = computed(() => validItems.value.filter((i) => selected.value.includes(i.id)));
const productProperties = ref<Record<number,string>>({});
const physicalOnly = computed(() => selectedItems.value.length > 0 && selectedItems.value.every(i => productProperties.value[i.product_id] === 'physical'));
function itemPrice(item: CartItem) { return flash.price(cartPriceCents(item.price_cents), item.flash_sale); }
const hasDynamicCard = computed(() => selectedItems.value.some(i => i.card_purchase?.dynamic_quote));
const checkoutNeedsQuote = ref(false);
const rawTotal = computed(() => selectedItems.value.reduce((s, i) => s + itemPrice(i) * i.quantity, 0));
const controlsComplete = computed(() =>
  controlsNeeded.value.every((g) => g.controls.every((c) => !c.required || (controlAnswers.value[g.key]?.[String(c.id)] || '').trim() !== ''))
);

onMounted(async () => {
  await load();
  const [tc, cc] = await Promise.all([fetchTradeConfig(), fetchCaptchaConfig()]);
  trade.value = tc;
  captchaCfg.value = cc;
  tradeConfigReady.value = true;
});

async function load() {
  const { items: list, error, isGuest } = await loadCart();
  items.value = list || [];
  isGuestCart.value = isGuest;
  selected.value = validItems.value.map((i) => i.id);
  const productIds = [...new Set(items.value.map(i => i.product_id))];
  const details = new Map(await Promise.all(productIds.map(async id => [id, (await getProduct(id)).data] as const)));
  for (const item of items.value) {
    const product = details.get(item.product_id);
    if (!product) { item.valid = false; continue; }
    item.card_purchase = product.card_purchase;
    if (product.card_purchase) { item.min_quantity = minimumQuantity(product); item.max_quantity = product.card_purchase.maximum; }
  }
  selected.value = validItems.value.map(i => i.id);
  productProperties.value=Object.fromEntries([...details].map(([id,p])=>[id,p?.product_property || p?.goods_type || 'virtual']));
  skuNames.value = Object.fromEntries(items.value.filter(i => i.sku_id).map(i => [
    i.id, details.get(i.product_id)?.skus?.find(s => Number(s.id) === Number(i.sku_id))?.name || '',
  ]));
  loaded.value = true;
}

function toggleAll() {
  selected.value = allSelected.value ? [] : validItems.value.map((i) => i.id);
}

async function changeQty(it: CartItem, qty: number) {
  if (!(await refreshCartSetting(true))) return;
  if (!validQuantity(it, qty)) { alert($t('购买数量不符合商品规则，请调整后重试')); return; }
  const q = qty;
  if (isGuestCart.value) {
    // 游客本地购物车
    updateGuestQty(it.id, q, { card_purchase:it.card_purchase, min_quantity:it.min_quantity, max_quantity:it.max_quantity });
    it.quantity = q;
    return;
  }
  const { error } = await updateCart(it.id, q);
  if (!error) it.quantity = q;
}

async function remove(id: number) {
  const { error } = await removeCartItem(id);
  if (!error) {
    items.value = items.value.filter((i) => i.id !== id);
    selected.value = selected.value.filter((s) => s !== id);
  }
}

// 结算：先收必填控件（有则展开表单），后下单
async function checkout() {
  if (isGuestCart.value && !tradeConfigReady.value) return;
  if (requiresPurchaseLogin.value) {
    await router.push({ path: '/login', query: { redirect: route.fullPath } });
    return;
  }
  if (!(await refreshCartSetting(true))) return;
  // 交易设置校验（与后端同口径：查询密码强制 + 游客联系方式）
  if (!physicalOnly.value && trade.value.queryPasswordRequired && queryPwd.value.trim().length < 4) {
    alert($t("请设置查询密码（取货用，至少 4 位）"));
    return;
  }
  if (physicalOnly.value && isGuestCart.value && !contactValid(contact.value.trim(), 'email')) { alert($t('请填写有效邮箱，用于订单通知与找回')); return; }
  if (!physicalOnly.value && (isGuestCart.value || trade.value.contactScope === 'all') && trade.value.contactRequired !== 'none') {
    if (!contact.value.trim()) {
      alert($t("请填写联系方式（{0}），用于订单查询与售后", [contactRequiredLabel(trade.value.contactRequired)]));
      return;
    }
    if (!contactValid(contact.value, trade.value.contactRequired)) {
      alert($t("联系方式格式不符（需要{0}）", [contactRequiredLabel(trade.value.contactRequired)]));
      return;
    }
  }
  showControls.value = false;
  controlsNeeded.value = [];
  controlAnswers.value = {};
  const needed: typeof controlsNeeded.value = [];
  checkoutCountries.value=null;
  checkoutNeedsQuote.value=false;
  for (const it of selectedItems.value) {
    const { data: p } = await getProduct(it.product_id);
    if (!p) { alert($t("读取商品填写信息失败，请重试")); return; }
    if (!validQuantity(p, it.quantity)) { alert($t('购买数量不符合商品规则，请调整后重试')); return; }
    checkoutNeedsQuote.value ||= !!p.card_purchase?.dynamic_quote;
 if((p.product_property || p.goods_type)==='physical'){const current:string[]|null=checkoutCountries.value;checkoutCountries.value=current===null?[...(p.shipping_countries || [])]:(current as string[]).filter((c:string)=>(p.shipping_countries || []).includes(c))}
 const req = p.controls || [];
 const key = `${it.product_id}:${it.sku_id || 0}`; controlAnswers.value[key] = {};
    if (req.length) needed.push({ productId: it.product_id, key, name: `${p.name} ${p.skus?.find(s => Number(s.id) === Number(it.sku_id))?.name || ""}`, controls: req });
  }
  if (needed.length) {
    controlsNeeded.value = needed;
    showControls.value = true;
    return;
  }
  await doCheckout();
}

const checkoutCountries=ref<string[]|null>(null);
const checkoutError = ref('');
async function doCheckout() {
  if (checkingOut.value) return;
  checkoutError.value = '';
  if (isGuestCart.value && captchaCfg.value.order && !captchaCode.value) {
    alert($t('请先完成安全验证'));
    return;
  }
  checkingOut.value = true;
  try {
    if (!(await refreshCartSetting(true))) return;
    if (!physicalOnly.value && checkoutCountries.value !== null && isGuestCart.value && queryPwd.value.trim().length < 4) {
      alert($t("游客购买实体商品须设置至少4位查询密码"));
      return;
    }
    const purchasedIds = selectedItems.value.map(i => i.id);
    const input = {
      items: selectedItems.value.map((i) => ({ product_id: i.product_id, sku_id: i.sku_id || undefined, quantity: i.quantity, control_answers:controlAnswers.value[`${i.product_id}:${i.sku_id || 0}`] })),
      coupon_code: couponCode.value || undefined,
      query_password: physicalOnly.value ? undefined : queryPwd.value,
      ref_code: getRefCode() || undefined,
      captcha_id: (isGuestCart.value && captchaCfg.value.order) ? captchaId.value : undefined,
      captcha_code: (isGuestCart.value && captchaCfg.value.order) ? captchaCode.value : undefined,
      contact: contact.value.trim() || undefined,
    };
    const { data, error, reason } = checkoutCountries.value !== null || checkoutNeedsQuote.value
      ? { data: await shippingCheckout.value!.open(input, checkoutCountries.value === null ? undefined : checkoutCountries.value), error: null, reason: undefined }
      : await createOrder(input);
    if (!data && !error) { captchaRef.value?.refresh(); return; }
    if (error || !data) {
      captchaRef.value?.refresh();
      checkoutError.value = error || $t("下单失败");
      // 购买门禁拒绝（插件要求）不是购物车数据问题，保留购物车与已填内容
      if (!purchaseError(reason)) await load();
      return;
    }
    // 下单成功后移除本次提交的商品，避免等待期间选择变化删掉其他商品。
    await clearPurchased(purchasedIds);
    rememberOrderPassword(data.order_no, queryPwd.value); // 支付成功自动取货用
    router.push(`/payment/${data.order_no}`);
  } catch (cause) {
    alert(cause instanceof Error ? cause.message : $t("下单失败，请重试"));
  } finally {
    checkingOut.value = false;
  }
}

// 查询密码（多商品合并单共用一个取货密码；结算栏输入）
const queryPwd = ref('');
</script>

<style scoped>
.cart-page { max-width: 860px; margin: 0 auto; display: flex; flex-direction: column; gap: 12px; }

/* ── 空态 ── */
.cart-empty {
  background: #fff; border: 1px solid #e5e7eb; border-radius: 12px;
  padding: 60px 20px; text-align: center;
}
.cart-empty-icon { font-size: 48px; color: var(--zc-primary); opacity: 0.65; margin-bottom: 12px; }
.cart-empty-text { color: #6b7280; font-size: 15px; margin-bottom: 16px; }

/* ── 工具栏 ── */
.cart-toolbar {
  display: flex; align-items: center; justify-content: space-between;
  background: #fff; border: 1px solid #e5e7eb; border-radius: 12px;
  padding: 12px 16px;
}
.cart-check { display: flex; align-items: center; gap: 8px; font-size: 14px; font-weight: 600; }

/* ── 商品行 ── */
.cart-purchase-error { margin: 16px auto; padding: 16px; max-width: 1000px; border: 1px solid #b91c1c; color: #991b1b; border-radius: 8px; overflow-wrap: anywhere; }
.cart-item {
  display: flex; align-items: center; gap: 14px;
  background: #fff; border: 1px solid #e5e7eb; border-radius: 12px;
  padding: 14px 16px;
}
.cart-item.invalid { opacity: 0.55; }
.cart-item-check { width: 16px; height: 16px; flex-shrink: 0; }
.cart-item-cover {
  width: 56px; height: 56px; border-radius: 10px; overflow: hidden; flex-shrink: 0;
  background: linear-gradient(135deg, var(--zc-primary-soft), var(--zc-primary-tint));
  display: flex; align-items: center; justify-content: center;
  text-decoration: none;
}
.cart-item-cover img { width: 100%; height: 100%; object-fit: cover; display: block; }
.cart-item-ph { font-size: 20px; font-weight: 700; color: var(--zc-primary-muted); }
.cart-item-info { flex: 1; min-width: 0; }
.cart-item-name {
  font-size: 14px; font-weight: 600; color: #111827; text-decoration: none;
  display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.cart-item-name:hover { color: var(--zc-primary); }
.cart-item-badges { display: flex; gap: 6px; margin-top: 4px; }
.cart-item-sku { margin-top: 2px; overflow-wrap: anywhere; }
.cart-item-price, .cart-item-subtotal { text-align: center; width: 76px; flex-shrink: 0; }
.cart-price { color: #ff5722; font-weight: 700; font-size: 14px; }
.cart-subtotal { font-weight: 700; font-size: 14px; color: #111827; }

.cart-item-qty { display: inline-flex; border: 1px solid #d1d5db; border-radius: 8px; overflow: hidden; flex-shrink: 0; }
.cart-qty-btn {
  width: 30px; height: 32px; border: none; background: #f8fafc; cursor: pointer;
  font-size: 14px; color: #374151;
}
.cart-qty-btn:hover:not(:disabled) { background: var(--zc-primary-soft); color: var(--zc-primary); }
.cart-qty-input {
  width: 48px; height: 32px; border: none; border-left: 1px solid #e5e7eb; border-right: 1px solid #e5e7eb;
  text-align: center; font-size: 13px; outline: none;
}

.cart-item-del {
  width: 28px; height: 28px; border: none; background: none; cursor: pointer; flex-shrink: 0;
  border-radius: 999px; color: #9ca3af; font-size: 13px; transition: all 0.15s;
}
.cart-item-del:hover { background: #fee2e2; color: #ef4444; }

/* ── 结算栏 ── */
.cart-checkout {
  display: flex; align-items: center; justify-content: space-between; gap: 16px; flex-wrap: wrap;
  background: #fff; border: 1px solid #e5e7eb; border-radius: 12px;
  padding: 14px 18px;
  position: sticky; bottom: 12px;
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.08);
}
.cart-total-row { display: flex; align-items: baseline; gap: 6px; margin-top: 4px; }
.cart-total-price { color: #ff5722; font-size: 22px; font-weight: 800; }
.cart-checkout-fields { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.cart-checkout-btn { padding: 10px 22px; font-weight: 700; }

/* ── 控件收集 ── */
.cart-controls {
  background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; padding: 18px;
}
.cart-controls-title { font-size: 15px; font-weight: 700; margin-bottom: 12px; }
.cart-controls-group { border-bottom: 1px solid #f3f4f6; padding: 10px 0; }
.cart-controls-group:last-child { border-bottom: none; }
.cart-controls-name { font-weight: 600; font-size: 13px; margin-bottom: 6px; }

/* ── 移动端：商品行两行化（第一行 勾选+封面+名称，第二行 单价+数量+小计+删除）── */
@media (max-width: 768px) {
  .cart-item { flex-wrap: wrap; row-gap: 10px; gap: 10px; padding: 12px; }
  /* 第一行占满剩余宽，把价格组挤到第二行 */
  .cart-item-info { flex: 1 1 calc(100% - 16px - 56px - 40px); }
  .cart-item-price { order: 1; width: auto; text-align: left; }
  .cart-item-qty { order: 2; margin-left: auto; }
  .cart-item-subtotal { order: 3; width: auto; text-align: right; }
  .cart-item-del { order: 4; }
  /* 结算栏：合计一行、输入与按钮整行铺满（sticky 条不再挤压） */
  .cart-checkout { padding: 12px; }
  .cart-checkout-fields { width: 100%; }
  .cart-checkout-fields .input { max-width: none !important; flex: 1 1 150px; min-width: 0; }
  .cart-checkout-btn { flex: 1 1 100%; }
  .cart-controls { padding: 14px; }
}
</style>
