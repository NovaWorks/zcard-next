<script setup lang="ts">
// 安装、升级、启用确认里对注入界面与会员信息权限的醒目提示。
import { computed } from "vue";
import { NAlert } from "naive-ui";
import { scopeWarnings } from "@/components/plugin/scopes";

const props = defineProps<{ scopes?: string[] }>();
const items = computed(() => scopeWarnings(props.scopes));
</script>

<template>
  <div v-if="items.length" class="scope-warnings">
    <NAlert
      v-for="item in items"
      :key="item.code"
      type="error"
      :data-scope="item.code"
      role="alert"
    >
      <strong>{{ item.text }}</strong>
    </NAlert>
  </div>
</template>

<style scoped>
.scope-warnings {
  display: grid;
  gap: 8px;
  margin: 8px 0;
}
</style>
