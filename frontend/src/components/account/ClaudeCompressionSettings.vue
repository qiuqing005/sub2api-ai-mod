<template>
  <div class="flex flex-wrap items-center justify-between gap-3 border-t border-gray-200 pt-4 dark:border-dark-600">
    <div class="min-w-0 flex-1 basis-56">
      <label class="input-label mb-0" for="claude-gzip-mode">{{ t('admin.accounts.openai.claudeRequestCompression') }}</label>
      <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.openai.claudeCompressionHint') }}</p>
    </div>
    <select id="claude-gzip-mode" v-model="mode" class="input w-full sm:w-52" data-testid="claude-gzip-mode">
      <option value="auto">{{ t('admin.accounts.openai.compressionAuto') }}</option>
      <option value="on">{{ t('admin.accounts.openai.compressionOn') }}</option>
      <option value="off">{{ t('admin.accounts.openai.compressionOff') }}</option>
    </select>
  </div>
</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { ClaudeCompression } from '@/utils/accountExtensions'
const mode = defineModel<ClaudeCompression>({ required: true })
const { t } = useI18n()
</script>
