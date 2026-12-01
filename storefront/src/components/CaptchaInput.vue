<template>
  <TurnstileInput v-if="isTurnstile" ref="turnstileRef" :site-key="siteKey" @update:code="emit('update:code', $event)" @update:captcha-id="emit('update:captchaId', $event)" />
  <GeetestInput v-else-if="isGeetest" ref="geetestRef" :captcha-id="geetestID" @update:code="emit('update:code', $event)" @update:captcha-id="emit('update:captchaId', $event)" />
  <div v-else class="captcha-input">
    <input
      class="input captcha-code-input"
      :value="code"
      type="text"
      :inputmode="charset === 'digit' ? 'numeric' : 'text'"
      :placeholder="placeholder"
      :maxlength="length"
      :aria-label="$t('验证码')"
      autocapitalize="off"
      :spellcheck="false"
      @input="onInput"
    />
    <img
      v-if="image"
      :src="image"
      class="captcha-img"
      :alt="$t('验证码')"
      :title="$t('点击刷新')"
      @click="refresh"
    />
    <div v-else class="captcha-loading">{{ $t('加载中…') }}</div>
  </div>
</template>

<script setup lang="ts">
import { t as $t } from '@/i18n';

/**
 * 统一安全验证输入：按公开配置选择图形验证码、Turnstile 或极验 4。
 * 凭证沿用 captcha_id/captcha_code，父组件调 refresh() 后重新验证。
 */
import { computed, ref, onMounted, onUnmounted, watch, nextTick } from 'vue';
import { fetchCaptcha } from '@/api';
import { publicConfig } from '@/config';
import TurnstileInput from './TurnstileInput.vue';
import GeetestInput from './GeetestInput.vue';

function setting(key: string) {
  try { return JSON.parse(publicConfig.value?.entries.find(e => e.key === `security.${key}`)?.value_json || 'null'); }
  catch { return null; }
}
const provider = computed(() => setting('captcha_provider') || 'image');
const isTurnstile = computed(() => provider.value === 'turnstile');
const isGeetest = computed(() => provider.value === 'geetest');
const isHuman = computed(() => isTurnstile.value || isGeetest.value);
const siteKey = computed(() => { const value = setting('turnstile_site_key'); return typeof value === 'string' ? value : ''; });
const turnstileRef = ref<InstanceType<typeof TurnstileInput> | null>(null);
const geetestID = computed(() => { const value = setting('geetest_captcha_id'); return typeof value === 'string' ? value : ''; });
const geetestRef = ref<InstanceType<typeof GeetestInput> | null>(null);

const props = defineProps<{
  /** 初始是否自动加载（默认 true） */
  autoLoad?: boolean;
}>();
const emit = defineEmits<{
  (e: 'update:code', v: string): void;
  (e: 'update:captchaId', v: string): void;
}>();

const code = ref('');
const image = ref('');
const captchaId = ref('');
const length = ref(4);
const charset = ref<'digit' | 'letter' | 'mixed'>('digit');
const placeholder = computed(() => charset.value === 'letter'
  ? $t('{0} 位字母（不区分大小写）', [length.value])
  : charset.value === 'mixed'
    ? $t('{0} 位数字和字母（不区分大小写）', [length.value])
    : $t('{0} 位数字', [length.value]));
let loaded = false;
let fallbackTimer: ReturnType<typeof setTimeout> | null = null;

onMounted(() => {
  if (!isHuman.value && props.autoLoad !== false) refresh();
  // 兜底：500ms 后仍未加载（时序/瞬态网络）自动补拉一次
  fallbackTimer = setTimeout(() => { if (!isHuman.value && !loaded) refresh(); }, 500);
});
let requestVersion = 0;
onUnmounted(() => { requestVersion++; if (fallbackTimer) clearTimeout(fallbackTimer); });
watch(provider, async () => {
  requestVersion++;
  code.value = ''; emit('update:code', ''); emit('update:captchaId', '');
  await nextTick();
  if (!isHuman.value) void refresh();
});

async function refresh() {
  if (isTurnstile.value) { turnstileRef.value?.refresh(); return; }
  if (isGeetest.value) { geetestRef.value?.refresh(); return; }
  const current = ++requestVersion;
  code.value = ''; emit('update:code', ''); emit('update:captchaId', '');
  try {
    const { data } = await fetchCaptcha();
    if (current !== requestVersion || isHuman.value) return;
    if (data?.captcha_id) {
      loaded = true;
      captchaId.value = data.captcha_id;
      image.value = data.image_base64;
      length.value = Number.isInteger(data.length) && data.length! >= 4 && data.length! <= 8 ? data.length! : 4;
      charset.value = data.charset === 'letter' || data.charset === 'mixed' ? data.charset : 'digit';
      code.value = '';
      emit('update:captchaId', data.captcha_id);
      emit('update:code', '');
    }
  } catch { /* 拉取失败保留占位——用户点击可重试 */ }
}

function onInput(e: Event) {
  const invalid = charset.value === 'letter' ? /[^a-z]/gi : charset.value === 'mixed' ? /[^a-z0-9]/gi : /\D/g;
  const v = (e.target as HTMLInputElement).value.replace(invalid, '').slice(0, length.value);
  code.value = v;
  (e.target as HTMLInputElement).value = v;
  emit('update:code', v);
}

/** 暴露：验证失败后刷新 */
defineExpose({ refresh });
</script>

<style scoped>
.captcha-input { display: flex; gap: 8px; align-items: center; }
.captcha-code-input { flex: 1; min-width: 0; letter-spacing: 4px; font-size: 15px; }
.captcha-img {
  height: 40px; border-radius: 6px; cursor: pointer;
  border: 1px solid #e5e7eb; flex-shrink: 0;
}
.captcha-img:hover { border-color: var(--zc-primary); }
.captcha-loading {
  width: 100px; height: 40px; flex-shrink: 0;
  display: flex; align-items: center; justify-content: center;
  background: #f8fafc; border-radius: 6px; color: #9ca3af; font-size: 12px;
}
</style>
