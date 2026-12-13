<template>
  <div class="border-t border-gray-200 pt-4 dark:border-dark-600" data-account-extension>
    <div class="flex items-center justify-between gap-3">
      <label class="input-label mb-0" :for="bulk ? 'bulk-balance-alert' : 'account-balance-alert'">
        {{ t('admin.accounts.upstreamBilling.alert') }}
      </label>
      <input v-if="bulk" id="bulk-balance-alert" v-model="selected" type="checkbox"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500" />
      <Toggle v-else id="account-balance-alert" :model-value="modelValue.enabled"
        :aria-label="t('admin.accounts.upstreamBilling.alert')" @update:model-value="update({ enabled: $event })" />
    </div>
    <ExpandablePanel v-if="bulk" :open="selected" class="pt-3">
      <label class="flex items-center justify-between gap-2 text-sm">
        {{ t('admin.accounts.upstreamBilling.enabled') }}
        <Toggle :model-value="modelValue.enabled" :aria-label="t('admin.accounts.upstreamBilling.enabled')"
          @update:model-value="update({ enabled: $event })" />
      </label>
    </ExpandablePanel>
    <ExpandablePanel :open="(!bulk || selected) && modelValue.enabled" fieldset class="space-y-3 pt-3">
        <p v-if="!probing" class="text-xs text-amber-700 dark:text-amber-300">{{ t('admin.accounts.upstreamBilling.probeRequired') }}</p>
        <div class="grid grid-cols-2 gap-3 sm:grid-cols-3">
          <label class="col-span-2 min-w-0 text-xs sm:col-span-1">
            {{ t('admin.accounts.upstreamBilling.scope') }}
            <select class="input mt-1" :value="modelValue.scope" @change="update({ scope: ($event.target as HTMLSelectElement).value as BalanceAlert['scope'] })">
              <option v-for="scope in scopes" :key="scope" :value="scope">{{ t(`admin.accounts.upstreamBilling.scope_${scope}`) }}</option>
            </select>
          </label>
          <label class="min-w-0 text-xs">
            {{ t('admin.accounts.upstreamBilling.threshold') }}
            <input v-model.number="threshold" class="input mt-1" type="number" required min="0" max="10000000" step="0.0001" data-testid="balance-threshold" />
          </label>
          <label class="min-w-0 text-xs">
            {{ t('admin.accounts.upstreamBilling.cooldown') }}
            <input v-model.number="cooldown" class="input mt-1" type="number" required min="5" max="10080" step="1" data-testid="balance-cooldown" />
          </label>
        </div>
        <label class="block text-xs">
          {{ t('admin.accounts.upstreamBilling.recipients') }}
          <input v-model="emails" class="input mt-1" type="email" multiple maxlength="1274"
            :placeholder="t('admin.accounts.upstreamBilling.defaultRecipients')" />
        </label>
        <label class="flex items-center gap-2 text-sm">
          <input class="rounded border-gray-300 text-primary-600" type="checkbox" :checked="modelValue.notify_recovery"
            @change="update({ notify_recovery: ($event.target as HTMLInputElement).checked })" />
          {{ t('admin.accounts.upstreamBilling.recovery') }}
        </label>
    </ExpandablePanel>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import type { BalanceAlert } from './upstreamBalanceAlert'

const props = defineProps<{ modelValue: BalanceAlert; bulk?: boolean; probing: boolean }>()
const selected = defineModel<boolean>('selected', { default: false })
const emit = defineEmits<{ 'update:modelValue': [BalanceAlert] }>()
const { t } = useI18n()
const scopes = ['auto', 'wallet', 'key']
const update = (values: Partial<BalanceAlert>) => emit('update:modelValue', { ...props.modelValue, ...values })
const threshold = computed({ get: () => props.modelValue.threshold, set: value => update({ threshold: value }) })
const cooldown = computed({ get: () => props.modelValue.cooldown_minutes, set: value => update({ cooldown_minutes: value }) })
const emails = ref(props.modelValue.custom_emails.join(', '))
watch(emails, value => update({ custom_emails: [...new Set(value.split(',').map(v => v.trim()).filter(Boolean))] }))
</script>
