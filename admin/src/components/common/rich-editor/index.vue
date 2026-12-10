<script setup lang="ts">
import { defineAsyncComponent, h, onErrorCaptured, ref } from "vue";
import { NAlert, NInput } from "naive-ui";
const props = defineProps<{ modelValue?: string; placeholder?: string; height?: string }>();
const emit = defineEmits<{ (e: "update:modelValue", value: string): void }>();
const editorFailed = ref(false);
onErrorCaptured((error) => {
  console.error(error);
  editorFailed.value = true;
  return false;
});
// List routes can render without downloading the editor and its plugins.
const Editor = defineAsyncComponent({
  loader: () => import("./rich-editor-impl.vue"),
  delay: 150,
  loadingComponent: { render: () => h("div", { role: "status", class: "p-16px text-gray-500" }, "编辑器加载中…") },
});
</script>
<template>
  <Editor v-if="!editorFailed" v-bind="props" @update:model-value="emit('update:modelValue', $event)" />
  <div v-else>
    <NAlert type="warning" class="mb-8px">富文本编辑器暂不可用，可以继续编辑 HTML 源码。</NAlert>
    <NInput
      type="textarea"
      :value="modelValue ?? ''"
      :placeholder="placeholder"
      :input-props="{ 'aria-label': 'HTML 源码' }"
      :style="{ height: height || '320px' }"
      @update:value="emit('update:modelValue', $event)"
    />
  </div>
</template>
