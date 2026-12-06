<script setup lang="ts">
// 插件声明式设置（admin.plugin.settings.v1）：文本、数字、开关、下拉、敏感字段。
// 敏感字段只显示“已设置/未设置”，输入框留空表示不修改，保存成功后清空；服务端从不回传敏感值。
// 保存时宿主先调用插件的 onConfigure，插件拒绝时显示它给出的原因（已遮蔽凭据），设置不落库。
import { computed, onMounted, ref } from "vue";
import { $t } from "@/locales";
import {
  fetchPluginSettings,
  savePluginSettings,
  type PluginSettingField,
} from "@/service/api/plugin";

const props = defineProps<{ pluginId: string }>();
const emit = defineEmits<{ busy: [boolean] }>();

const loading = ref(true),
  saving = ref(false),
  loadFailed = ref(false),
  failure = ref("");
const fields = ref<PluginSettingField[]>([]);
const model = ref<Record<string, unknown>>({});

function fill(list: PluginSettingField[]) {
  fields.value = list;
  model.value = Object.fromEntries(
    list.map((f) => [
      f.key,
      f.type === "secret" ? "" : (f.value ?? (f.type === "switch" ? false : null)),
    ]),
  );
}

// 服务端错误：设置校验失败、插件拒绝时 message 可直接展示（不含提交的值）；其余用固定文案。
function failureText(error: unknown) {
  const data = (error as { response?: { data?: { reason?: string; message?: string } } })?.response
    ?.data;
  const shown = ["plugin.SETTINGS_INVALID", "plugin.SETTINGS_REJECTED", "plugin.CONFIGURE_FAILED"];
  return data?.reason && shown.includes(data.reason) && data.message
    ? data.message
    : $t("plugin.settingsSaveFailed");
}

async function load() {
  loading.value = true;
  const { data, error } = await fetchPluginSettings(props.pluginId);
  loading.value = false;
  loadFailed.value = Boolean(error || !data);
  if (data) fill(data.fields || []);
}

// 普通字段全部提交（数字留空表示恢复默认值）；敏感字段只提交新填的值。
const values = computed(() => {
  const out: Record<string, unknown> = {};
  for (const f of fields.value) {
    const v = model.value[f.key];
    if (f.type === "secret") {
      if (typeof v === "string" && v !== "") out[f.key] = v;
    } else if (v !== null && v !== undefined) out[f.key] = v;
  }
  return out;
});

async function save() {
  if (saving.value) return;
  saving.value = true;
  emit("busy", true);
  failure.value = "";
  const { data, error } = await savePluginSettings(props.pluginId, values.value);
  saving.value = false;
  emit("busy", false);
  if (error || !data) {
    failure.value = failureText(error);
    return;
  }
  fill(data.fields || []);
  window.$message?.success($t("plugin.settingsSaved"));
}

const optionsOf = (f: PluginSettingField) =>
  (f.options || []).map((o) => ({ label: o.label, value: o.value }));
// 模板里不能写类型断言（会被当成过滤器），用小函数取值。
const asString = (key: string) => (model.value[key] as string | null) ?? "";
const asNumber = (key: string) => (model.value[key] as number | null) ?? null;
const set = (key: string, value: unknown) => {
  model.value[key] = value;
};

onMounted(load);
defineExpose({ saving });
</script>

<template>
  <div class="plugin-settings" :data-plugin="pluginId">
    <NSpin v-if="loading" />
    <NAlert v-else-if="loadFailed" type="error" role="alert">{{
      $t("plugin.settingsLoadFailed")
    }}</NAlert>
    <template v-else>
      <NForm label-placement="top" :disabled="saving" @submit.prevent="save">
        <NFormItem
          v-for="f in fields"
          :key="f.key"
          :label="f.label"
          :required="f.required"
          :data-field="f.key"
        >
          <NInput
            v-if="f.type === 'text'"
            :value="asString(f.key)"
            :name="f.key"
            @update:value="set(f.key, $event)"
          />
          <NInputNumber
            v-else-if="f.type === 'number'"
            :value="asNumber(f.key)"
            :name="f.key"
            clearable
            class="w-full"
            @update:value="set(f.key, $event)"
          />
          <NSwitch
            v-else-if="f.type === 'switch'"
            :value="Boolean(model[f.key])"
            @update:value="set(f.key, $event)"
          />
          <NSelect
            v-else-if="f.type === 'select'"
            :value="asString(f.key) || null"
            :options="optionsOf(f)"
            @update:value="set(f.key, $event)"
          />
          <NInput
            v-else-if="f.type === 'secret'"
            type="password"
            :value="asString(f.key)"
            :name="f.key"
            :input-props="{ autocomplete: 'new-password' }"
            :placeholder="$t(f.set ? 'plugin.settingsSecretSet' : 'plugin.settingsSecretUnset')"
            @update:value="set(f.key, $event)"
          />
        </NFormItem>
      </NForm>
      <NAlert v-if="failure" type="error" role="alert" class="mb-12px settings-failure">{{
        failure
      }}</NAlert>
      <NButton type="primary" :loading="saving" :disabled="saving" @click="save">{{
        $t("plugin.settingsSave")
      }}</NButton>
    </template>
  </div>
</template>
