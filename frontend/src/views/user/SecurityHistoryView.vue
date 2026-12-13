<template>
  <AppLayout>
    <section class="mx-auto min-w-0 max-w-4xl space-y-5" aria-labelledby="security-heading">
      <header class="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 id="security-heading" class="text-xl font-semibold">{{ label('title') }}</h1>
          <p class="mt-1 text-sm text-gray-600 dark:text-dark-300">{{ label('status') }}:
            <strong data-testid="account-security-status">{{ label(status) }}</strong>
          </p>
        </div>
        <div class="flex items-center gap-2">
          <RouterLink to="/tickets" class="btn btn-secondary">{{ label('support') }}</RouterLink>
          <button class="btn btn-secondary" type="button" :disabled="loading" :title="t('common.refresh')" :aria-label="t('common.refresh')" @click="reload">
            <Icon name="refresh" size="sm" />
          </button>
        </div>
      </header>
      <div class="flex flex-wrap border-b border-gray-200 dark:border-dark-700" role="group" :aria-label="label('history')">
        <button v-for="k in kinds" :key="k" class="border-b-2 px-3 py-2 text-sm font-medium"
          :class="k === kind ? 'border-primary-500 text-primary-700 dark:text-primary-300' : 'border-transparent text-gray-600 dark:text-dark-300'"
          :aria-pressed="k === kind" @click="kind = k">{{ label(k) }}</button>
      </div>
      <p v-if="failed" role="alert">{{ label('failed') }} <button class="btn btn-secondary" @click="load">{{ t('common.retry') }}</button></p>
      <p v-else-if="loading" role="status">{{ t('common.loading') }}</p>
      <p v-else-if="!data?.items.length" role="status">{{ label('empty') }}</p>
      <ol v-else class="divide-y divide-gray-200 dark:divide-dark-700">
        <li v-for="(entry, i) in data.items" :key="i" class="grid min-w-0 gap-2 py-3 text-sm sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
          <div>
            <p class="font-semibold">{{ label(entry.type) }}</p>
            <p class="text-gray-600 dark:text-dark-300">{{ label(entry.reason) }}</p>
            <p v-if="entry.account_disabled_at_event">{{ label('impacted') }}</p>
          </div>
          <div class="break-words tabular-nums sm:text-right">
            <time v-if="entry.occurred_at" :datetime="entry.occurred_at">{{ date(entry.occurred_at) }}</time>
            <span v-else>{{ label('unknownStart') }}</span>
            <p v-if="entry.type === 'account_restriction'" class="text-gray-600 dark:text-dark-300">
              <template v-if="entry.released_at">{{ label('released') }}: <time :datetime="entry.released_at">{{ date(entry.released_at) }}</time></template>
              <template v-else>{{ label('noRelease') }}</template>
            </p>
          </div>
        </li>
      </ol>
      <nav v-if="olderPages.length || data?.next_cursor" class="flex items-center justify-end gap-3" :aria-label="label('history')">
        <button class="btn btn-secondary" :disabled="loading || !olderPages.length" :aria-label="label('newer')" :title="label('newer')" @click="newer"><Icon name="chevronLeft" size="sm" /></button>
        <span class="tabular-nums">{{ olderPages.length + 1 }}</span>
        <button class="btn btn-secondary" :disabled="loading || !data?.next_cursor" :aria-label="label('older')" :title="label('older')" @click="older"><Icon name="chevronRight" size="sm" /></button>
      </nav>
    </section>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getUserSecurity, type SecurityKind, type UserSecurityPage } from '@/api/userSecurity'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore } from '@/stores/auth'

const { t, locale } = useI18n()
const auth = useAuthStore()
const label = (key: string) => t(`securityHistory.${key}`)
const date = (value: string) => new Date(value).toLocaleString(locale.value)
const kinds = ['requests', 'account'] as const
const kind = ref<SecurityKind>('requests'), before = ref(''), olderPages = ref<string[]>([])
const data = ref<UserSecurityPage>(), failed = ref(false), loading = ref(false)
const status = computed(() => ['active', 'disabled'].includes(data.value?.account_status ?? '') ? data.value!.account_status : 'unknown')
let pending: AbortController | undefined
async function load() {
  pending?.abort()
  const ctrl = new AbortController()
  pending = ctrl
  data.value = undefined; failed.value = false; loading.value = true
  try {
    const result = await getUserSecurity(kind.value, before.value, ctrl.signal)
    if (!ctrl.signal.aborted) data.value = result
  } catch {
    if (!ctrl.signal.aborted) failed.value = true
  } finally { if (pending === ctrl) loading.value = false }
}
function reload() { before.value = ''; olderPages.value = []; return load() }
function older() {
  if (!data.value?.next_cursor) return
  olderPages.value.push(before.value); before.value = data.value.next_cursor; void load()
}
function newer() { before.value = olderPages.value.pop() ?? ''; void load() }
watch([kind, () => auth.user?.id], () => {
  if (auth.user?.id) void reload()
  else { pending?.abort(); data.value = undefined; olderPages.value = []; before.value = '' }
}, { immediate:true, flush:'sync' })
onBeforeUnmount(() => pending?.abort())
</script>
