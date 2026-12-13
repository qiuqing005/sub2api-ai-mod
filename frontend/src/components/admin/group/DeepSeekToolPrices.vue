<template>
  <fieldset class="mt-4 border-t border-gray-200 pt-4 dark:border-dark-400">
    <legend class="text-sm font-medium">{{ t('admin.groups.deepSeekTools.title') }}</legend>
    <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groups.deepSeekTools.policy') }}</p>
    <div class="grid grid-cols-1 gap-3 md:grid-cols-3">
      <label v-for="field in fields" :key="field" class="input-label">
        {{ t(`admin.groups.deepSeekTools.${field}`) }}
        <input class="input mt-1" type="number" min="0" max="999999999999" step="0.00000001"
          :data-testid="`deepseek-price-${field}`" :value="props[field] ?? ''"
          :placeholder="t('admin.groups.deepSeekTools.unset')" @input="change(field, $event)" />
      </label>
    </div>
  </fieldset>
</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
const { t } = useI18n()
const fields = ['asr','tts','ocr'] as const
type Field = (typeof fields)[number]
const props = defineProps<{ asr: number | null; tts: number | null; ocr: number | null }>()
const emit = defineEmits<{change: [field: Field, value: number | null]}>()
function change(field: Field, e: Event) {
  const input = e.target as HTMLInputElement
  if (input.value === '') emit('change', field, null)
  else if (Number.isFinite(input.valueAsNumber)) emit('change', field, input.valueAsNumber)
}
</script>
