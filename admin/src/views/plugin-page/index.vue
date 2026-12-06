<script setup lang="ts">
// 插件后台页面（admin.page）：在沙箱 iframe 里加载插件页面，经通道宿主代发本页面的 bridge 接口。
// 隐藏路由 /plugin-page/:pluginId/:pageId，入口在插件页的已安装列表；需要 plugin:use（router/permissions.ts）。
import { onBeforeUnmount, ref, shallowRef, watch } from "vue";
import { useRouter } from "vue-router";
import { $t } from "@/locales";
import { useAppStore } from "@/store/modules/app";
import { useAuthStore } from "@/store/modules/auth";
import { useThemeStore } from "@/store/modules/theme";
import { fetchAdminPluginUI, pluginUIPath, type PluginUIPage } from "@/service/api/plugin";
import { createBridgeHost } from "@/components/plugin/bridge-host";
import { callAdminRoute } from "@/components/plugin/route-call";

defineOptions({ name: "PluginPage" });
const props = defineProps<{ pluginId: string; pageId: string }>();

const router = useRouter();
const app = useAppStore(),
  auth = useAuthStore(),
  theme = useThemeStore();
const loading = ref(true);
const page = shallowRef<PluginUIPage>();
const src = ref("");
const height = ref(600);
const frame = ref<HTMLIFrameElement>();
// 页面自己跳离了入口：通道已断开，提示管理员重新加载（不自动重载，免得页面反复跳转形成循环）。
const navigatedAway = ref(false);
let host: ReturnType<typeof createBridgeHost> | undefined;

const clampHeight = (h: number) => Math.min(Math.max(h, 240), 4000);

function attach() {
  if (!frame.value || !page.value) return;
  const p = page.value;
  host = createBridgeHost({
    frame: frame.value,
    bridge: p.bridge || [],
    call: (route, body, method, query) =>
      callAdminRoute(props.pluginId, route, body, method, query),
    // 只给语言、主题色与当前管理员的 ID、角色 ID；不给令牌与权限列表（接口脚本里 req.caller.admin 另有角色代码）。
    context: () => ({
      surface: "admin",
      pluginId: props.pluginId,
      pageId: p.id,
      locale: app.locale,
      theme: { primaryColor: theme.themeColors.primary || "" },
      admin: { id: auth.userInfo.userId, roleId: auth.userInfo.roleId || "" },
    }),
    // 后台页面宽度跟随内容区，只调整高度。
    resize: (_width, h) => {
      if (h !== undefined) height.value = clampHeight(h);
      return { width: frame.value?.clientWidth ?? 0, height: height.value };
    },
    setBadge: () => {},
    close: () => void router.push({ name: "plugin", query: { tab: "installed" } }),
    toast: (message, type) => window.$message?.[type](message),
    navigated: () => {
      navigatedAway.value = true;
    },
  });
}

// 换插件或页面时重新取清单、重建 iframe 与通道宿主。
async function load() {
  host?.dispose();
  host = undefined;
  navigatedAway.value = false;
  loading.value = true;
  page.value = undefined;
  const result = await fetchAdminPluginUI();
  const plugin = result.data?.plugins.find((p) => p.plugin_id === props.pluginId);
  const found = plugin?.pages.find((p) => p.id === props.pageId && p.mount === "admin.page");
  if (plugin && found) {
    page.value = found;
    height.value = clampHeight(found.height || 600);
    src.value = pluginUIPath(plugin, found.entry);
  }
  loading.value = false;
}
watch(() => [props.pluginId, props.pageId], load, { immediate: true });
watch(frame, (el) => {
  host?.dispose();
  host = undefined;
  if (el) attach();
});
onBeforeUnmount(() => host?.dispose());
</script>

<template>
  <NCard :title="page?.title || $t('route.plugin-page')" size="small" class="plugin-page-host">
    <NAlert v-if="!loading && page && navigatedAway" type="warning" class="mb-12px" :show-icon="true">
      {{ $t("plugin.pageNavigatedAway") }}
      <NButton size="small" text type="primary" class="ml-8px" @click="load">{{ $t("plugin.pageReload") }}</NButton>
    </NAlert>
    <NSpin v-if="loading" />
    <NEmpty v-else-if="!page" :description="$t('plugin.pageUnavailable')" />
    <!-- 不透明来源：不给 allow-same-origin，页面读不到后台的登录态、存储与 DOM。 -->
    <iframe
      v-else
      ref="frame"
      :src="src"
      :title="page.title"
      :data-plugin="pluginId"
      :data-page="page.id"
      sandbox="allow-scripts allow-forms"
      referrerpolicy="no-referrer"
      :style="{ height: `${height}px` }"
    />
  </NCard>
</template>

<style scoped>
.plugin-page-host iframe {
  display: block;
  width: 100%;
  border: 0;
}
</style>
