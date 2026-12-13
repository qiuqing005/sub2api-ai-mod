<template>
  <div class="space-y-3">
    <label class="block">
      <span class="input-label">{{ t('admin.accounts.gemini.generationProtocol') }}</span>
      <select v-model="settings.protocol" class="input" data-testid="gemini-relay-protocol">
        <option value="native">{{ t('admin.accounts.gemini.nativeProtocol') }}</option>
        <option value="chat_completions">Chat Completions</option>
        <option value="responses">Responses</option>
      </select>
    </label>
    <label v-if="settings.protocol !== 'native'" class="block">
      <span class="input-label">{{ t('admin.accounts.gemini.protocolUrl') }}</span>
      <input v-model="settings.urls[settings.protocol]" class="input" type="url" :placeholder="baseUrl"
        :required="isOfficialGeminiBaseUrl(baseUrl)" data-testid="gemini-relay-url" />
    </label>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { isOfficialGeminiBaseUrl } from '@/utils/geminiExplicitCache'
import type { GeminiRelaySettings } from '@/utils/geminiRelay'

defineProps<{ baseUrl: string }>()
const settings = defineModel<GeminiRelaySettings>({ required: true })
const { t } = useI18n()
</script>
