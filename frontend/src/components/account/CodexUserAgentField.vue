<template>
  <div class="space-y-2">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <label for="edit-codex-device" class="input-label mb-0">{{ t('admin.accounts.openai.codexUserAgent') }}</label>
      <select id="edit-codex-device" class="input w-full sm:w-56" :value="selection"
        data-testid="edit-codex-device" @change="choose(($event.target as HTMLSelectElement).value)">
        <option value="default">{{ t('admin.accounts.editor.inherit') }}</option>
        <option v-for="device in devices" :key="device.id" :value="device.id">{{ device.label }}</option>
        <option value="custom">{{ t('admin.accounts.editor.custom') }}</option>
      </select>
    </div>
    <input ref="input" v-model="value" type="text" class="input font-mono text-xs"
      data-testid="edit-codex-user-agent-input" :aria-label="t('admin.accounts.openai.codexUserAgent')"
      :placeholder="t('admin.accounts.openai.codexUserAgentPlaceholder')" @input="manual = true" />
    <p class="input-hint">{{ t('admin.accounts.editor.uaVersion') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { devices, selectedDevice } from './codexUserAgentPresets'

const value = defineModel<string>({ required: true })
const { t } = useI18n()
const input = ref<HTMLInputElement>()
const manual = ref(false)
const selection = computed(() => manual.value ? 'custom' : selectedDevice(value.value))

function choose(id: string) {
  manual.value = id === 'custom'
  if (manual.value) {
    nextTick(() => input.value?.select())
    return
  }
  const preset = devices.find(device => device.id === id)
  if (!preset) {
    value.value = ''
    return
  }
  // Use the same fallback as codexCLIVersion. The gateway supplies the effective version.
  const prefix = value.value.trim().match(/^codex_cli_rs\/[\d.]+(?:-[\w.]+)? /)?.[0] ?? 'codex_cli_rs/0.146.0 '
  value.value = prefix + preset.suffix
}
</script>
