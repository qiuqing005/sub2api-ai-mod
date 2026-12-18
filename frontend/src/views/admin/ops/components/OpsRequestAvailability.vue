<template>
  <p v-if="loading" role="status" class="py-2 text-xs text-gray-500">{{ t('common.loading') }}</p>
  <p v-else-if="failed" role="status" class="py-2 text-xs">
    {{ t('admin.ops.failedToLoadErrorDetail') }}
    <button type="button" class="ml-2 text-primary-600 dark:text-primary-400" @click="revision++">{{ t('common.retry') }}</button>
  </p>
  <section v-else-if="availability" data-testid="request-availability"
    class="min-w-0 space-y-3 border-t border-gray-200 py-4 text-sm tabular-nums dark:border-dark-700">
    <h3 class="font-semibold">{{ zh ? '账号不可用' : 'No available accounts' }}</h3>
    <div v-for="group in groups" :key="group.title" class="space-y-1.5">
      <h4 class="text-xs text-gray-500 dark:text-gray-400">{{ group.title }}</h4>
      <dl class="grid gap-x-6 gap-y-1.5 [grid-template-columns:repeat(auto-fit,minmax(min(100%,13rem),1fr))]">
        <div v-for="item in group.items" :key="item.name" class="flex min-w-0 justify-between gap-2">
          <dt class="break-words">{{ item.name }}</dt><dd class="font-semibold">{{ item.count }}</dd>
        </div>
      </dl>
      <p v-if="group.stage" class="text-xs text-gray-500 dark:text-gray-400">{{ group.stage }}</p>
    </div>
    <p class="flex flex-wrap items-baseline gap-x-3 gap-y-1">
      <span>{{ zh ? '请求时预计最早恢复' : 'Earliest recovery estimated at request time' }}</span>
      <time v-if="recovery" :datetime="snapshot?.earliest_recovery_at" class="font-semibold">{{ recovery }}</time>
      <span v-else class="font-semibold">{{ zh ? '未知' : 'Unknown' }}</span>
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { opsAPI, type OpsErrorDetail } from '@/api/admin/ops'
import { formatDateTime } from '@/utils/format'
import { cooldownKeys, reasonLabel, type RequestAvailability } from './opsRequestAvailability'

type Detail = OpsErrorDetail & { account_availability?: RequestAvailability }
const props = defineProps<{ detail?: Detail; errorId?: number }>()
const { t, locale } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))
const loaded = shallowRef<RequestAvailability>()
const loading = ref(false)
const failed = ref(false)
const revision = ref(0)

// Only the usage drawer starts with a list row. A full detail never needs a second request.
watch([() => props.errorId, revision], async ([id], _, onCleanup) => {
  loaded.value = undefined
  failed.value = false
  loading.value = false
  if (!id) return
  let current = true
  onCleanup(() => { current = false })
  loading.value = true
  try {
    const d: Detail = await opsAPI.getRequestErrorDetail(id)
    if (current && d.id === id) loaded.value = d.account_availability
  } catch {
    if (current) failed.value = true
  } finally {
    if (current) loading.value = false
  }
}, { immediate: true })

const availability = computed(() => props.detail?.account_availability ?? loaded.value)
const snapshot = computed(() => availability.value?.snapshot)
const recovery = computed(() => {
  const s = snapshot.value
  if (!s?.earliest_recovery_at || s.unknown || !(Date.parse(s.earliest_recovery_at) > Date.parse(s.observed_at))) return ''
  return formatDateTime(s.earliest_recovery_at)
})
const groups = computed(() => {
  const cn = zh.value
  const result: { title: string; items: { name: string; count: number }[]; stage?: string }[] = []
  const selection = availability.value?.selection
  if (selection) {
    const items = [{ name: cn ? '候选账号' : 'Candidates', count: selection.pool }]
    if (selection.eligible) items.push({ name: cn ? '通过初筛' : 'Passed initial filters', count: selection.eligible })
    for (const { reason, count } of selection.filtered ?? []) {
      const name = reasonLabel(reason, cn)
      if (name && count > 0) items.push({ name, count })
    }
    result.push({ title: cn ? '本次调度筛选' : 'Request scheduling', items, stage: reasonLabel(selection.stage ?? '', cn) })
  }
  const s = snapshot.value
  if (s) {
    const items = [
      { name: cn ? '已启用账号' : 'Enabled accounts', count: s.configured },
      { name: cn ? '支持该模型' : 'Model supported', count: s.model_supported }
    ]
    if (s.configured > s.model_supported) {
      items.push({ name: reasonLabel('model_not_supported', cn), count: s.configured - s.model_supported })
    }
    result.push({ title: cn ? '配置池' : 'Configured pool', items })
    const cooldowns = cooldownKeys.flatMap(key => {
      const count = s[key]
      return count ? [{ name: reasonLabel(key, cn), count }] : []
    })
    if (cooldowns.length) result.push({ title: cn ? '支持该模型的账号 · 按最后到期的冷却统计' : 'Model support by last cooldown to expire', items: cooldowns })
  }
  return result
})
</script>
