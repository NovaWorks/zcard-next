<script setup lang="ts">
// 后台注入挂载点（如 admin.order.detail.actions）：每个插件的渲染函数各自一个容器；
// 错误边界——渲染同步抛错或返回的 Promise 被拒时，只清空它自己的容器，宿主页面照常。
import { onBeforeUnmount, onMounted, ref, watch } from "vue";
import { checkAuth } from "@/directives";
import { loadAdminInjects, slotRegistry, type SlotEntry } from "./inject";

const props = defineProps<{ target: string; context?: Record<string, unknown> }>();
const root = ref<HTMLElement>();
let ready = false;

function mountEntry(entry: SlotEntry) {
  const box = document.createElement("div");
  box.setAttribute("data-zcard-plugin", entry.pluginId);
  root.value!.appendChild(box);
  const blank = (e: unknown) => {
    box.textContent = "";
    box.setAttribute("data-zcard-error", "");
    console.error(`[zcard plugin ${entry.pluginId}] ${props.target} 渲染失败`, e);
  };
  try {
    const r = entry.render(box, { ...props.context, slot: props.target });
    if (r && typeof (r as Promise<unknown>).then === "function")
      (r as Promise<unknown>).then(undefined, blank);
  } catch (e) {
    blank(e);
  }
}

function render() {
  if (!ready || !root.value) return;
  root.value.textContent = "";
  if (!checkAuth("plugin:use")) return;
  for (const entry of slotRegistry.get(props.target) || []) mountEntry(entry);
}

onMounted(async () => {
  await loadAdminInjects();
  ready = true;
  render();
});
// 上下文（如订单号）变化、插件晚注册时重新渲染。
watch(() => [JSON.stringify(props.context), slotRegistry.get(props.target)], render);
onBeforeUnmount(() => {
  ready = false;
});
</script>

<template>
  <div ref="root" class="plugin-slot" :data-zcard-slot="target" />
</template>

<style scoped>
.plugin-slot {
  display: contents;
}
</style>
