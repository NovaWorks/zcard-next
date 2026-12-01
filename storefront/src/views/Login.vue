<template>
  <div class="login-page" :class="{ 'login-brand': loginAppearance.brand }">
    <aside v-if="loginAppearance.brand" class="login-story">
      <router-link to="/" class="login-logo" :aria-label="$t('店铺首页')">
        <img v-if="siteLogo" :src="siteLogo" alt="" />
        <span v-else class="login-monogram" aria-hidden="true">{{ siteName.slice(0, 1) }}</span>
        <span>{{ siteName }}</span>
      </router-link>
      <div class="login-story-copy">
        <p class="login-eyebrow">{{ $t('安心选购 · 便捷交付') }}</p>
        <h2>{{ loginAppearance.title || $t('数字好物，即刻拥有') }}</h2>
        <p class="login-description">{{ loginAppearance.description || $t('精选商品，便捷下单。登录后随时查看订单、管理账户，开启安心购物体验。') }}</p>
        <div class="login-benefits">
          <router-link to="/fetch">
            <ThemeIcon name="receipt" />
            <span><strong>{{ $t('订单可查') }}</strong><small>{{ $t('购买记录随时查看') }}</small></span>
          </router-link>
          <div>
            <ThemeIcon name="shield" />
            <span><strong>{{ $t('账户安全') }}</strong><small>{{ $t('安全验证，安心登录') }}</small></span>
          </div>
        </div>
      </div>
      <span class="login-story-footer">{{ siteName }} <span aria-hidden="true">/</span> {{ $t('每一次选择，都安心交付') }}</span>
    </aside>

    <section class="login-panel">
      <div v-if="loginAppearance.brand" class="login-toolbar">
        <router-link to="/" class="login-back"><span aria-hidden="true">←</span> {{ $t('返回商城') }}</router-link>
        <LanguageSwitcher />
      </div>
      <form class="login-form" :class="{ card: !loginAppearance.brand }" @submit.prevent="submit" :aria-busy="loading">
        <router-link v-if="loginAppearance.brand" to="/" class="login-mobile-brand">
          <img v-if="siteLogo" :src="siteLogo" alt="" />{{ siteName }}
        </router-link>
        <header class="login-heading">
          <h1>{{ loginAppearance.brand ? $t('登录账号') : $t('登录') }}</h1>
          <p v-if="loginAppearance.brand">{{ $t('继续使用 {0}', [siteName]) }}</p>
        </header>
        <div class="field">
          <label for="login-username">{{ $t('账号') }}</label>
          <input id="login-username" class="input" v-model="username" name="username" type="text" :placeholder="$t('用户名 / 邮箱 / 手机号')" autocomplete="username" autocapitalize="off" :spellcheck="false" required />
        </div>
        <div class="field">
          <label for="login-password">{{ $t('密码') }}</label>
          <div class="login-password">
            <input id="login-password" class="input" v-model="password" name="password" :type="showPassword ? 'text' : 'password'" :placeholder="$t('密码')" autocomplete="current-password" required />
            <button type="button" class="login-password-toggle" :aria-label="showPassword ? $t('隐藏密码') : $t('显示密码')" :aria-pressed="showPassword" aria-controls="login-password" @click="showPassword = !showPassword">
              <ThemeIcon :name="showPassword ? 'eye-off' : 'eye'" />
            </button>
          </div>
        </div>
        <div class="login-options">
          <router-link :to="{ path: '/forgot-password', query: { redirect: redirectTo } }">{{ $t('忘记密码？') }}</router-link>
        </div>
        <div v-if="captchaCfg.login" class="field login-verification">
          <label>{{ $t('安全验证') }}</label>
          <CaptchaInput ref="captchaRef" @update:code="captchaCode = $event" @update:captcha-id="captchaId = $event" />
        </div>
        <div v-if="error" class="error login-error" role="alert">{{ uiText(error) }}</div>
        <button class="btn login-submit" type="submit" :disabled="loading || !configReady">
          {{ loading ? $t('登录中…') : $t('登录') }}
        </button>
        <div class="login-register">{{ $t('没有账号？') }} <router-link :to="{ path: '/register', query: { redirect: redirectTo } }">{{ $t('创建账号') }}</router-link></div>
      </form>
      <p v-if="loginAppearance.brand" class="login-panel-footer">{{ $t('账户安全，从每一次登录开始') }}</p>
    </section>
  </div>
</template>

<script setup lang="ts">
import { uiText, t as $t } from '@/i18n';
import { ref, computed, onMounted } from 'vue';
import { useRoute } from 'vue-router';
import { login, fetchCaptchaConfig, type CaptchaConfig } from '@/api';
import CaptchaInput from '@/components/CaptchaInput.vue';
import ThemeIcon from '@/components/ThemeIcon.vue';
import LanguageSwitcher from '@/components/LanguageSwitcher.vue';
import { setToken } from '@/api/client';
import { refreshAuth } from '@/auth';
import { authRedirect } from '@/auth-redirect';
import { useBranding } from '@/branding';
import { loginAppearance } from '@/login-appearance';

const route = useRoute();
const { siteName, siteLogo } = useBranding();
const redirectTo = computed(() => authRedirect(route.query.redirect));
const username = ref('');
const password = ref('');
const showPassword = ref(false);
const error = ref('');
const loading = ref(false);
const configReady = ref(false);
const captchaCfg = ref<CaptchaConfig>({ login: false, register: true, order: false, reset: true });
const captchaId = ref('');
const captchaCode = ref('');
const captchaRef = ref<InstanceType<typeof CaptchaInput> | null>(null);

onMounted(async () => {
  captchaCfg.value = await fetchCaptchaConfig();
  configReady.value = true;
});

async function submit() {
  if (loading.value || !configReady.value) return;
  if (!username.value.trim() || !password.value) {
    error.value = $t('请输入账号和密码');
    return;
  }
  error.value = '';
  if (captchaCfg.value.login && !captchaCode.value) {
    error.value = $t('请先完成安全验证');
    return;
  }
  loading.value = true;
  try {
    const { data, error: err } = await login({
      username: username.value.trim(), password: password.value,
      captcha_id: captchaId.value || undefined, captcha_code: captchaCode.value || undefined,
    });
    if (err || !data) {
      error.value = err || $t('登录失败');
      captchaRef.value?.refresh();
      return;
    }
    setToken(data.access_token);
    await refreshAuth();
    window.location.replace(redirectTo.value);
  } catch {
    error.value = $t('登录失败，请重试');
    captchaRef.value?.refresh();
  } finally { loading.value = false; }
}
</script>

<style scoped>
.login-panel { min-width: 0; }
.login-form { max-width: 420px; margin: 40px auto; }
.login-heading { margin-bottom: 24px; }
.login-heading h1 { font-size: 26px; line-height: 1.35; margin: 0; }
.login-password { position: relative; }
.login-password .input { padding-right: 52px; }
.login-password-toggle { position: absolute; inset: 0 4px 0 auto; display: grid; place-items: center; width: 44px; border: 0; border-radius: 6px; color: #526178; background: transparent; font-size: 21px; cursor: pointer; }
.login-password-toggle:hover { color: #111b2e; background: #dfe5ed; }
.login-password-toggle:focus-visible { outline: 2px solid var(--zc-primary); outline-offset: -2px; }
.login-options { display: flex; justify-content: flex-end; margin: 0 0 20px; font-size: 13px; }
.login-options a { min-height: 44px; display: inline-flex; align-items: center; }
.login-submit { width: 100%; min-height: 48px; margin-top: 8px; }
.login-register { margin-top: 24px; text-align: center; color: #637189; font-size: 14px; }
.login-register a { display: inline-flex; align-items: center; min-height: 44px; font-weight: 600; }
.login-error { margin-bottom: 12px; line-height: 1.6; overflow-wrap: anywhere; }
.login-brand { --login-ink: #111b2e; --login-muted: #66758b; display: grid; grid-template-columns: 52% 48%; min-height: 100vh; min-height: 100svh; color: var(--login-ink); background: #f5f7fb; }
.login-story { position: relative; display: flex; align-items: center; overflow: hidden; min-height: 100%; padding: 110px clamp(32px, 4.2vw, 80px); color: #fff; background: #0e1217 url('@/assets/login-brand.svg') right center / auto 100% no-repeat; }
.login-logo { display: inline-flex; align-items: center; gap: 10px; position: absolute; left: clamp(32px, 4.2vw, 80px); top: 40px; max-width: calc(100% - 80px); color: #fff; font-size: 17px; font-weight: 700; }
.login-logo > span:last-child { overflow-wrap: anywhere; }
.login-logo img, .login-monogram { width: 30px; height: 30px; border-radius: 50%; flex-shrink: 0; object-fit: contain; }
.login-monogram { display: grid; place-items: center; color: #f5d786; border: 1px solid #9c7f38; font-size: 15px; }
.login-story-copy { position: relative; max-width: 430px; padding-bottom: 50px; }
.login-eyebrow { color: #d4b56c; font-size: 12px; letter-spacing: 3px; margin: 0 0 20px; }
.login-story h2 { font-size: clamp(32px, 3vw, 48px); font-weight: 750; letter-spacing: -1.5px; line-height: 1.35; margin: 0 0 28px; text-wrap: balance; overflow-wrap: anywhere; }
.login-description { max-width: 390px; color: #c4ccd7; font-size: 14px; line-height: 1.9; margin: 0; overflow-wrap: anywhere; }
.login-benefits { display: flex; gap: 12px; margin-top: 42px; }
.login-benefits > * { display: flex; align-items: flex-start; gap: 10px; flex: 1; min-width: 0; padding: 16px; background: #ffffff0b; border: 1px solid #ffffff1a; border-radius: 10px; color: #fff; }
.login-benefits a:hover { background: #ffffff14; border-color: #c9a342; }
.login-benefits .theme-icon { font-size: 19px; color: #f2cb65; margin-top: 2px; }
.login-benefits strong { display: block; font-size: 13px; font-weight: 600; }
.login-benefits small { display: block; font-size: 12px; line-height: 1.6; color: #a8b2bf; margin-top: 5px; }
.login-story-footer { position: absolute; bottom: 34px; left: clamp(32px, 4.2vw, 80px); right: 32px; color: #8d99aa; font-size: 12px; line-height: 1.8; }
.login-story-footer span { margin: 0 12px; color: #b69546; }
.login-brand .login-panel { display: flex; flex-direction: column; justify-content: center; position: relative; padding: 110px clamp(32px, 5.5vw, 110px) 80px; }
.login-toolbar { position: absolute; top: 32px; left: 36px; right: 36px; display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.login-back { display: inline-flex; align-items: center; min-height: 44px; font-size: 13px; color: #526178; }
.login-back span { font-size: 18px; margin-right: 8px; }
.login-brand .login-form { width: 100%; max-width: 430px; margin: 0 auto; }
.login-brand .login-heading { padding-bottom: 25px; margin-bottom: 28px; border-bottom: 1px solid #dfe5ee; }
.login-brand .login-heading h1 { font-size: 28px; font-weight: 750; letter-spacing: -.8px; }
.login-heading p { color: var(--login-muted); font-size: 13px; line-height: 1.7; margin: 8px 0 0; overflow-wrap: anywhere; }
.login-brand .field { margin-bottom: 20px; }
.login-brand .field > label { font-size: 13px; color: #23354f; margin-bottom: 8px; }
.login-brand .input { height: 50px; border: 1px solid transparent; border-radius: 10px; background: #eaf0f6; color: var(--login-ink); font-size: 15px; box-shadow: none; }
.login-brand .input::placeholder { color: #6c7c90; font-size: 13px; }
.login-brand .input:focus { border-color: #687e9c; outline: 3px solid #c8d4e654; }
.login-brand .login-submit { background: #111b2e; color: #fff; border: 1px solid #111b2e; border-radius: 10px; box-shadow: 0 6px 16px #111b2e24; font-weight: 600; }
.login-brand .login-submit:hover:enabled { background: #24334c; }
.login-brand .login-submit:disabled { opacity: .55; cursor: wait; }
.login-brand .login-options a { color: #ae4a18; }
.login-brand .login-register a { color: #245ad2; }
.login-panel-footer { position: absolute; bottom: 34px; left: 24px; right: 24px; color: #66758b; font-size: 12px; text-align: center; }
.login-mobile-brand { display: none; }
.login-brand a:focus-visible { outline: 2px solid #b69546; outline-offset: 5px; border-radius: 3px; }
.login-brand a { text-decoration: none; }
.login-brand button, .login-brand a { transition: background-color .18s, color .18s, border-color .18s; }
@media (max-width: 1100px) and (min-width: 761px) { .login-story-copy { max-width: 340px; } .login-story { background-position: 75% center; } .login-benefits { flex-direction: column; max-width: 220px; } .login-brand .login-panel { padding-right: 32px; padding-left: 32px; } }
@media (max-width: 760px) {
  .login-brand { display: block; }
  .login-story { display: none; }
  .login-brand .login-panel { min-height: 100vh; min-height: 100svh; padding: 108px 24px 86px; }
  .login-toolbar { top: 20px; left: 24px; right: 24px; }
  .login-mobile-brand { display: flex; align-items: center; gap: 10px; margin-bottom: 32px; font-size: 16px; font-weight: 650; color: #526178; overflow-wrap: anywhere; }
  .login-mobile-brand img { width: 28px; height: 28px; border-radius: 50%; object-fit: contain; }
  .login-brand .login-heading { padding-bottom: 22px; margin-bottom: 24px; }
  .login-panel-footer { bottom: 24px; }
}
@media (prefers-reduced-motion: reduce) { .login-brand button, .login-brand a { transition: none; } }
</style>
