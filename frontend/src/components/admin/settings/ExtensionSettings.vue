<template>
  <div class="space-y-5" role="tabpanel" aria-labelledby="settings-tab-extensions">
    <section v-for="group in groups" :key="group.key" class="card overflow-hidden">
      <div class="flex items-center gap-2 border-b border-gray-100 px-5 py-3 dark:border-dark-700">
        <Icon :name="group.icon" size="sm" class="text-primary-600 dark:text-primary-400" />
        <h3 class="font-medium text-gray-900 dark:text-white">{{ t(`admin.settings.extensions.${group.key}`) }}</h3>
      </div>
      <div class="divide-y divide-gray-100 px-5 dark:divide-dark-700">
        <div v-for="id in group.items" :key="id" class="flex items-center justify-between gap-4 py-3">
          <div class="min-w-0">
            <label :for="`extension-${id}`" class="text-sm font-medium text-gray-800 dark:text-gray-100">
              {{ t(`admin.settings.extensions.${id}`) }}
            </label>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ t(`admin.settings.extensions.${id}_hint`) }}</p>
          </div>
          <Toggle :id="`extension-${id}`" :data-testid="`extension-${id}`" :model-value="flags[id]"
            :disabled="id === 'browser_identity_cross_channel_default' && !flags.browser_identity_enabled"
            class="disabled:cursor-not-allowed disabled:opacity-50"
            :aria-label="t(`admin.settings.extensions.${id}`)" @update:model-value="flags = { ...flags, [id]: $event }" />
        </div>
        <slot :name="group.key" />
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import Toggle from '@/components/common/Toggle.vue'
import type { ExtensionFlags } from '@/composables/useAdminExtensions'

const flags = defineModel<ExtensionFlags>({ required: true })
const { t } = useI18n()
const groups = [
  { key: 'accounts', icon: 'user', items: ['browser_identity_enabled', 'browser_identity_cross_channel_default', 'codex_strategy_enabled', 'antigravity_identity_enabled'] },
  { key: 'gateway', icon: 'server', items: ['codex_zstd_enabled', 'claude_gzip_enabled'] },
  { key: 'memory', icon: 'server', items: [
    'smart_resources_enabled', 'rust_core_enabled',
    'responses_segmented_json_enabled', 'responses_segmented_zstd_enabled', 'responses_tool_memory_enabled',
    'stream_body_zstd_enabled', 'stream_body_disk_enabled', 'usage_export_disk_enabled'
  ] },
  { key: 'usage', icon: 'document', items: ['usage_inflight_enabled', 'usage_inspection_enabled'] }
] as const
</script>
