<template>
  <div class="human-verification" :aria-label="$t('人机验证')" :aria-busy="loading">
    <div ref="container" class="turnstile-container"></div>
    <p v-if="loading" role="status">{{ $t('正在加载安全验证…') }}</p>
    <div v-if="error" class="verification-error" role="alert">
      <span>{{ uiText(error) }}</span>
      <button type="button" @click="refresh">{{ $t('重新验证') }}</button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount, watch } from 'vue';
import { locale, uiText, t as $t } from '@/i18n';
import { loadTurnstile, type TurnstileAPI } from '@/turnstile';

const props = defineProps<{ siteKey: string }>();
const emit = defineEmits<{ (e: 'update:code', code: string): void; (e: 'update:captchaId', id: string): void }>();
const container = ref<HTMLElement | null>(null);
const loading = ref(true);
const error = ref('');
let api: TurnstileAPI | undefined;
let widget: string | undefined;
let generation = 0;
let compact = false;
let resizeObserver: ResizeObserver | undefined;

function clearToken() { emit('update:code', ''); emit('update:captchaId', 'turnstile'); }

async function mountWidget() {
  const current = ++generation;
  clearToken();
  error.value = '';
  loading.value = true;
  if (widget !== undefined) { api?.remove(widget); widget = undefined; }
  if (!props.siteKey) {
    loading.value = false;
    error.value = $t('人机验证尚未配置，请联系管理员');
    return;
  }
  try {
    api = await loadTurnstile();
    if (current !== generation || !container.value) return;
    widget = api.render(container.value, {
      sitekey: props.siteKey, action: 'storefront', theme: 'light', size: compact ? 'compact' : 'flexible',
      language: locale.value === 'en' ? 'en' : 'zh-cn', 'response-field': false,
      callback: (token: string) => {
        if (current !== generation) return;
        loading.value = false; error.value = ''; emit('update:code', token);
      },
      'expired-callback': () => {
        if (current !== generation) return;
        clearToken(); error.value = $t('人机验证已过期，请重新验证');
      },
      'error-callback': () => {
        if (current !== generation) return;
        clearToken(); loading.value = false; error.value = $t('人机验证加载失败，请重试');
      },
      'timeout-callback': () => {
        if (current !== generation) return;
        clearToken(); loading.value = false; error.value = $t('人机验证超时，请重试');
      },
      'before-interactive-callback': () => { if (current === generation) loading.value = false; },
    });
  } catch {
    if (current !== generation) return;
    loading.value = false; error.value = $t('人机验证加载失败，请重试');
  }
}

function refresh() {
  // Recreate callbacks as well as the widget so callbacks from a retired challenge
  // cannot restore a token after a failed submission, locale change or unmount.
  void mountWidget();
}

onMounted(() => {
  compact = (container.value?.clientWidth || 0) < 300;
  void mountWidget();
  resizeObserver = new ResizeObserver(() => {
    const next = (container.value?.clientWidth || 0) < 300;
    if (next !== compact) { compact = next; void mountWidget(); }
  });
  if (container.value) resizeObserver.observe(container.value);
});
watch([() => props.siteKey, locale], mountWidget);
onBeforeUnmount(() => { generation++; resizeObserver?.disconnect(); if (widget !== undefined) api?.remove(widget); });
defineExpose({ refresh });
</script>

<style scoped>
.human-verification { width: 100%; min-width: 0; }
.turnstile-container { min-height: 65px; width: 100%; }
.human-verification p { margin: 8px 0 0; color: #526178; font-size: 13px; }
.verification-error { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 8px; color: #b42318; font-size: 13px; }
.verification-error button { min-height: 44px; padding: 8px; border: 0; background: transparent; color: inherit; text-decoration: underline; cursor: pointer; font: inherit; }
.verification-error button:focus-visible { outline: 2px solid currentColor; outline-offset: 2px; }
</style>
