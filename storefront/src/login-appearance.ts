import { computed } from 'vue';
import { publicConfig } from './config';

export const loginAppearance = computed(() => {
  const read = (key: string) => {
    try {
      const value = JSON.parse(publicConfig.value?.entries.find(e => e.key === `template.${key}`)?.value_json || 'null');
      return typeof value === 'string' ? value : '';
    } catch { return ''; }
  };
  return {
    brand: read('login_template') === 'brand',
    title: read('login_title'),
    description: read('login_description'),
  };
});
