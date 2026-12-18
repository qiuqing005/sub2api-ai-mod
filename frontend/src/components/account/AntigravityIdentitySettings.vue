<template>
  <div class="space-y-4 border-t border-gray-200 pt-4 dark:border-dark-600" data-testid="antigravity-identity-settings">
    <div v-for="key in antigravityIdentityKeys" :key="key" class="flex items-center justify-between gap-4">
      <label :for="key" class="input-label mb-0 min-w-0">
        {{ t(`admin.accounts.antigravityIdentity.${key}`) }}
        <span v-if="key === 'antigravity_session_id_reuse' || key === 'antigravity_experimental_fingerprint_convergence'"
          class="mt-1 block text-xs font-normal text-gray-500 dark:text-gray-400">
          {{ t(`admin.accounts.antigravityIdentity.${key}Hint`) }}
        </span>
        <span v-else class="sr-only">{{ t(`admin.accounts.antigravityIdentity.${key}Hint`) }}</span>
      </label>
      <Toggle
        :id="key"
        :data-testid="key"
        :model-value="modelValue[key]"
        :aria-label="t(`admin.accounts.antigravityIdentity.${key}`)"
        @update:model-value="emit('update:modelValue', { ...modelValue, [key]: $event })"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'
import { antigravityIdentityKeys, type AntigravityIdentityState } from '@/utils/antigravityIdentity'

defineProps<{ modelValue: AntigravityIdentityState }>()
const emit = defineEmits<{ 'update:modelValue': [value: AntigravityIdentityState] }>()
const { t } = useI18n()
</script>
