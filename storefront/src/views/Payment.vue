<template>
  <div class="pay-page">
    <!-- 加载态 -->
    <div v-if="phase === 'loading'" class="pay-center-card">
      <div class="pay-loading-icon pulse">⏳</div>
      <div class="pay-loading-title">{{ $t('正在加载订单…') }}</div>
    </div>

    <div v-else-if="phase === 'error'" class="pay-center-card">
      <div class="pay-state-title">{{ $t('暂时无法查询订单') }}</div>
      <div class="muted" role="alert">{{ uiText(error) }}</div>
      <p class="muted">{{ $t('已付款请勿重复支付。可通过下单邮箱验证恢复订单访问。') }}</p>
      <OrderAccessRecovery :order-no="orderNo" @recovered="retryOrder" />
      <details><summary>{{ $t('虚拟商品或历史订单：使用查询密码') }}</summary>
      <form @submit.prevent="retryOrder">
        <label for="order-query-password">{{ $t('查询密码（游客订单）') }}</label>
        <input id="order-query-password" v-model="queryPassword" class="input" type="password" autocomplete="off" />
        <div class="pay-btn-row">
          <button class="btn btn-primary" type="submit" :disabled="retrying">{{ retrying ? $t('查询中…') : $t('重新查询') }}</button>
          <router-link class="btn btn-outline" :to="`/fetch?order_no=${orderNo}`">{{ $t('前往取货') }}</router-link>
        </div>
      </form></details>
    </div>

    <!-- 已取消 / 已过期 -->
    <div v-else-if="phase === 'closed'" class="pay-center-card">
      <div class="pay-state-icon gray">{{ order?.status === 'canceled' ? '🚫' : '⏰' }}</div>
      <div class="pay-state-title">{{ order?.status === 'refunded' ? $t('订单已退款') : order?.status === 'canceled' ? $t('订单已取消') : $t('订单已超时') }}</div>
      <div class="muted">{{ $t('订单号：') }}{{ orderNo }} · {{ order?.status === 'refunded' ? $t('请核对退款记录') : $t('未完成支付') }}</div>
      <div class="pay-btn-row">
        <router-link class="btn btn-primary" to="/products">{{ $t('重新选购') }}</router-link>
        <router-link class="btn btn-outline" to="/member?tab=orders">{{ $t('我的订单') }}</router-link>
      </div>
    </div>

    <!-- 支付成功 🎉 -->
    <div v-else-if="phase === 'success'" class="pay-center-card">
      <div class="pay-state-icon green pop">✓</div>
      <div class="pay-state-title">{{ $t('支付成功') }}</div>
      <div class="muted" style="margin-bottom: 4px;">{{ $t('订单号：') }}{{ orderNo }}</div>
      <div style="margin-bottom: 6px;">{{ $t('支付金额') }} <b class="pay-amount">{{ formatBaseExact(order?.paid_total_amount || order?.total_amount,order?.paid_total_cents || order?.total_cents || 0, order?.currency) }}</b></div>

      <div v-if="Number(order?.paid_fee_cents) > 0" class="muted">{{ $t('含支付手续费') }} {{ formatBaseMoney(order?.paid_fee_cents || 0) }}</div>
      <!-- 自动取货：卡密直接展示（会话内记忆查询密码；失败降级提示去取货页） -->
      <DeliveryResults v-if="!order?.items.some(i=>['sms_activation','social_service'].includes(i.delivery_kind || '')) && delivery?.items.length" :items="delivery.items" />
      <p v-if="Number(order?.commerce_version)===1" class="muted">{{ $t('实体商品已进入配送流程，请在订单详情查看包裹并确认收货。') }}</p>
      <div v-if="order?.items.some(i=>i.goods_type!=='physical' && !['sms_activation','social_service'].includes(i.delivery_kind || ''))" class="pay-fetch-hint">
        <span>{{ ['delivered', 'completed'].includes(order?.status || '') ? $t('交付已完成，凭订单号与查询密码查看结果') : $t('已付款，正在安排交付。人工服务请在订单详情查看进度，请勿重复付款。') }}</span>
        <router-link class="btn btn-primary" :to="`/fetch?order_no=${orderNo}`">{{ $t('前往取货') }}</router-link>
      </div>

      <p v-if="order?.items.some(i=>i.delivery_kind==='social_service')" class="muted">{{ $t('付款已确认，请前往订单详情查看服务进度与退款状态。') }}</p>
      <p v-if="order?.items.some(i=>i.delivery_kind==='sms_activation')" class="muted">{{ $t('正在获取号码，请前往订单详情查看短信和取消/完成状态。') }}</p>
      <p v-if="physicalOnly" class="muted">{{ $t('请保存订单访问链接，换设备可通过邮箱验证找回') }}</p>
      <p v-else class="muted">{{ $t('请保存订单号和下单时的查询密码，游客也可随时查询、取货，无需注册。') }}</p>
      <div class="pay-btn-row">
        <button class="btn btn-primary" @click="checkOnce(true)">{{ physicalOnly ? $t('刷新订单状态') : $t('刷新发货结果') }}</button>
        <button v-if="physicalOnly && getOrderAccessToken(orderNo)" class="btn btn-outline" @click="saveAccessLink">{{ copiedAccessLink ? $t('已复制') : $t('复制订单访问链接') }}</button>
        <router-link class="btn btn-outline" :to="`/order/${orderNo}`">{{ $t('查看订单详情') }}</router-link>
        <router-link class="btn btn-outline" to="/products">{{ $t('继续购物') }}</router-link>
      </div>
    </div>

    <!-- 等待回调（轮询超时兜底） -->
    <div v-else-if="phase === 'waiting'" class="pay-center-card">
      <div class="pay-state-icon amber pulse">🕒</div>
      <div class="pay-state-title">{{ $t('支付处理中') }}</div>
      <div class="muted">{{ $t('如已完成支付，到账可能有数秒延迟') }}</div>
      <div class="pay-btn-row">
        <button class="btn btn-primary" @click="checkOnce(true)">{{ $t('刷新支付状态') }}</button>
        <router-link class="btn btn-outline" :to="`/fetch?order_no=${orderNo}`">{{ $t('前往取货') }}</router-link>
      </div>
    </div>

    <!-- 扫码支付中 -->
    <div v-else-if="phase === 'qrcode'" class="pay-qr-layout">
      <div class="pay-qr-main">
        <div class="pay-qr-head">
          <span class="pay-channel-icon">{{ payingChannel ? emojiOf(selected.method || payingChannel.code, payingChannel.driver) : '💳' }}</span>
          <div>
            <div class="pay-qr-title">{{ payingChannel?.name || $t('扫码支付') }}</div>
            <div class="muted">{{ $t('请使用手机扫一扫完成支付') }}</div>
          </div>
          <span v-if="countdownText" class="pay-countdown" :class="{ danger: countdownDanger }">{{ countdownText }}</span>
        </div>
        <div class="pay-qr-box">
          <img v-if="qrDataUrl" :src="qrDataUrl" :alt="$t('支付二维码')" />
          <div v-else class="pay-qr-loading">{{ $t('生成二维码中…') }}</div>
        </div>
        <PaymentBreakdown :quote="paidQuote" />
        <div class="pay-qr-hint">
          <span class="dot-loader"><span></span><span></span><span></span></span> {{ $t('正在检测支付结果，付款成功后可查看交付进度与结果') }} </div>
        <button class="pay-change" @click="backToSelect">{{ $t('← 更换支付方式') }}</button>
      </div>
      <aside class="pay-side">
        <div class="pay-side-row"><span class="muted">{{ $t('订单号') }}</span><span class="pay-mono">{{ orderNo }}</span></div>
        <div class="pay-side-row"><span class="muted">{{ $t('下单时间') }}</span><span>{{ fmtTime(order?.created_at) }}</span></div>
        <div class="pay-side-row"><span class="muted">{{ $t('商品') }}</span><span>{{ itemCount }} {{ $t('件') }}</span></div>
        <div class="pay-side-row total"><span>{{ $t('实付') }}</span><b class="pay-amount">{{ formatBaseExact(paidQuote?.total_amount || order?.total_amount,paidQuote?.total_cents || order?.total_cents || 0, order?.currency) }}</b></div>
      </aside>
    </div>

    <!-- 跳转支付中 -->
    <div v-else-if="phase === 'redirect'" class="pay-center-card">
      <div class="pay-state-icon blue">🚀</div>
      <div class="pay-state-title">{{ $t('正在前往收银台') }}</div>
      <PaymentBreakdown :quote="paidQuote" :crypto-gateway="['upay','bepusdt'].includes(payingChannel?.driver || '')" :order-currency="order?.currency" />
      <p v-if="redirectExpired" class="error">{{ $t('支付链接已过期。如已付款，请等待到账确认，切勿重复支付。') }}</p>
      <div class="muted">{{ $t('使用 {0} 完成支付；支付后本页自动检测', [payingChannel?.name || $t('所选渠道')]) }}</div>
      <p v-if="payingChannel?.driver === 'mpay'" class="muted">{{ $t('请按 MPAY 收银台显示的准确金额和备注付款，已付款请勿重复支付。') }}</p>
      <div class="pay-btn-row">
        <button class="btn btn-primary" :disabled="redirectExpired" @click="openRedirect">{{ $t('重新打开收银台') }}</button>
        <button v-if="!redirectParams" class="btn btn-outline" :disabled="redirectExpired" @click="copyLink">{{ $t('复制支付链接') }}</button>
        <button class="btn btn-outline" @click="backToSelect">{{ $t('更换支付方式') }}</button>
      </div>
      <div class="pay-qr-hint" style="margin-top: 14px;">
        <span class="dot-loader"><span></span><span></span><span></span></span> {{ $t('正在检测支付结果…') }} </div>
    </div>

    <!-- 选择支付（默认态） -->
    <div v-else class="pay-select">
      <!-- 订单摘要 -->
      <div class="pay-summary">
        <div class="pay-summary-head">
          <span class="muted">{{ $t('订单号') }}</span>
          <span class="pay-mono">{{ orderNo }}</span>
          <span v-if="countdownText" class="pay-countdown" :class="{ danger: countdownDanger }">⏱ {{ countdownText }}</span>
        </div>
        <div class="pay-summary-amount">
          <span>{{ $t('订单金额') }}</span>
          <b class="pay-amount">{{ formatBaseExact(order?.total_amount,order?.total_cents || 0, order?.currency) }}</b>
        </div>
        <div class="pay-summary-meta">
          <span class="muted">{{ $t('下单时间') }} {{ fmtTime(order?.created_at) }}</span>
          <span class="muted">{{ $t('商品数量：{0}', [itemCount]) }}</span>
        </div>
      </div>

      <!-- 渠道网格（方式级收银台，与充值页共用组件） -->
      <div class="pay-channels" :inert="submitting || refreshing">
        <div class="pay-channels-title">{{ $t('选择支付方式') }}</div>
        <PayChannelGrid
          :options="payOptions"
          :channel="selected.channel"
          :method="selected.method"
          @select="selectPayment"
        />
        <div v-if="hasWallet" class="pay-btn-row">
          <button class="btn btn-outline" :disabled="balanceRefreshing" @click="refreshBalance">{{ balanceRefreshing ? $t('查询余额中…') : $t('刷新余额') }}</button>
          <router-link class="btn btn-outline" to="/member?tab=recharge">{{ $t('去充值') }}</router-link>
        </div>
      </div>

      <div v-if="error" class="error" style="margin-bottom: 12px;">{{ uiText(error) }}</div>

      <PaymentBreakdown :quote="quote" :loading="refreshing || quoteLoading" :error="quoteError" :crypto-gateway="selectedCrypto" :order-currency="order?.currency" @retry="initializePayment" />
      <button v-if="(!checkoutReady || timeWarning) && !refreshing" type="button" class="btn btn-outline" @click="initializePayment">{{ $t('刷新支付信息') }}</button>
      <p v-if="quoteChanged" role="status" class="pay-notice">{{ $t('支付信息已更新，请重新核对后再付款。') }}</p>
      <section v-if="preview && !timeWarning" class="pay-preview">
        <template v-if="preview.mode === 'fixed' && preview.asset && preview.network">
          <strong>{{ $t('请使用 {0} 网络的 {1} 付款', [preview.network, preview.asset]) }}</strong>
          <p>{{ $t('请预留网络手续费。准备期间，订单倒计时仍会继续。') }}</p>
          <template v-if="helpLink && !submitting">
            <p v-if="preview.help_text" class="pay-help-text">{{ preview.help_text }}</p>
            <a :href="helpLink.href" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer"
               @click="invalidateCheckout" @auxclick.middle="invalidateCheckout">{{ $t('查看换币帮助') }} · {{ helpLink.host }} ↗</a>
            <p>{{ $t('第三方服务可能收费。换币后请返回此页确认支付。') }}</p>
          </template>
        </template>
        <strong v-else-if="preview.mode === 'cashier'">{{ $t('请在收银台选择币种和网络。') }}</strong>
      </section>
      <p v-if="timeWarning" role="alert" class="error">{{ timeWarning }}</p>
      <button class="pay-submit" :disabled="!canPay" @click="pay">
        {{ submitting ? $t('创建支付中…') : !quote ? $t('等待计算金额') : selectedCrypto ? $t('前往收银台') : $t('立即支付 {0}', [formatPaymentAmount(quote)]) }}
      </button>
      <div class="pay-assure">{{ $t('🔒 支付过程安全加密 · 付款后按商品交付方式处理') }}</div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { uiText, t as $t, localeTag } from '@/i18n';

import DeliveryResults from '@/components/DeliveryResults.vue';
import { submitPaymentForm as submitForm } from "@/utils/payment-form";
import { ref, computed, onMounted, onUnmounted, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import QRCode from 'qrcode';
import OrderAccessRecovery from '@/components/OrderAccessRecovery.vue';
import { getOrderAccessToken, orderAccessLink, getBalance, createPayment, fetchPaymentChannels, getOrder, fetchDelivery, getOrderPassword, rememberOrderPassword, type ChannelItem, type OrderDetail, type FetchDeliveryReply } from '@/api';
import { amountUnits, fractionalCent } from '../../../packages/money/precise';
import { getToken, formatBaseExact, formatMoney, formatBaseMoney, formatPaymentAmount } from '@/api/client';
import { flattenPayOptions, emojiOf } from '@/composables/pay-options';
import PayChannelGrid from '@/components/PayChannelGrid.vue';
import PaymentBreakdown from '@/components/PaymentBreakdown.vue';
import { usePaymentQuote } from '@/composables/payment-quote';
import type { PaymentQuote } from '@/api';

const route = useRoute();
const router = useRouter();
const orderNo = String(route.params.orderNo || '');

// ── 六态：loading → select / qrcode / redirect / success / waiting / closed ──
type Phase = 'loading' | 'select' | 'qrcode' | 'redirect' | 'success' | 'waiting' | 'closed' | 'error';
const phase = ref<Phase>('loading');

const order = ref<OrderDetail | null>(null);
const channels = ref<ChannelItem[]>([]);
// 方式级选择：channel=渠道码 + method=方式 code（单方式渠道 method 为空串）
const selected = ref<{ channel: string; method: string }>({ channel: '', method: '' });
let selectionTouched = false;
function selectPayment(channel: string, method: string) {
  if (submitting.value || refreshing.value) return;
  selectionTouched = true;
  selected.value = { channel, method };
  error.value = '';
  quoteChanged.value = false;
}
const payingChannel = ref<ChannelItem | null>(null);
const selectedDriver = computed(() => channels.value.find(c => c.code === selected.value.channel)?.driver);
const checkoutReady = ref(false);
const refreshing = ref(false);
const quoteChanged = ref(false);
let previousQuoteKey = '';
const submitting = ref(false);
const error = ref('');
const queryPassword = ref('');
const physicalOnly=computed(()=>!!order.value?.items?.length && order.value.items.every(i=>i.goods_type==='physical'));
const copiedAccessLink=ref(false);
async function saveAccessLink(){try{await navigator.clipboard.writeText(orderAccessLink(orderNo));copiedAccessLink.value=true;}catch{error.value=$t('无法复制链接，请允许剪贴板权限后重试');}}
const retrying = ref(false);
const paidQuote = ref<PaymentQuote | null>(null);
const { quote, quoteLoading, quoteError } = usePaymentQuote(() =>
  checkoutReady.value && phase.value === 'select' && order.value?.status === 'pending_payment' && selected.value.channel ? {
    order_no: orderNo, channel: selected.value.channel, method: selected.value.method,
    scene: 'purchase', query_password: getOrderPassword(orderNo), order_access_token: getOrderAccessToken(orderNo),
  } : null,
);
watch(quote, current => {
  if (!current) return;
  quoteChanged.value = !!previousQuoteKey && current.quote_key !== previousQuoteKey;
  previousQuoteKey = '';
});
const preview = computed(() => selectedDriver.value === 'bepusdt' ? quote.value?.bepusdt_checkout : undefined);
const selectedCrypto = computed(() => selectedDriver.value === 'upay' || !!preview.value);
const helpLink = computed(() => {
  const info = preview.value;
  if (info?.mode !== 'fixed' || !info.help_url || Number(quote.value?.payment_id)) return null;
  try {
    const url = new URL(info.help_url);
    return url.protocol === 'https:' && !url.username && !url.password ? url : null;
  } catch { return null; }
});


// 二维码 / 跳转
const qrDataUrl = ref('');
const redirectUrl = ref('');
const redirectParams = ref<Record<string, string> | null>(null);

// 自动取货结果
const delivery = ref<FetchDeliveryReply | null>(null);
const copied = ref<number | null>(null);
const copiedAll = ref(false);

// 轮询（4s；3 分钟超时进等待回调态）
const PAID_STATES = ['paid', 'fulfilling', 'partially_delivered', 'delivered', 'completed'];
let pollTimer: ReturnType<typeof setInterval> | null = null;
let pollCount = 0;
const POLL_MAX = 45;

// 倒计时
const countdown = ref<number | null>(null);
const now = ref(Math.floor(Date.now() / 1000));
function linkExpired(at: number) {
  const expiry = Number(paidQuote.value?.bepusdt_checkout?.expires_at);
  return expiry > 0 && at >= expiry;
}
const redirectExpired = computed(() => linkExpired(now.value));
const timeWarning = computed(() => {
  if (countdown.value === 0) return $t('订单支付时间已结束，请刷新订单状态。');
  if (!preview.value) return '';
  const expiry = Number(preview.value.expires_at);
  if (expiry > 0 && expiry <= now.value) return $t('支付链接已过期。如已付款，请等待到账确认，切勿重复支付。');
  if (!expiry && countdown.value !== null && countdown.value < 180) return $t('剩余支付时间不足 180 秒，请重新下单');
  return '';
});
let cdTimer: ReturnType<typeof setInterval> | null = null;
const countdownText = computed(() => {
  if (countdown.value === null) return '';
  if (countdown.value <= 0) return $t("等待确认状态");
  const m = Math.floor(countdown.value / 60);
  const s = countdown.value % 60;
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
});
const countdownDanger = computed(() => countdown.value !== null && countdown.value <= 300);

const itemCount = computed(() => order.value?.items?.reduce((s, i) => s + i.quantity, 0) || 0);

// 渠道 → 收银台方式级选项（共享逻辑见 composables/pay-options.ts）
const walletExact = ref<string>();
const walletBalance = ref<number | null>(null);
const walletState = ref<'loading' | 'ready' | 'error'>('loading');
const balanceRefreshing = ref(false);
const hasWallet = computed(() => channels.value.some(c => c.driver === 'wallet'));
let balanceRequest = 0;
let disposed = false;
let balanceIdentity: string | null = null;
const payOptions = computed(() => flattenPayOptions(channels.value.filter(c=>!fractionalCent(order.value?.total_amount) || c.driver==='wallet')).map(option => {
  if (channels.value.find(c => c.code === option.channel)?.driver !== 'wallet') return option;
  const available = walletBalance.value;
  const need = Number(order.value?.total_cents || 0);
  const ready = walletState.value === 'ready' && available !== null;
  const au=amountUnits(walletExact.value,available ?? undefined),nu=amountUnits(order.value?.total_amount,need);
  const shortage = ready && au!==null && nu!==null && au<nu ? 1 : 0;
  return { ...option, disabled: !ready || shortage > 0,
    availability: !ready ? (walletState.value === 'error' ? $t("余额查询失败，请重试") : $t("正在查询可用余额…"))
      : $t("可用余额 {0}{1}", [formatBaseExact(walletExact.value,available ?? 0), shortage > 0 ? $t("，余额不足") : '']) };
}));
const selectedAvailable = computed(() => payOptions.value.some(o => !o.disabled && o.channel === selected.value.channel && o.method === selected.value.method));
const canPay = computed(() => phase.value === 'select' && checkoutReady.value && selectedAvailable.value &&
  !submitting.value && !refreshing.value && !quoteLoading.value && !!quote.value?.quote_key && !timeWarning.value);
watch(payOptions, options => {
  if (options.some(o => !o.disabled && o.channel === selected.value.channel && o.method === selected.value.method)) return;
  // A selected wallet becoming unavailable requires a deliberate new choice.
  if (selected.value.channel) { selectionTouched = true; error.value = $t("所选支付方式暂不可用，请刷新余额或选择其他支付方式"); selected.value = { channel: '', method: '' }; return; }
  if (selectionTouched) return;
  const first = options.find(o => !o.disabled);
  if (first) selected.value = { channel: first.channel, method: first.method };
});
async function refreshBalance() {
  if (!hasWallet.value || disposed) return;
  const token = getToken();
  const request = ++balanceRequest;
  if (balanceIdentity !== token) { walletBalance.value = null; balanceIdentity = token; }
  balanceRefreshing.value = true;
  if (walletBalance.value === null) walletState.value = 'loading';
  if (!token) { walletBalance.value = null; walletState.value = 'error'; balanceRefreshing.value = false; return; }
  const { data } = await getBalance().catch(() => ({ data: null }));
  if (disposed || request !== balanceRequest) return;
  balanceRefreshing.value = false;
  if (token !== getToken()) { walletBalance.value = null; walletState.value = 'error'; return; }
  walletExact.value=data?.available_amount;
  const value = Number(data?.available_cents ?? 0);
  walletBalance.value = data && Number.isSafeInteger(value) && value >= 0 ? value : null;
  walletState.value = walletBalance.value === null ? 'error' : 'ready';
}
function invalidateCheckout() {
  if (quote.value) previousQuoteKey = quote.value.quote_key;
  checkoutReady.value = false;
  quoteChanged.value = false;
  stopPolling();
}

function refreshOnFocus() {
  if (document.hidden || submitting.value || refreshing.value || disposed) return;
  now.value = Math.floor(Date.now() / 1000);
  if (phase.value === 'select') void initializePayment();
  else if (['redirect', 'qrcode', 'waiting'].includes(phase.value)) void checkOnce();
}
function restorePage(event: PageTransitionEvent) { if (event.persisted) refreshOnFocus(); }
function refreshStoredBalance() { if (phase.value === 'select') void refreshBalance(); }


onMounted(async () => {
  // 支付回跳/分享兜底：?pwd= 直填会话记忆（不落 URL 历史——replace 清参）
  const qpwd = route.query.pwd;
  if (typeof qpwd === 'string' && qpwd) {
    rememberOrderPassword(orderNo, qpwd);
    router.replace({ path: `/payment/${orderNo}` });
  }
  window.addEventListener('focus', refreshOnFocus);
  window.addEventListener('storage', refreshStoredBalance);
  window.addEventListener('pageshow', restorePage);
  document.addEventListener('visibilitychange', refreshOnFocus);
  await initializePayment();
});

async function initializePayment() {
  if (refreshing.value || submitting.value || disposed) return;
  refreshing.value = true;
  invalidateCheckout();
  try {
    if (!await refreshOrder()) return;
    if (phase.value === 'success') { await loadDelivery(); if (!order.value?.commerce_version && !['delivered', 'completed'].includes(order.value?.status || '')) startPolling(); return; }
    if (phase.value !== 'select') return;
    const { data, error: channelError } = await fetchPaymentChannels();
    if (disposed) return;
    if (!data) { error.value = channelError || $t('网络异常，请重试'); return; }
    channels.value = (data.channels || []).filter(c=>!order.value?.items.some(i=>['sms_activation','social_service'].includes(i.delivery_kind || '')) || c.driver==='wallet');
    await refreshBalance();
    if (disposed) return;
    if (!selectionTouched && !previousQuoteKey) {
      const first = payOptions.value.find(option => !option.disabled);
      if (first) selected.value = { channel: first.channel, method: first.method };
    }
    checkoutReady.value = true;
    startPolling();
  } catch {
    error.value = $t('网络异常，请重试');
  } finally {
    refreshing.value = false;
  }
}

async function retryOrder() {
  retrying.value = true;
  if (queryPassword.value) rememberOrderPassword(orderNo, queryPassword.value);
  try { await initializePayment(); } finally { retrying.value = false; }
}

onUnmounted(() => {
  disposed = true;
  balanceRequest++;
  window.removeEventListener('focus', refreshOnFocus);
  window.removeEventListener('storage', refreshStoredBalance);
  window.removeEventListener('pageshow', restorePage);
  document.removeEventListener('visibilitychange', refreshOnFocus);
  stopPolling();
  stopCountdown();
});

// ── 订单加载与状态分发 ──
// 游客订单查询需带下单时密码（会话记忆）；登录本人订单免密——两参数都传由后端裁决
let orderRequest = 0;
async function refreshOrder() {
  const request = ++orderRequest;
  const pwd = getOrderPassword(orderNo);
  const { data, error: loadError } = await getOrder(orderNo, pwd || undefined).catch(() => ({ data: null, get error() { return $t("网络异常，请重试"); } }));
  if (disposed || request !== orderRequest) return false;
  if (!data) {
    error.value = loadError || $t("订单加载失败，请重试");
    if (!order.value) phase.value = 'error';
    return false;
  }
  error.value = '';
  order.value = data;
  if (data.expires_at) startCountdown(data.expires_at);
  decidePhase();
  return true;
}

function decidePhase() {
  const st = order.value?.status;
  if (!st) return;
  if (PAID_STATES.includes(st)) phase.value = 'success';
  else if (st === 'canceled' || st === 'expired' || st === 'refunded') phase.value = 'closed';
  else if (phase.value === 'loading' || phase.value === 'error') phase.value = 'select';
}

// ── 轮询 ──
let pollRevision = 0;
function startPolling() {
  stopPolling();
  if (disposed) return;
  const revision = pollRevision;
  let busy = false;
  pollCount = 0;
  pollTimer = setInterval(async () => {
    if (busy || document.hidden) return;
    busy = true;
    const loaded = await refreshOrder();
    busy = false;
    if (revision !== pollRevision) return;
    if (!loaded) { stopPolling(); return; }
    pollCount += 1;
    const st = order.value?.status;
    if (st && PAID_STATES.includes(st)) {
      phase.value = 'success';
      await loadDelivery();
      if (order.value?.commerce_version || ['delivered', 'completed'].includes(st) || pollCount >= POLL_MAX) stopPolling();
      return;
    }
    if (phase.value === 'closed') { stopPolling(); return; }
    if (pollCount >= POLL_MAX) {
      stopPolling();
      if (phase.value === 'redirect' || phase.value === 'qrcode') phase.value = 'waiting';
    }

  }, 4000);
}
function stopPolling() {
  pollRevision++;
  orderRequest++;
  if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
}

async function checkOnce(manual = false) {
  if (!await refreshOrder()) return;
  decidePhase();
  if (phase.value === 'success') { await loadDelivery(); if (!order.value?.commerce_version && !['delivered', 'completed'].includes(order.value?.status || '')) startPolling(); return; }
  if (manual && phase.value === 'waiting') window.alert($t("暂未检测到支付，请稍后再试"));
  if (phase.value === 'qrcode' || phase.value === 'redirect' || phase.value === 'waiting') startPolling();
}

// ── 倒计时 ──
function startCountdown(expiresAt: number) {
  stopCountdown();
  const tick = () => {
    now.value = Math.floor(Date.now() / 1000);
    countdown.value = Math.max(0, expiresAt - now.value);
  };
  tick();
  cdTimer = setInterval(tick, 1000);
}
function stopCountdown() {
  if (cdTimer) { clearInterval(cdTimer); cdTimer = null; }
}

// ── 支付创建 ──
async function pay() {
  if (!canPay.value || !quote.value) return;
  stopPolling();
  submitting.value = true;
  error.value = '';
  qrDataUrl.value = '';
  redirectUrl.value = '';
  redirectParams.value = null;
  payingChannel.value = channels.value.find((c) => c.code === selected.value.channel) || null;
  const { data, error: err } = await createPayment(orderNo, selected.value.channel, selected.value.method, quote.value.quote_key, getOrderPassword(orderNo));
  submitting.value = false;
  if (disposed) return;
  if (err || !data) {
    if (payingChannel.value?.driver === 'wallet') walletBalance.value = null;
    await initializePayment();
    if (phase.value === 'select' && !error.value) error.value = err || $t("创建支付失败");
    return;
  }
  paidQuote.value = data.quote || quote.value;

  const payload = data.payload || '';
  // 余额支付：同步扣款即完成，不走收银台跳转（后端 payload 为本页地址，避免弹窗）
  if (payingChannel.value?.driver === 'wallet') {
    // The debit succeeded. A slow or failed order read must not re-enable payment.
    phase.value = 'waiting';
    startPolling();
    await checkOnce();
    return;
  }
  if (data.type === 'qrcode') {
    submitting.value = true;
    let content = payload;
    try { const parsed = JSON.parse(payload); content = parsed.code_url || payload; } catch { /* 原文即内容 */ }
    qrDataUrl.value = await makeQr(content);
    submitting.value = false;
    if (disposed) return;
    phase.value = 'qrcode';
  } else if (data.type === 'params') {
    // 易支付表单 POST：自动提交
    try {
      const p = JSON.parse(payload);
      redirectUrl.value = p.url || '';
      redirectParams.value = p.params || {};
      phase.value = 'redirect';
      openRedirect();
    } catch { error.value = $t("支付参数异常"); }
  } else {
    let url = payload;
    try { const parsed = JSON.parse(payload); url = parsed.url || payload; } catch { /* 原文即 URL */ }
    redirectUrl.value = url;
    phase.value = 'redirect';
    openRedirect();
  }
  startPolling();
}

async function makeQr(content: string): Promise<string> {
  if (content.startsWith('data:image') || content.startsWith('http')) return content;
  try {
    return await QRCode.toDataURL(content, { width: 220, margin: 1, errorCorrectionLevel: 'M' });
  } catch {
    return '';
  }
}

function openRedirect() {
  if (!redirectUrl.value || linkExpired(Math.floor(Date.now() / 1000))) return;
  if (redirectParams.value) { submitForm(redirectUrl.value, redirectParams.value); return; }
  // 新窗口打开 + noopener 防反向控制（大厂同款纪律）
  window.open(redirectUrl.value, '_blank', 'noopener');
}

async function copyLink() {
  if (!redirectUrl.value || linkExpired(Math.floor(Date.now() / 1000))) return;
  try {
    await navigator.clipboard.writeText(redirectUrl.value);
    window.alert($t("支付链接已复制"));
  } catch { /* 忽略 */ }
}

function backToSelect() {
  phase.value = 'select';
  void initializePayment();
  qrDataUrl.value = '';
  redirectUrl.value = '';
  redirectParams.value = null;
}

// ── 支付成功：自动取货（会话内记忆的查询密码；失败降级去取货页）──
async function loadDelivery() {
 if(order.value?.items.every(i=>i.goods_type==='physical'))return;
  const pwd = getOrderPassword(orderNo);
  if (!pwd && !getToken() && !getOrderAccessToken(orderNo)) return;
  const { data } = await fetchDelivery(orderNo, pwd).catch(() => ({ data: null }));
  if (data) delivery.value = data;
}

async function copyOne(content: string, index: number) {
  try {
    await navigator.clipboard.writeText(content);
    copied.value = index;
    setTimeout(() => { if (copied.value === index) copied.value = null; }, 1500);
  } catch { /* 忽略 */ }
}
async function copyAll() {
  if (!delivery.value) return;
  try {
    await navigator.clipboard.writeText(delivery.value.items.map((i) => i.content).join('\n'));
    copiedAll.value = true;
    setTimeout(() => (copiedAll.value = false), 1500);
  } catch { /* 忽略 */ }
}

function fmtTime(ts?: number): string {
  return ts ? new Date(ts * 1000).toLocaleString(localeTag.value) : '-';
}
</script>

<style scoped>
.pay-page { max-width: 760px; margin: 0 auto; display: flex; flex-direction: column; gap: 16px; }

/* ── 居中态卡（成功/等待/关闭/跳转）── */
.pay-center-card {
  background: #fff; border: 1px solid #e5e7eb; border-radius: 14px;
  padding: 36px 24px; text-align: center;
  box-shadow: 0 4px 16px rgba(15, 23, 42, 0.05);
}
.pay-state-icon {
  width: 64px; height: 64px; margin: 0 auto 14px;
  border-radius: 999px; display: flex; align-items: center; justify-content: center;
  font-size: 30px;
}
.pay-state-icon.green { background: #dcfce7; color: #16a34a; font-size: 34px; font-weight: 800; }
.pay-state-icon.amber { background: #fef3c7; }
.pay-state-icon.gray { background: #f3f4f6; }
.pay-state-icon.blue { background: #dbeafe; }
.pay-state-title { font-size: 20px; font-weight: 800; color: #111827; margin-bottom: 6px; }
.pay-loading-icon { font-size: 36px; margin-bottom: 10px; }
.pay-loading-title { color: #6b7280; }
.pulse { animation: pulse 1.6s ease-in-out infinite; }
@keyframes pulse { 0%, 100% { opacity: 1; } 50% { opacity: 0.5; } }
.pop { animation: pop 0.45s cubic-bezier(0.34, 1.56, 0.64, 1); }
@keyframes pop { 0% { transform: scale(0.4); opacity: 0; } 100% { transform: scale(1); opacity: 1; } }

.pay-amount { color: #ff5722; font-size: 24px; font-weight: 800; }
.pay-btn-row { display: flex; gap: 10px; justify-content: center; margin-top: 18px; flex-wrap: wrap; }
.pay-mono { font-family: ui-monospace, Menlo, monospace; font-size: 13px; word-break: break-all; }

/* ── 成功态卡密 ── */
.pay-cards { text-align: left; background: #f8fafc; border: 1px solid #f1f5f9; border-radius: 12px; padding: 14px; margin-top: 18px; }
.pay-cards-head { display: flex; justify-content: space-between; align-items: center; font-size: 13px; font-weight: 700; margin-bottom: 10px; }
.pay-copy-all { border: none; background: none; color: var(--zc-primary); font-size: 13px; cursor: pointer; }
.pay-copy-all:hover { text-decoration: underline; }
.pay-card-row {
  display: flex; align-items: center; gap: 10px;
  background: #fff; border: 1px solid #e5e7eb; border-radius: 8px;
  padding: 10px 12px; margin-bottom: 8px;
}
.pay-card-row:last-child { margin-bottom: 0; }
.pay-card-index { font-size: 11px; color: #9ca3af; width: 22px; flex-shrink: 0; }
.pay-card-code { flex: 1; font-family: ui-monospace, Menlo, monospace; font-size: 13px; word-break: break-all; user-select: all; }
.pay-card-copy {
  border: none; background: none; cursor: pointer; flex-shrink: 0;
  font-size: 12px; color: var(--zc-primary); padding: 4px 8px; border-radius: 6px; opacity: 0.55; transition: all 0.15s;
}
.pay-card-row:hover .pay-card-copy { opacity: 1; }
.pay-card-copy:hover { background: var(--zc-primary-soft); }
.pay-fetch-hint {
  display: flex; align-items: center; justify-content: center; gap: 12px; flex-wrap: wrap;
  background: var(--zc-primary-soft); border: 1px solid var(--zc-primary-tint); border-radius: 10px; padding: 14px; margin-top: 18px; font-size: 13px;
}

/* ── 扫码态 ── */
.pay-qr-layout { display: grid; grid-template-columns: 1fr; gap: 16px; }
@media (min-width: 768px) { .pay-qr-layout { grid-template-columns: 1.6fr 1fr; } }
.pay-qr-main { background: #fff; border: 1px solid #e5e7eb; border-radius: 14px; padding: 20px; text-align: center; }
.pay-qr-head { display: flex; align-items: center; gap: 10px; text-align: left; margin-bottom: 16px; }
.pay-qr-title { font-size: 15px; font-weight: 700; color: #111827; }
.pay-countdown {
  margin-left: auto; font-family: ui-monospace, Menlo, monospace; font-size: 13px; font-weight: 700;
  background: #dcfce7; color: #15803d; padding: 3px 10px; border-radius: 999px;
}
.pay-countdown.danger { background: #fee2e2; color: #b91c1c; }
.pay-channel-icon {
  width: 38px; height: 38px; border-radius: 10px; flex-shrink: 0;
  background: #f1f5f9; display: inline-flex; align-items: center; justify-content: center; font-size: 18px;
}
.pay-qr-box {
  width: 244px; margin: 0 auto; background: #fff; border: 1px solid #e5e7eb;
  border-radius: 12px; padding: 12px; box-shadow: 0 4px 12px rgba(15, 23, 42, 0.06);
}
.pay-qr-box img { width: 100%; display: block; }
.pay-qr-loading { padding: 96px 0; color: #9ca3af; font-size: 13px; }
.pay-qr-amount { margin-top: 14px; font-size: 14px; }
.pay-qr-hint { margin-top: 12px; font-size: 13px; color: #6b7280; display: flex; align-items: center; justify-content: center; gap: 8px; }
.pay-change {
  margin-top: 14px; border: none; background: none; color: var(--zc-primary); font-size: 13px; cursor: pointer;
}
.pay-change:hover { text-decoration: underline; }

/* 点动画（检测中） */
.dot-loader { display: inline-flex; gap: 4px; }
.dot-loader span {
  width: 6px; height: 6px; border-radius: 999px; background: var(--zc-primary);
  animation: bounce 1.2s infinite ease-in-out;
}
.dot-loader span:nth-child(2) { animation-delay: 0.15s; }
.dot-loader span:nth-child(3) { animation-delay: 0.3s; }
@keyframes bounce { 0%, 80%, 100% { transform: scale(0.6); opacity: 0.4; } 40% { transform: scale(1); opacity: 1; } }

/* ── 侧栏摘要 ── */
.pay-side {
  background: #fff; border: 1px solid #e5e7eb; border-radius: 14px; padding: 16px;
  display: flex; flex-direction: column; gap: 12px; align-self: start;
}
.pay-side-row { display: flex; justify-content: space-between; align-items: center; gap: 8px; font-size: 13px; }
.pay-side-row.total {
  border-top: 1px solid #f3f4f6; padding-top: 12px; font-weight: 700; font-size: 14px;
  justify-content: space-between;
}

/* ── 选择态 ── */
.pay-select { display: flex; flex-direction: column; gap: 16px; }
.pay-summary { background: linear-gradient(135deg, var(--zc-primary-soft), #fff); border: 1px solid var(--zc-primary-tint); border-radius: 14px; padding: 20px; }
.pay-summary-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.pay-summary-head .pay-countdown { margin-left: auto; }
.pay-summary-amount { display: flex; align-items: baseline; gap: 10px; margin-top: 10px; font-size: 14px; color: #374151; }
.pay-summary-meta { display: flex; gap: 14px; margin-top: 8px; flex-wrap: wrap; }

.pay-channels { background: #fff; border: 1px solid #e5e7eb; border-radius: 14px; padding: 18px; }
.pay-channels-title { font-size: 15px; font-weight: 700; color: #111827; margin-bottom: 14px; }

.pay-preview, .pay-notice {
  padding: 14px 16px; border-radius: 12px; background: var(--zc-primary-soft);
  color: #334155; font-size: 14px; line-height: 1.6; overflow-wrap: anywhere;
}
.pay-preview p { margin: 4px 0 0; font-size: 13px; }
.pay-preview .pay-help-text { white-space: pre-wrap; margin-top: 10px; }
.pay-preview a { display: inline-block; margin-top: 8px; color: var(--zc-primary); text-decoration: underline; }
.pay-submit {
  width: 100%; padding: 14px 0; border: none; cursor: pointer;
  border-radius: 12px; font-size: 16px; font-weight: 700; color: #fff;
  background: linear-gradient(90deg, var(--zc-primary), var(--zc-primary-hover));
  box-shadow: 0 6px 18px color-mix(in srgb, var(--zc-primary) 30%, transparent); transition: all 0.15s;
}
.pay-submit:hover:not(:disabled) { transform: translateY(-1px); box-shadow: 0 8px 24px color-mix(in srgb, var(--zc-primary) 40%, transparent); }
.pay-submit:disabled { opacity: 0.5; cursor: not-allowed; }
.pay-assure { text-align: center; font-size: 12px; color: #9ca3af; }
</style>
