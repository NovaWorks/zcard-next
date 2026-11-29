<script setup lang="ts">
import { onMounted, ref } from "vue";
import { api } from "@/api/client";
import { getProduct, type Product } from "@/api";
import { refreshAuth } from "@/auth";
import SocialPage from "./SocialPage.vue";
import SMSPage from "@/components/SMSProduct.vue";
const kind = ref(""), title = ref(""), error = ref(""), ready = ref(false);
const product = ref<Product>();
const path = window.location.pathname;
const slug = path.endsWith("/service.html") ? new URLSearchParams(window.location.search).get("slug") || "" : decodeURIComponent(path).replace(/^\/+|\/+$/g, "");
async function load() {
  error.value = ""; ready.value = false;
  const page = await api.get<{ kind?: string; title: string; items?: Product[] }>(`/social-pages/${encodeURIComponent(slug)}`, {page: 1, page_size: 1});
  if (!page.data) { error.value = page.error || "服务页面暂不可用"; return; }
  kind.value = page.data.kind || "social"; title.value = page.data.title;
  if (kind.value === "sms") {
    document.title = title.value;
    await refreshAuth();
    const id = Number(page.data.items?.[0]?.id);
    if (!id) { error.value = "接码服务尚未上架，请联系商户。"; return; }
    const detail = await getProduct(id);
    if (!detail.data) { error.value = detail.error || "接码服务暂不可用"; return; }
    product.value = detail.data;
  }
  ready.value = true;
}
onMounted(load);
</script>
<template>
  <SocialPage v-if="ready && kind === 'social'" />
  <SMSPage v-else-if="ready && product" :key="String(product.id)" :product="product" standalone :page-title="title" :return-path="'/' + slug" />
  <main v-else class="channel-loading" aria-live="polite">
    <a href="/">← 返回商城</a>
    <h1>{{ title || '服务页面' }}</h1>
    <p v-if="error" role="alert">{{ error }}</p><p v-else>正在加载服务…</p>
    <button v-if="error" type="button" @click="load">重新加载</button>
  </main>
</template>
<style scoped>.channel-loading { max-width: 900px; margin: 60px auto; padding: 24px; } .channel-loading button { min-height: 44px; padding: 8px 20px; }</style>
