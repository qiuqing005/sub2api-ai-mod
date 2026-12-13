<template>
  <div
    v-if="props.visible"
    :class="props.inline ? 'min-w-0' : 'rounded-lg border border-gray-200 p-4 dark:border-dark-600'"
    data-testid="account-tls-settings"
  >
    <div v-if="props.inline" class="text-xs text-gray-600 dark:text-gray-300">
      {{ t('admin.accounts.quotaControl.tlsFingerprint.label') }}
    </div>
    <div class="flex items-center justify-between gap-3" :class="{ 'mt-1 min-h-10': props.inline }">
      <div v-if="!props.inline">
        <label class="input-label mb-0">{{ t('admin.accounts.quotaControl.tlsFingerprint.label') }}</label>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.quotaControl.tlsFingerprint.hint') }}
        </p>
      </div>
      <span v-else-if="props.enabled" class="min-w-0 break-words text-xs" data-testid="account-tls-profile">
        {{ ownedProfile?.name || t('admin.accounts.quotaControl.tlsFingerprint.autoProfile') }}
      </span>
      <span v-else class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.quotaControl.tlsFingerprint.hint') }}</span>
      <Toggle
        data-testid="account-tls-toggle"
        :model-value="props.enabled"
        :aria-label="t('admin.accounts.quotaControl.tlsFingerprint.label')"
        @update:model-value="emit('update:enabled', $event)"
      />
    </div>

    <div v-if="props.enabled && !props.inline" class="mt-3">
      <p class="text-sm text-gray-700 dark:text-gray-300" data-testid="account-tls-profile">
        {{ ownedProfile?.name || t('admin.accounts.quotaControl.tlsFingerprint.autoProfile') }}
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'
import type { TLSFingerprintProfile } from '@/utils/accountTLS'

const props = withDefaults(defineProps<{
  visible?: boolean
  inline?: boolean
  enabled: boolean
  profileId: number | null
  profiles: TLSFingerprintProfile[]
}>(), {
  visible: true
})

const emit = defineEmits<{
  'update:enabled': [value: boolean]
  'update:profileId': [value: number | null]
}>()

const { t } = useI18n()

const ownedProfile = computed(() => props.profiles.find(profile => profile.id === props.profileId && profile.owner_account_id))
</script>
