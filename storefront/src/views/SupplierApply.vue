<template>
  <div class="supplier-page">
    <!-- 说明 -->
    <div class="card" style="margin-bottom: 16px;">
      <div style="display: flex; justify-content: space-between; flex-wrap: wrap; gap: 8px; align-items: center;">
        <div>{{ $t('对接申请（供货）') }}</div>
        <span class="tag">{{ $t('审核通过后下发 app_id / app_key') }}</span>
      </div>
      <div class="muted" style="margin-top: 6px; line-height: 1.7;"> {{ $t('申请通过后，你的第三方站点（acg-faka / dujiao-next / 另一套 ZCard）可把本站作为上游供货方， 填本站地址 + 下方凭据即可对接，无需改动对方代码。协议在申请时选定，一个账户对应一种面板。 下游下单从账户「供货余额」扣款，余额不足请先充值。') }} </div>
    </div>

    <!-- 申请表单 -->
    <div class="card apply-card">
      <div class="apply-title">{{ $t('提交新申请') }}</div>
      <div class="muted" style="margin: -6px 0 16px;">{{ $t('选择对接协议并填写站点信息，审核通过后即可获得凭据') }}</div>
      <div class="field-label">{{ $t('对接协议') }}</div>
      <div class="protocol-grid">
        <label
          v-for="p in protocols"
          :key="p.value"
          class="protocol-option"
          :class="{ active: form.protocol === p.value }"
        >
          <input v-model="form.protocol" type="radio" :value="p.value" class="protocol-radio" />
          <span class="protocol-dot" aria-hidden="true"></span>
          <span class="protocol-head">
            <b>{{ p.label }}</b>
          </span>
          <span class="muted protocol-desc">{{ p.desc }}</span>
        </label>
      </div>
      <div class="apply-form-grid">
        <div class="field">
          <label>{{ $t('站点 / 店铺名') }} <i class="req">*</i></label>
          <input v-model="form.display_name" class="input" :placeholder="$t('如：星空卡商城')" maxlength="100" />
        </div>
        <div class="field">
          <label>{{ $t('联系方式') }}</label>
          <input v-model="form.contact" class="input" :placeholder="$t('QQ / 邮箱 / 手机')" maxlength="255" />
        </div>
      </div>
      <div class="field">
        <label>{{ $t('交付回调地址（选填）') }}</label>
        <input v-model="form.notify_url" class="input" :placeholder="$t('直接填域名即可，支持 http/https')" maxlength="500" />
        <div class="muted field-hint">{{ $t('示例：shop.example.com/callback 或 http(s)://shop.example.com/callback（不填则无回调）') }}</div>
      </div>
      <div class="field">
        <label>{{ $t('申请理由（选填）') }}</label>
        <textarea v-model="form.apply_reason" class="input" style="min-height: 80px;" :placeholder="$t('审核时参考，可简述站点规模与主营类目')" maxlength="500"></textarea>
      </div>
      <div class="apply-footer">
        <button class="btn apply-submit" :disabled="submitting" @click="submit">{{ submitting ? $t('提交中…') : $t('提交申请') }}</button>
        <span v-if="formError" class="error">{{ uiText(formError) }}</span>
      </div>
    </div>

    <!-- 我的对接账户 -->
    <div class="card">
      <div style="font-weight: 600; margin-bottom: 12px;">{{ $t('我的对接账户（{0}）', [accounts.length]) }}</div>
      <div v-if="loading" class="muted">{{ $t('加载中…') }}</div>
      <div v-else-if="!accounts.length" class="muted">{{ $t('暂无申请，提交上方表单即可开始对接') }}</div>
      <div v-else class="account-list" style="display: flex; flex-direction: column; gap: 10px;">
        <div v-for="a in accounts" :key="a.id" class="account-item" style="border: 1px solid #e5e6e8; border-radius: 10px; padding: 12px;">
          <div class="account-head">
            <div class="account-title">
              <b>{{ a.display_name }}</b>
              <span class="tag" style="margin-left: 8px;">{{ protocolLabel(a.protocol) }}</span>
              <span class="tag" :style="statusStyle(a.status)">{{ statusLabel(a.status) }}</span>
            </div>
            <div class="account-actions">
              <span v-if="a.status === 'approved'" class="account-balance">
                {{ $t('独立余额') }}
                <b style="color: var(--zc-primary); font-size: 16px;">{{ supplierBalance(a) }}</b>
              </span>
              <button v-if="a.status === 'approved'" class="btn" style="padding: 6px 14px; font-size: 13px;" @click="openRecharge(a)">{{ $t('充值') }}</button>
              <button v-if="a.status === 'applying'" class="btn secondary" @click="cancel(a)">{{ $t('撤销申请') }}</button>
              <button v-if="a.status === 'approved'" class="btn secondary" @click="showCredentials(a)">{{ credOpenId === a.id ? $t('收起凭据') : $t('查看凭据') }}</button>
              <button v-if="a.status === 'approved'" class="btn secondary" @click="regenerate(a)">{{ $t('重置密钥') }}</button>
            </div>
          </div>
          <div v-if="a.apply_reason" class="muted" style="margin-top: 6px;">{{ $t('申请理由：') }}{{ a.apply_reason }}</div>
          <div v-if="a.review_note" class="muted" style="margin-top: 4px; color: #b45309;">{{ $t('审核意见：') }}{{ a.review_note }}</div>
          <div class="muted" style="margin-top: 4px;">{{ $t('申请时间：') }}{{ fmt(a.created_at) }}<template v-if="a.reviewed_at"> {{ $t('· 审核时间：') }}{{ fmt(a.reviewed_at) }}</template></div>

          <!-- 凭据 + 对接指引 -->
          <div v-if="a.status === 'approved' && credOpenId === a.id" class="account-credentials" style="margin-top: 12px; background: #f9fafb; border-radius: 8px; padding: 12px;">
            <div v-if="credLoading" class="muted">{{ $t('加载凭据…') }}</div>
            <template v-else-if="credentials">
              <div style="font-weight: 600; margin-bottom: 8px;">{{ $t('凭据（请妥善保存）') }}</div>
              <div class="cred-row">
                <span class="muted" style="width: 72px;">app_id</span>
                <code style="flex: 1; background: #fff; border: 1px solid #e5e6e8; border-radius: 6px; padding: 6px 10px; font-size: 13px;">{{ credentials.api_key }}</code>
                <button class="btn secondary" @click="copy(credentials.api_key)">{{ copied === 'key' ? '✓' : $t('复制') }}</button>
              </div>
              <div class="cred-row">
                <span class="muted" style="width: 72px;">app_key</span>
                <code style="flex: 1; background: #fff; border: 1px solid #e5e6e8; border-radius: 6px; padding: 6px 10px; font-size: 13px;">{{ credentials.api_secret }}</code>
                <button class="btn secondary" @click="copy(credentials.api_secret)">{{ copied === 'secret' ? '✓' : $t('复制') }}</button>
              </div>
              <div v-if="regeneratedSecret" style="margin-bottom: 8px; padding: 8px 10px; background: #fef3c7; border-radius: 6px; font-size: 13px;"> {{ $t('新密钥（旧密钥已失效）：') }}<code>{{ regeneratedSecret }}</code>
              </div>
            </template>

            <!-- IP 白名单（审核通过后可配置；空 = 所有 IP 放行） -->
            <div style="margin-top: 14px; padding-top: 12px; border-top: 1px dashed #e5e6e8;">
              <div style="display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 6px;">
                <b style="font-size: 13px;">{{ $t('🔒 IP 白名单') }}</b>
                <span class="muted" style="font-size: 12px;">{{ (a.ip_whitelist?.length || 0) ? $t('已限制 {0} 条', [a.ip_whitelist!.length]) : $t('未限制（所有 IP 可调用）') }}</span>
              </div>
              <div class="muted" style="margin: 6px 0 8px; line-height: 1.7; font-size: 12px;"> {{ $t('出于安全考虑，可限制只有指定 IP 的服务器才能调用本账户的对接接口。') }} <b>{{ $t('不填写 = 默认所有 IP 都可以请求') }}</b>{{ $t('；填写后仅白名单内 IP 可用（支持精确 IP 如 1.2.3.4，或网段如 10.0.0.0/24，最多 20 条）。服务器出口 IP 变更后请及时更新，否则接口将被拒绝。') }} </div>
              <div v-if="(a.ip_whitelist || []).length" style="display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 8px;">
                <span v-for="ip in a.ip_whitelist" :key="ip" class="ip-chip">
                  <code>{{ ip }}</code>
                  <button class="ip-chip-x" :title="$t('移除')" @click="removeWhitelistIP(a, ip)">✕</button>
                </span>
              </div>
              <div style="display: flex; gap: 8px; flex-wrap: wrap;">
                <input
                  v-model="whitelistInput"
                  class="input"
                  style="flex: 1; min-width: 0; width: 100%;"
                  :placeholder="$t('添加 IP 或网段，如 1.2.3.4 / 10.0.0.0/24')"
                  @keyup.enter="addWhitelistIP(a)"
                />
                <button class="btn secondary" :disabled="whitelistSaving" @click="addWhitelistIP(a)">{{ $t('添加') }}</button>
              </div>
              <div v-if="whitelistError" style="color: #dc2626; font-size: 12px; margin-top: 6px;">{{ uiText(whitelistError) }}</div>
            </div>
            <div class="muted" style="margin-top: 10px; line-height: 1.8;">
              <b style="color: #1f2329;">{{ $t('对接方式') }}</b><br />
              <template v-if="a.protocol === 'acg_faka'"> {{ $t('① 对方 acg-faka 后台 →「店铺共享 / 共享店铺」→ 新增店铺') }}<br /> {{ $t('② 类型选「异次元(原生)」，地址填本站地址（') }}<code>{{ origin }}</code>）<br /> {{ $t('③ 商户ID 填上面的 app_id，密钥填 app_key，保存前会自动连通测试') }} </template>
              <template v-else-if="a.protocol === 'dujiao_next'"> {{ $t('① 对方 dujiao-next 后台 →「站点连接」→ 新增连接') }}<br /> {{ $t('② 协议选 dujiao-next，地址填本站地址（') }}<code>{{ origin }}</code>/api/v1/upstream）<br /> {{ $t('③ API Key 填上面的 app_id，API Secret 填 app_key') }} </template>
              <template v-else-if="a.protocol === 'mcy_shop'"> {{ $t('① 萌次元后台安装并启用「异次元V3」货源插件') }}<br /> {{ $t('② 新增货源配置，网站地址填本站根地址') }} <code>{{ origin }}</code><br /> {{ $t('③ 商户ID 填上面的 app_id，密钥填 app_key，然后拉取商品') }} </template>
              <template v-else> {{ $t('① 对方 ZCard 后台 →「货源渠道」→ 新增连接（协议选 zcard）') }}<br /> {{ $t('② 地址填本站地址（') }}<code>{{ origin }}</code>{{ $t('/api/supply），app_id 填上面的 api_key、密钥填 api_secret') }} </template>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- 充值弹窗（大厂收银风格：余额卡 + 档位网格 + 支付方式 + 主按钮） -->
    <div v-if="rechargeOpen" class="recharge-mask" @click.self="closeRecharge">
      <div class="recharge-modal">
        <div class="recharge-head">
          <div style="font-weight: 700; font-size: 16px;">{{ $t('供货余额充值') }}</div>
          <button class="recharge-close" @click="closeRecharge">✕</button>
        </div>

        <!-- 余额卡 -->
        <div class="balance-hero">
          <div class="muted" style="color: rgba(255,255,255,0.75);">{{ $t('独立余额') }}</div>
          <div style="font-size: 28px; font-weight: 800; letter-spacing: 0.5px;">{{ supplierBalance(rechargeTarget) }}</div>
          <div style="font-size: 12px; opacity: 0.8; margin-top: 4px;">{{ rechargeTarget?.display_name }} · {{ protocolLabel(rechargeTarget?.protocol || '') }}</div>
        </div>
        <p class="muted" style="margin: 8px 18px 0;">{{ $t('充值仅计入此对接账户，其他对接账户不能使用。') }}</p>

        <div class="recharge-body">
          <!-- 成功反馈 -->
          <div v-if="rechargeDone" class="recharge-done">
            <div style="font-size: 42px;">✅</div>
            <div style="font-weight: 700; margin-top: 8px;">{{ $t('充值成功') }}</div>
            <div class="muted" style="margin-top: 4px;">{{ $t('已到账') }} {{ formatBaseMoney(rechargeDoneAmount) }}{{ $t('，支付完成后余额自动更新') }}</div>
            <button class="btn" style="margin-top: 16px; width: 100%;" @click="closeRecharge">{{ $t('完成') }}</button>
          </div>

          <div v-else-if="rechargeNotice" role="status">{{ rechargeNotice }}</div>
          <template v-else>
            <!-- 金额档位 -->
            <div v-if="!rechargeRedirect && !rechargeQrcode" class="recharge-section">
              <div class="recharge-label">{{ $t('充值金额') }}</div>
              <div class="tier-grid">
                <button
                  v-for="t in presetTiers"
                  :key="t"
                  class="tier-card"
                  :class="{ active: rechargeYuan === t }"
                  @click="rechargeYuan = t; focusCustom = false"
                >
                  <div>{{ formatBaseMoney(t * 100) }}</div>
                  <div v-if="supplierGiftOf(t)" style="font-size: 11px; margin-top: 2px; color: #16a34a;">{{ $t('送') }} {{ formatBaseMoney(supplierGiftOf(t)) }}</div>
                </button>
                <button class="tier-card custom" :class="{ active: !presetTiers.includes(rechargeYuan as number) && rechargeYuan !== null }" @click="focusCustom = true"> {{ $t('自定义') }} </button>
              </div>
              <div v-if="focusCustom" class="custom-input">
                <input class="input" v-model.number="rechargeYuan" type="number" min="1" step="0.01" :placeholder="$t('输入金额（{0}）', [getBaseCurrency().code])" autofocus />
              </div>
              <div class="muted" style="margin-top: 6px;">{{ $t('限额') }} {{ formatBaseMoney(rechargeMeta?.min_amount || 1000) }} ~ {{ formatBaseMoney(rechargeMeta?.max_amount || 500000) }}</div>
              <div v-if="supplierGiftOf(rechargeYuan) > 0" style="margin-top: 6px; font-size: 13px; color: #16a34a; font-weight: 600;"> {{ $t('本单到账') }} {{ formatBaseMoney(Math.round((rechargeYuan || 0) * 100) + supplierGiftOf(rechargeYuan)) }}{{ $t('（本金 + 赠送）') }} </div>
            </div>

            <!-- 支付方式 -->
            <div v-if="!rechargeRedirect && !rechargeQrcode" class="recharge-section">
              <div class="recharge-label">{{ $t('支付方式') }}</div>
              <PayChannelGrid :options="supplierPayOptions" :channel="rechargeChannel" :method="rechargeMethod" @select="(channel, method) => { rechargeChannel = channel; rechargeMethod = method; }"><template #empty>{{ $t('暂无可用的供货充值方式，请联系管理员') }}</template></PayChannelGrid>
            </div>

            <div v-if="rechargeError" style="color: #dc2626; font-size: 13px; margin: 8px 0;">{{ uiText(rechargeError) }}</div>

            <PaymentBreakdown :quote="(rechargeRedirect || rechargeQrcode) ? paidQuote : quote" :loading="!rechargeRedirect && !rechargeQrcode && quoteLoading" :error="quoteError" recharge @retry="refreshQuote" />
            <!-- 支付跳转 -->
            <div v-if="rechargeRedirect" style="margin-top: 12px;">
              <p v-if="rechargeChannels.find(c => c.code === rechargeChannel)?.driver === 'mpay'" class="muted">{{ $t('请按 MPAY 收银台显示的准确金额和备注付款，已付款请勿重复支付。') }}</p>
              <button class="btn" style="width:100%" @click="openRechargeCheckout">{{ $t('去支付（跳转收银台）') }}</button>
              <div class="muted" style="text-align: center; margin-top: 6px;">{{ $t('支付完成后余额自动到账') }}</div>
            </div>
            <div v-else-if="rechargeQrcode" style="margin-top: 12px; text-align: center;">
              <img :src="rechargeQrcode" :alt="$t('支付二维码')" style="width: 180px; border-radius: 10px;" />
              <div class="muted" style="margin-top: 6px;">{{ $t('请使用对应 App 扫码支付，完成后余额自动到账') }}</div>
            </div>

            <!-- 主按钮 -->
            <button
              v-if="!rechargeRedirect && !rechargeQrcode"
              class="recharge-submit"
              :disabled="recharging || !rechargeYuan || rechargeYuan <= 0 || !rechargeChannel || !quote || quoteLoading"
              @click="doRecharge"
            >
              {{ recharging ? $t('创建支付单…') : quote ? $t('立即支付 {0}', [formatPaymentAmount(quote)]) : $t('等待计算金额') }}
            </button>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { uiText, t as $t, localeTag } from '@/i18n';

import QRCode from 'qrcode';
import { submitPaymentForm } from "@/utils/payment-form";
import PayChannelGrid from '@/components/PayChannelGrid.vue';
import PaymentBreakdown from '@/components/PaymentBreakdown.vue';
import { usePaymentQuote } from '@/composables/payment-quote';
import type { PaymentQuote } from '@/api';
import { flattenPayOptions } from '@/composables/pay-options';
import { computed, onMounted, onUnmounted, ref } from 'vue';
import {
  listMySupplierAccounts, submitSupplierApplication, getSupplierCredentials,
  regenerateSupplierSecret, cancelSupplierApplication, createSupplierRecharge, getSupplierRecharge,
  setSupplierIPWhitelist, fetchPaymentChannels, type ChannelItem,
  type SupplierAccount, type SupplierCredentials,
} from '@/api';
import { api, getBaseCurrency, formatBaseMoney, formatPaymentAmount } from '@/api/client';

function supplierBalance(account: SupplierAccount | null): string {
  return formatBaseMoney(account?.balance_cache ?? 0);
}

const protocols = [
  { value: 'zcard', label: 'ZCard', get desc() { return $t("另一套 ZCard 系统对接（X-Supply 四头签名）"); } },
  { value: 'dujiao_next', label: 'dujiao-next', get desc() { return $t("对方 dujiao-next 站对接（Dujiao-Next 三头签名）"); } },
  { value: 'acg_faka', label: 'acg-faka', get desc() { return $t("对方 acg-faka 站对接（共享店铺原生协议）"); } },
  { value: 'mcy_shop', label: 'mcy-shop', get desc() { return $t("萌次元站对接（异次元V3货源插件 / OpenApi）"); } },
];

const accounts = ref<SupplierAccount[]>([]);
const loading = ref(false);
const submitting = ref(false);
const formError = ref('');
const form = ref({ protocol: 'zcard', display_name: '', contact: '', apply_reason: '', notify_url: '' });

const credOpenId = ref<number>(0);
const credLoading = ref(false);
const credentials = ref<SupplierCredentials | null>(null);
const regeneratedSecret = ref('');
const copied = ref('');

// ── IP 白名单管理（审核通过后的账户；空 = 所有 IP 放行）──
const whitelistInput = ref('');
const whitelistSaving = ref(false);
const whitelistError = ref('');

function validIPOrCIDR(v: string): boolean {
  const s = v.trim();
  if (!s) return false;
  if (s.includes('/')) {
    const [ip, mask] = s.split('/');
    const m = Number(mask);
    if (!ip || !Number.isInteger(m) || m < 0 || m > (ip.includes(':') ? 128 : 32)) return false;
    return validIPOrCIDR(ip);
  }
  return /^(\d{1,3}\.){3}\d{1,3}$/.test(s) || s.includes(':'); // IPv4 点分或 IPv6（含冒号粗校验，后端精确校验）
}

async function saveWhitelist(a: SupplierAccount, ips: string[]) {
  whitelistSaving.value = true;
  whitelistError.value = '';
  try {
    const { data, error } = await setSupplierIPWhitelist(a.id, ips);
    if (error) {
      whitelistError.value = error;
      return;
    }
    // 本地同步（列表态 + 展开态）
    a.ip_whitelist = data?.ip_whitelist || ips;
    const row = accounts.value.find((x) => x.id === a.id);
    if (row) row.ip_whitelist = a.ip_whitelist;
    whitelistInput.value = '';
  } finally {
    whitelistSaving.value = false;
  }
}

async function addWhitelistIP(a: SupplierAccount) {
  const ip = whitelistInput.value.trim();
  if (!ip) return;
  if (!validIPOrCIDR(ip)) {
    whitelistError.value = $t("格式不正确：请填精确 IP（1.2.3.4）或网段（10.0.0.0/24）");
    return;
  }
  const next = [...(a.ip_whitelist || [])];
  if (next.includes(ip)) {
    whitelistError.value = $t("该 IP 已在白名单中");
    return;
  }
  if (next.length >= 20) {
    whitelistError.value = $t("白名单最多 20 条");
    return;
  }
  await saveWhitelist(a, [...next, ip]);
}

async function removeWhitelistIP(a: SupplierAccount, ip: string) {
  if (!confirm($t("确认从白名单移除 {0}？", [ip]))) return;
  await saveWhitelist(a, (a.ip_whitelist || []).filter((x) => x !== ip));
}

const origin = typeof location !== 'undefined' ? location.origin : '';

// ── 充值（收银弹窗）──
const rechargeOpen = ref(false);
const rechargeTarget = ref<SupplierAccount | null>(null);
const rechargeYuan = ref<number | null>(null);
const presetTiers = ref<number[]>([100, 200, 500, 1000, 2000]);
const supplierGiftTiers = ref<{ amount: number; gift_balance: number }[]>([]);
const focusCustom = ref(false);
const rechargeChannels = ref<ChannelItem[]>([]);
const rechargeChannel = ref('');
const rechargeMethod = ref('');
const paidQuote = ref<PaymentQuote | null>(null);
const { quote, quoteLoading, quoteError, refreshQuote } = usePaymentQuote(() =>
  rechargeChannel.value && rechargeYuan.value && rechargeYuan.value > 0 ? {
    channel: rechargeChannel.value, method: rechargeMethod.value, scene: 'supply_recharge', amount_cents: Math.round(rechargeYuan.value * 100),
  } : null,
);
const supplierPayOptions = computed(() => flattenPayOptions(rechargeChannels.value.filter(c => c.driver !== 'wallet')));
const recharging = ref(false);
const rechargeError = ref('');
const rechargeRedirect = ref('');
const rechargeParams = ref<Record<string, string> | null>(null);
function openRechargeCheckout() {
  try {
    if (rechargeParams.value) submitPaymentForm(rechargeRedirect.value, rechargeParams.value);
    else window.open(rechargeRedirect.value, '_blank', 'noopener');
  } catch {
    rechargeError.value = $t("支付参数异常，请重新选择支付方式");
  }
}
const rechargeQrcode = ref('');
const rechargeMeta = ref<{ min_amount: number; max_amount: number } | null>(null);
const rechargeNotice = ref('');
const rechargeDone = ref(false);
const rechargeDoneAmount = ref(0);

async function openRecharge(a: SupplierAccount) {
  stopRechargePolling();
  const epoch = rechargeEpoch;
  recharging.value = false;
  supplierGiftTiers.value = [];
  presetTiers.value = [100, 200, 500, 1000, 2000];
  rechargeTarget.value = a;
  rechargeYuan.value = presetTiers.value[1] ?? 100; // 默认第二档
  focusCustom.value = false;
  rechargeError.value = '';
  rechargeRedirect.value = '';
  rechargeParams.value = null;
  rechargeQrcode.value = '';
  rechargeNotice.value = '';
  rechargeDone.value = false;
  rechargeOpen.value = true;
  // 支付渠道 + 供货充值限额（独立配置组 supplier_recharge，与钱包充值隔离）
  const [ch, cfg] = await Promise.all([fetchPaymentChannels('supply_recharge'), api.get<{ entries: { key: string; value_json: string }[] }>('/config')]);
  if (epoch !== rechargeEpoch) return;
  rechargeChannels.value = ch.data?.channels || [];
  rechargeChannel.value = supplierPayOptions.value[0]?.channel || '';
  rechargeMethod.value = supplierPayOptions.value[0]?.method || '';
  const find = (k: string) => cfg.data?.entries?.find((e) => e.key === k)?.value_json;
  const min = find('supplier_recharge.min_amount');
  const max = find('supplier_recharge.max_amount');
  if (min && max) {
    rechargeMeta.value = { min_amount: Number(JSON.parse(min)), max_amount: Number(JSON.parse(max)) };
  }
  const gt = find('supplier_recharge.gift_tiers');
  if (gt) {
    try {
      const arr = JSON.parse(gt);
      if (Array.isArray(arr) && arr.length) {
        supplierGiftTiers.value = arr
          .filter((t: any) => Number(t?.amount) > 0)
          .map((t: any) => ({ amount: Number(t.amount), gift_balance: Number(t.gift_balance) || 0 }))
          .sort((a: { amount: number }, b: { amount: number }) => a.amount - b.amount);
        // 配置了赠送档位：预设档位对齐配置（买家按档位充值享赠送）
        presetTiers.value = supplierGiftTiers.value.map((t) => t.amount / 100);
        rechargeYuan.value = presetTiers.value[1] ?? presetTiers.value[0];
      }
    } catch { /* 非法配置忽略 */ }
  }
}

// 当前金额命中的赠送（精确匹配档位；自定义金额未命中 = 无赠送）
function supplierGiftOf(yuan: number | null): number {
  if (yuan === null || !supplierGiftTiers.value.length) return 0;
  const cents = Math.round(yuan * 100);
  return supplierGiftTiers.value.find((t) => t.amount === cents)?.gift_balance || 0;
}

function closeRecharge() {
  stopRechargePolling();
  rechargeOpen.value = false;
  rechargeTarget.value = null;
}

async function doRecharge() {
  if (recharging.value || !quote.value || quoteLoading.value) return;
  if (!rechargeTarget.value) return;
  if (!rechargeYuan.value || rechargeYuan.value <= 0) {
    rechargeError.value = $t("请输入充值金额");
    return;
  }
  if (!rechargeChannel.value) {
    rechargeError.value = $t("请选择支付方式");
    return;
  }
  stopRechargePolling();
  const epoch = rechargeEpoch;
  const accountID = rechargeTarget.value.id;
  recharging.value = true;
  rechargeError.value = '';
  rechargeRedirect.value = '';
  rechargeParams.value = null;
  rechargeQrcode.value = '';
  const { data, error } = await createSupplierRecharge(accountID, {
    amount_cents: Math.round(rechargeYuan.value * 100),
    channel: rechargeChannel.value,
    method: rechargeMethod.value || undefined,
    quote_key: quote.value.quote_key,
  });
  if (epoch !== rechargeEpoch) return;
  recharging.value = false;
  if (error || !data) {
    rechargeError.value = error || $t("创建失败");
    await refreshQuote();
    return;
  }
  paidQuote.value = data.quote || quote.value;
  // 支付载荷三形态（与充值/支付页同构）
  if (data.type === 'redirect') {
    let url = data.payload;
    try { url = JSON.parse(data.payload).url || url; } catch { /* 原文即 URL */ }
    rechargeRedirect.value = url;
  } else if (data.type === 'qrcode') {
    let content = data.payload;
    try { content = JSON.parse(data.payload).code_url || content; } catch { /* 原文即二维码内容 */ }
    try {
      const image = content.startsWith('https://') || content.startsWith('http://') || content.startsWith('data:image')
        ? content
        : await QRCode.toDataURL(content, { width: 220, margin: 1, errorCorrectionLevel: 'M' });
      if (epoch !== rechargeEpoch) return;
      rechargeQrcode.value = image;
    } catch { if (epoch === rechargeEpoch) rechargeError.value = $t("无法生成支付二维码，请重新发起支付"); }
  } else if (data.type === 'params') {
    try {
      const p = JSON.parse(data.payload);
      rechargeRedirect.value = p.url || '';
      rechargeParams.value = p.params || {};
      rechargeError.value = p.url ? '' : $t("支付参数异常");
    } catch {
      rechargeError.value = $t("支付参数异常");
    }
  }
  if (epoch !== rechargeEpoch) return;
  pollRecharge(accountID, data.recharge_id, epoch);
}

let rechargeTimer: ReturnType<typeof setTimeout> | null = null;
let rechargeEpoch = 0;
function stopRechargePolling() {
  rechargeEpoch++;
  if (rechargeTimer) clearTimeout(rechargeTimer);
  rechargeTimer = null;
}
onUnmounted(stopRechargePolling);

function pollRecharge(id: number, rechargeID: number, epoch: number) {
  const deadline = Date.now() + 5 * 60 * 1000;
  async function check() {
    if (epoch !== rechargeEpoch || Date.now() > deadline) return;
    const { data } = await getSupplierRecharge(id, rechargeID);
    if (epoch !== rechargeEpoch) return;
    if (data && String(data.recharge_id) === String(rechargeID) && data.status !== 'pending') {
      if (data.status === 'success' && data.credited_cents > 0) {
        rechargeDone.value = true;
        rechargeDoneAmount.value = data.credited_cents;
      } else {
        rechargeNotice.value = data.status === 'held' || data.status === 'success'
          ? $t('付款已收到，款项等待核对，请勿重复付款。')
          : $t('本次充值未完成，请重新发起支付');
      }
      await load();
      if (epoch !== rechargeEpoch) return;
      const current = accounts.value.find(a => a.id === id);
      if (current) rechargeTarget.value = current;
      return;
    }
    if (Date.now() < deadline) rechargeTimer = setTimeout(check, 3000);
  }
  rechargeTimer = setTimeout(check, 3000);
}

function protocolLabel(p: string) {
  return ({ zcard: 'ZCard', dujiao_next: 'dujiao-next', acg_faka: 'acg-faka', mcy_shop: 'mcy-shop' } as any)[p] || p;
}
function statusLabel(s: string) {
  return ({ get applying() { return $t("待审核"); }, get approved() { return $t("已通过"); }, get rejected() { return $t("已驳回"); }, get disabled() { return $t("已禁用"); } } as any)[s] || s;
}
function statusStyle(s: string) {
  return ({
    applying: 'background: #fef3c7; color: #b45309;',
    approved: 'background: #dcfce7; color: #15803d;',
    rejected: 'background: #fee2e2; color: #b91c1c;',
    disabled: 'background: #e5e7eb; color: #4b5563;',
  } as any)[s] || '';
}
function fmt(ts: number) {
  return ts ? new Date(ts * 1000).toLocaleString(localeTag.value) : '-';
}
async function copy(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    copied.value = text.length > 30 ? 'secret' : 'key';
    setTimeout(() => (copied.value = ''), 1500);
  } catch { /* 剪贴板不可用时忽略 */ }
}

async function load() {
  loading.value = true;
  try {
    const { data } = await listMySupplierAccounts();
    accounts.value = data?.accounts || [];
  } finally {
    loading.value = false;
  }
}

async function submit() {
  formError.value = '';
  if (!form.value.display_name.trim()) {
    formError.value = $t("请填写站点/店铺名");
    return;
  }
  // 回调地址归一：裸域名自动补 https://；http/https 均支持
  let notifyURL = form.value.notify_url.trim();
  if (notifyURL && !notifyURL.includes('://')) notifyURL = `https://${notifyURL}`;
  if (notifyURL && !/^https?:\/\//.test(notifyURL)) {
    formError.value = $t("回调地址仅支持 http/https（或直接填域名）");
    return;
  }
  submitting.value = true;
  try {
    const { error } = await submitSupplierApplication({
      protocol: form.value.protocol,
      display_name: form.value.display_name.trim(),
      contact: form.value.contact.trim(),
      apply_reason: form.value.apply_reason.trim(),
      notify_url: notifyURL,
    });
    if (error) {
      formError.value = error;
      return;
    }
    form.value.display_name = '';
    form.value.contact = '';
    form.value.apply_reason = '';
    form.value.notify_url = '';
    await load();
  } finally {
    submitting.value = false;
  }
}

async function showCredentials(a: SupplierAccount) {
  if (credOpenId.value === a.id) {
    credOpenId.value = 0;
    credentials.value = null;
    return;
  }
  credOpenId.value = a.id;
  regeneratedSecret.value = '';
  credLoading.value = true;
  try {
    const { data, error } = await getSupplierCredentials(a.id);
    if (error) {
      alert(error);
      credOpenId.value = 0;
      return;
    }
    credentials.value = data;
  } finally {
    credLoading.value = false;
  }
}

async function regenerate(a: SupplierAccount) {
  if (!confirm($t("确认重置「{0}」的密钥？重置后旧密钥立即失效。", [a.display_name]))) return;
  const { data, error } = await regenerateSupplierSecret(a.id);
  if (error) {
    alert(error);
    return;
  }
  credentials.value = { ...credentials.value!, api_secret: data!.api_secret };
  regeneratedSecret.value = data!.api_secret;
}

async function cancel(a: SupplierAccount) {
  if (!confirm($t("确认撤销「{0}」的申请？", [a.display_name]))) return;
  const { error } = await cancelSupplierApplication(a.id);
  if (error) {
    alert(error);
    return;
  }
  await load();
}

onMounted(load);
</script>

<style scoped>
.supplier-page, .account-item, .account-title { min-width: 0; overflow-wrap: anywhere; }
.account-head { display:flex; align-items:center; justify-content:space-between; flex-wrap:wrap; gap:12px; }
.account-title { display:flex; align-items:center; flex-wrap:wrap; gap:8px; }
.account-actions { display:flex; align-items:center; flex-wrap:wrap; gap:8px; }
.account-actions .btn { min-height:44px; display:inline-flex; align-items:center; justify-content:center; white-space:nowrap; }
.account-balance { font-size:14px; }
.cred-row { display:grid; grid-template-columns:72px minmax(0,1fr) auto; align-items:center; gap:8px; margin-bottom:10px; }
.cred-row code { min-width:0; white-space:pre-wrap; overflow-wrap:anywhere; }
.supplier-page :deep(.muted) { color:#64748b; }
@media(max-width:640px) {
 .account-head, .account-actions { width:100%; }
 .account-actions { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); }
 .account-balance { grid-column:1/-1; }
 .account-actions .btn { padding:8px; }
 .account-title b { flex-basis:100%; }
 .account-title .tag { margin-left:0 !important; }
 .cred-row { grid-template-columns:minmax(0,1fr) auto; }
 .cred-row > span { grid-column:1/-1; }
 .apply-form-grid, .protocol-grid { grid-template-columns:minmax(0,1fr) !important; }
}

/* ── 提交新申请表单（大厂表单规范：分区标签 + 卡片式单选 + 16px 节奏）── */
.apply-card { margin-bottom: 16px; }
.apply-title { font-size: 16px; font-weight: 700; color: #111827; margin-bottom: 12px; }
.field-label { font-size: 13px; font-weight: 600; color: #374151; margin-bottom: 8px; }
.req { color: #ef4444; font-style: normal; margin-left: 2px; }
.field { margin-bottom: 16px; }
.field:last-of-type { margin-bottom: 0; }
.field label { display: block; font-size: 13px; color: #6b7280; margin-bottom: 6px; }
.field-hint { margin-top: 6px; }
.apply-form-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 0 16px; }

/* 协议卡片：隐藏原生 radio，自定义圆点 + 选中蓝框 */
.protocol-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; margin-bottom: 20px; }
.protocol-option {
  position: relative;
  display: flex; flex-direction: column; gap: 4px;
  border: 1.5px solid #e5e6e8; border-radius: 10px;
  padding: 14px 16px; cursor: pointer;
  transition: border-color 0.15s, background 0.15s, box-shadow 0.15s;
  background: #fff;
}
.protocol-option:hover { border-color: var(--zc-primary-muted); }
.protocol-option.active {
  border-color: var(--zc-primary); background: var(--zc-primary-soft);
  box-shadow: 0 0 0 1px var(--zc-primary) inset;
}
.protocol-radio { position: absolute; opacity: 0; pointer-events: none; }
.protocol-dot {
  position: absolute; top: 16px; right: 14px;
  width: 16px; height: 16px; border-radius: 50%;
  border: 2px solid #d1d5db; background: #fff;
  transition: border-color 0.15s;
}
.protocol-dot::after {
  content: ''; position: absolute; inset: 2px;
  border-radius: 50%; background: var(--zc-primary);
  transform: scale(0); transition: transform 0.12s;
}
.protocol-option.active .protocol-dot { border-color: var(--zc-primary); }
.protocol-option.active .protocol-dot::after { transform: scale(1); }
.protocol-head { font-size: 14px; color: #1f2329; padding-right: 22px; }
.protocol-desc { line-height: 1.6; }

.apply-footer { display: flex; align-items: center; gap: 12px; margin-top: 4px; flex-wrap: wrap; }
.apply-submit { padding: 10px 32px; font-size: 15px; }

/* 充值收银弹窗（大厂交互：蒙层 + 圆角卡片 + 余额卡 + 档位网格 + 主按钮） */
.recharge-mask {
  position: fixed;
  inset: 0;
  background: rgba(15, 23, 42, 0.55);
  backdrop-filter: blur(2px);
  z-index: 1000;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
}
.recharge-modal {
  max-height: 100%;
  width: 100%;
  max-width: 420px;
  background: #fff;
  border-radius: 16px;
  box-shadow: 0 24px 64px rgba(15, 23, 42, 0.25);
  overflow: auto;
  animation: recharge-in 0.18s ease-out;
}
@keyframes recharge-in {
  from { opacity: 0; transform: translateY(12px) scale(0.98); }
  to { opacity: 1; transform: translateY(0) scale(1); }
}
.recharge-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 16px 18px 0;
}
.recharge-close {
  border: none;
  background: #f3f4f6;
  color: #6b7280;
  width: 28px;
  height: 28px;
  border-radius: 50%;
  cursor: pointer;
  font-size: 13px;
  line-height: 1;
}
.recharge-close:hover { background: #e5e7eb; }
.balance-hero {
  margin: 14px 18px 0;
  border-radius: 12px;
  background: linear-gradient(135deg, var(--zc-primary-strong), var(--zc-primary) 60%, var(--zc-primary-bright));
  color: #fff;
  padding: 16px 18px;
}
.recharge-body { padding: 14px 18px 18px; }
.recharge-section { margin-bottom: 14px; }
.recharge-label {
  font-size: 13px;
  font-weight: 600;
  color: #374151;
  margin-bottom: 8px;
}
.tier-grid {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
}
.tier-card {
  border: 1px solid #e5e6e8;
  background: #fff;
  border-radius: 10px;
  padding: 10px 4px;
  cursor: pointer;
  font-size: 15px;
  font-weight: 700;
  color: #1f2329;
  transition: all 0.12s;
}
.tier-card:hover { border-color: var(--zc-primary-muted); }
.tier-card.active {
  border-color: var(--zc-primary);
  background: var(--zc-primary-soft);
  color: var(--zc-primary);
  box-shadow: 0 0 0 1px var(--zc-primary) inset;
}
.tier-symbol { font-size: 12px; font-weight: 500; margin-right: 2px; }
.custom-input { margin-top: 8px; }
.recharge-submit {
  width: 100%;
  margin-top: 6px;
  padding: 13px;
  border: none;
  border-radius: 10px;
  background: var(--zc-primary);
  color: #fff;
  font-size: 15px;
  font-weight: 700;
  cursor: pointer;
  transition: background 0.15s;
}
.recharge-submit:hover:not(:disabled) { background: var(--zc-primary-hover); }
.recharge-submit:disabled { opacity: 0.5; cursor: not-allowed; }
.recharge-done { text-align: center; padding: 18px 0 6px; }

/* IP 白名单条目 chip */
.ip-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  background: var(--zc-primary-soft);
  border: 1px solid var(--zc-primary-border);
  border-radius: 6px;
  padding: 3px 4px 3px 10px;
  font-size: 13px;
}
.ip-chip code { font-size: 12.5px; color: var(--zc-primary-hover); }
.ip-chip-x {
  border: none;
  background: var(--zc-primary-tint);
  color: var(--zc-primary-hover);
  width: 18px;
  height: 18px;
  border-radius: 4px;
  cursor: pointer;
  font-size: 11px;
  line-height: 1;
}
.ip-chip-x:hover { background: var(--zc-primary-muted); }
</style>
