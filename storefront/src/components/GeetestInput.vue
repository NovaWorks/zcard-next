<template>
  <div class="human-verification" :aria-label="$t('人机验证')" :aria-busy="loading">
    <div ref="container" class="geetest-container">
      <button v-if="!error" type="button" class="verify-button" :disabled="loading" @click="startChallenge">
        {{ verified ? $t('已完成安全验证') : $t('点击进行安全验证') }}
      </button>
    </div>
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
import { loadGeetest, type GeetestWidget } from '@/geetest';

const props = defineProps<{ captchaId: string }>();
const emit = defineEmits<{ (e: 'update:code', code: string): void; (e: 'update:captchaId', id: string): void }>();
const container = ref<HTMLElement | null>(null);
const loading = ref(true);
const error = ref('');
let widget: GeetestWidget | undefined;
let generation = 0;
let timer: ReturnType<typeof setTimeout> | undefined;
const verified = ref(false);
let suspendedDialog: HTMLDialogElement | undefined;

function clearToken() { emit('update:code', ''); emit('update:captchaId', 'geetest'); }

// GeeTest's popup is attached to the document. Native modal dialogs otherwise
// make that popup inert behind the top layer. Its own mask covers the modeless
// checkout while the challenge is open; restore modal behavior on close/success.
function suspendModal() {
  const dialog = container.value?.closest('dialog');
  if (dialog?.matches(':modal')) { suspendedDialog = dialog; dialog.close(); dialog.show(); }
}
function restoreModal() {
  const dialog = suspendedDialog;
  suspendedDialog = undefined;
  if (dialog?.isConnected && dialog.open) { dialog.close(); dialog.showModal(); }
}

async function mountWidget() {
  const current = ++generation;
  if (timer) clearTimeout(timer);
  restoreModal();
  widget?.destroy(); widget = undefined;
  verified.value = false; clearToken(); error.value = ''; loading.value = true;
  if (!props.captchaId) {
    loading.value = false; error.value = $t('人机验证尚未配置，请联系管理员'); return;
  }
  const fail = (message: string) => {
    if (current !== generation) return;
    generation++;
    if (timer) clearTimeout(timer);
    restoreModal(); widget?.destroy(); widget = undefined;
    verified.value = false; clearToken(); loading.value = false; error.value = message;
  };
  try {
    const init = await loadGeetest();
    if (current !== generation || !container.value) return;
    timer = setTimeout(() => fail($t('人机验证加载失败，请重试')), 15_000);
    init({
      captchaId: props.captchaId, product: 'bind', hideSuccess: true, protocol: 'https://', timeout: 10_000,
      language: locale.value === 'en' ? 'eng' : 'zho',
      rem: Math.min(1, (window.innerWidth - 32) / 340),
      onError: () => fail($t('人机验证加载失败，请重试')),
    }, instance => {
      if (current !== generation) { instance.destroy(); return; }
      widget = instance;
      instance.onReady(() => {
        if (current !== generation) return;
        if (timer) clearTimeout(timer);
        loading.value = false;
      }).onSuccess(() => {
        if (current !== generation) return;
        const proof = instance.getValidate();
        if (!proof || !proof.lot_number || !proof.captcha_output || !proof.pass_token || !proof.gen_time) {
          fail($t('人机验证失败或已过期，请重试')); return;
        }
        verified.value = true; restoreModal(); error.value = ''; loading.value = false;
        emit('update:captchaId', 'geetest');
        emit('update:code', JSON.stringify({ lot_number: proof.lot_number, captcha_output: proof.captcha_output, pass_token: proof.pass_token, gen_time: proof.gen_time }));
      }).onFail(() => {
        if (current !== generation) return;
        verified.value = false; clearToken(); error.value = $t('人机验证失败或已过期，请重试');
      }).onError(() => fail($t('人机验证加载失败，请重试')))
        .onClose(() => {
          if (current !== generation) return;
          restoreModal();
          if (!verified.value) clearToken();
        });
    });
  } catch { fail($t('人机验证加载失败，请重试')); }
}

function startChallenge() {
  if (loading.value || !widget) return;
  verified.value = false; clearToken(); suspendModal();
  try { widget.showCaptcha(); }
  catch { restoreModal(); refresh(); }
}

function refresh() { void mountWidget(); }
onMounted(mountWidget);
watch([() => props.captchaId, locale], mountWidget);
onBeforeUnmount(() => { generation++; if (timer) clearTimeout(timer); restoreModal(); widget?.destroy(); });
defineExpose({ refresh });
</script>

<style scoped>
.human-verification { width: 100%; min-width: 0; }
.geetest-container { min-height: 50px; width: 100%; }
.verify-button { min-height: 50px; width: 100%; padding: 12px 16px; border: 1px solid #cbd5e1; border-radius: 8px; background: #fff; color: #23354d; font: inherit; font-size: 14px; cursor: pointer; }
.verify-button:hover:enabled { background: #edf2f7; }
.verify-button:disabled { opacity: .55; cursor: wait; }
.verify-button:focus-visible { outline: 2px solid #516b90; outline-offset: 2px; }
.human-verification p { margin: 8px 0 0; color: #526178; font-size: 13px; }
.verification-error { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 8px; color: #b42318; font-size: 13px; }
.verification-error button { min-height: 44px; padding: 8px; border: 0; background: transparent; color: inherit; text-decoration: underline; cursor: pointer; font: inherit; }
.verification-error button:focus-visible { outline: 2px solid currentColor; outline-offset: 2px; }
</style>
