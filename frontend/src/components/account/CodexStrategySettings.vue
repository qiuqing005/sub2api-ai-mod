<template>
  <details :open="scope === 'bulk'" class="disclosure min-w-0" :data-testid="`${scope}-codex-strategy`">
    <summary class="flex cursor-pointer list-none flex-wrap items-center gap-2 rounded-sm text-sm outline-none focus-visible:ring-2 focus-visible:ring-primary-500">
      <span v-if="scope !== 'bulk'" class="font-medium text-gray-800 dark:text-gray-100">{{ label('codexFingerprintMode') }}</span>
      <span class="ml-auto text-xs text-gray-500 dark:text-gray-400">
        {{ modes.find(m => m.value === mode)?.label }}{{ experimental ? ' + klno' : '' }}
      </span>
      <Icon name="chevronDown" size="sm" class="disclosure-arrow shrink-0" />
    </summary>
    <div class="mt-3 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="text-sm">{{ label('strategyBase') }}</span>
        <div class="w-full min-w-0 sm:w-52">
          <Select v-model="mode" :data-testid="`${scope}-codex-fingerprint-mode-select`" :options="modes" />
        </div>
      </div>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <label :for="`${scope}-klno`" class="text-sm">{{ label('codexFingerprintConvergence') }}</label>
        <select v-if="scope === 'bulk'" :id="`${scope}-klno`" v-model="experimental" class="input w-full sm:w-52">
          <option :value="undefined">{{ label('strategyUnchanged') }}</option>
          <option :value="true">{{ label('compressionOn') }}</option>
          <option :value="false">{{ label('compressionOff') }}</option>
        </select>
        <Toggle v-else :id="`${scope}-klno`" :model-value="experimental === true" :aria-label="label('codexFingerprintConvergence')"
          :data-testid="`${scope}-codex-fingerprint-convergence`" @update:model-value="experimental = $event" />
      </div>
      <p class="text-xs text-gray-500 dark:text-gray-400">{{ label('strategyNotice') }}</p>
      <div class="flex flex-wrap justify-end gap-2">
        <button type="button" class="btn btn-secondary btn-sm" @click="setAll(false)">{{ label('strategyClear') }}</button>
        <button type="button" class="btn btn-primary btn-sm" :data-testid="`${scope}-strategy-all`" @click="setAll(true)">
          {{ label('strategyAll') }}
        </button>
      </div>
    </div>
  </details>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import Toggle from '@/components/common/Toggle.vue'
import Select from '@/components/common/Select.vue'
import type { CodexFingerprintMode } from '@/utils/accountExtensions'

defineProps<{ scope: 'create' | 'edit' | 'bulk' }>()
const mode = defineModel<CodexFingerprintMode>('mode', { required: true })
const experimental = defineModel<boolean | undefined>('experimental')
const { t } = useI18n()
const label = (key: string) => t(`admin.accounts.openai.${key}`)
const modes = computed(() => [
  { value: 'off', label: label('codexFingerprintOff') },
  { value: 'device', label: label('codexFingerprintDevice') },
  { value: 'session', label: label('codexFingerprintSession') },
  { value: 'full', label: label('codexFingerprintFull') }
])
function setAll(enabled: boolean) {
  mode.value = enabled ? 'full' : 'off'
  experimental.value = enabled
}
</script>
