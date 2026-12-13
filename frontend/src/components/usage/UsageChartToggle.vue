<template>
  <button type="button" class="btn btn-secondary shrink-0" data-testid="usage-chart-toggle"
    :aria-expanded="modelValue" @click="emit('update:modelValue', !modelValue)">
    <Icon name="chart" size="sm" />
    {{ t('usage.workbench.charts') }}
    <Icon name="chevronDown" size="xs" class="disclosure-arrow" :class="modelValue && 'rotate-180'" />
  </button>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()
const { t } = useI18n()
</script>
