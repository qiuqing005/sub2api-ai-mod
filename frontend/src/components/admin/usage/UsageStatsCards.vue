<template>
  <div v-if="display" v-show="display.length" class="display-overview">
    <section v-if="totals.length" class="totals" :aria-label="label('stats')">
      <div v-for="k in totals" :key="k" :data-stat="k" class="metric">
        <span class="metric-title"><Icon :name="icons[k]" size="sm" />{{ label(k) }}</span>
        <strong :title="metrics[k].exact">{{ metrics[k].value }}</strong>
        <small v-if="metrics[k].note" :title="metrics[k].detail">{{ metrics[k].note }}</small>
      </div>
    </section>
    <section v-if="resources.length" class="resources" :aria-label="label('resources')">
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <b>{{ label('resources') }}</b>
        <time v-if="sampleTime" class="text-[11px]" :datetime="snapshot?.created_at" :title="sampleTime.toLocaleString()">{{ sampleTime.toLocaleTimeString([], { hour12: false }) }}</time>
        <span v-else>{{ label('missing') }}</span>
        <span v-if="expired" class="text-amber-700 dark:text-amber-400">{{ label('stale') }}</span>
        <label class="relative ml-auto flex items-center gap-1 rounded px-1 py-1 text-primary-600 hover:bg-primary-50 focus-within:ring-2 dark:text-primary-400 dark:hover:bg-dark-700" :title="label('refreshInterval')">
          <Icon name="refresh" size="xs" />{{ interval }}s<Icon name="chevronDown" size="xs" />
          <select :aria-label="label('refreshInterval')" :value="interval" class="absolute inset-0 w-full cursor-pointer opacity-0"
            @change="emit('interval', Number(($event.target as HTMLSelectElement).value))">
            <option v-for="n in snapshotIntervals" :key="n" :value="n">{{ n }}s</option>
          </select>
        </label>
      </div>
      <div v-for="k in resources" :key="k" :data-stat="k" class="resource-row">
        <span>{{ label(k) }}<span v-if="k !== 'cacheDisk'" class="source"> · {{ source(k) }}</span></span>
        <span class="h-1.5 overflow-hidden rounded bg-gray-200 dark:bg-dark-600" aria-hidden="true">
          <span class="meter" :style="{ width: `${Math.max(0, Math.min(100, usage(k) ?? 0))}%` }"></span>
        </span>
        <b v-if="k === 'cacheDisk'" :title="label('diskLegend')">{{ disk }}</b>
        <b v-else>{{ percent(usage(k)) }}</b>
        <small v-if="k === 'memory'" class="col-span-3" :title="label('memoryLegend')">
          <span class="sr-only">{{ label('memoryLegend') }}: </span>{{ capacity }}
        </small>
      </div>
    </section>
  </div>
  <div v-else class="usage-overview grid grid-cols-2 gap-2 lg:grid-cols-4 lg:gap-3">
    <div class="card p-4 flex items-center gap-3">
      <div class="rounded-lg bg-blue-100 p-2 dark:bg-blue-900/30 text-blue-600">
        <Icon name="document" size="md" />
      </div>
      <div>
        <p class="text-xs font-medium text-gray-500">{{ t('usage.totalRequests') }}</p>
        <p class="text-xl font-bold">{{ stats?.total_requests?.toLocaleString() || '0' }}</p>
        <p class="text-xs text-gray-400">{{ t('usage.inSelectedRange') }}</p>
      </div>
    </div>
    <div class="card p-4 flex items-center gap-3">
      <div class="rounded-lg bg-amber-100 p-2 dark:bg-amber-900/30 text-amber-600"><svg class="h-5 w-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="m21 7.5-9-5.25L3 7.5m18 0-9 5.25m9-5.25v9l-9 5.25M3 7.5l9 5.25M3 7.5v9l9 5.25m0-9v9" /></svg></div>
      <div>
        <p class="flex flex-wrap items-center gap-x-2 text-xs font-medium text-gray-500">
          {{ t('usage.totalTokens') }}
          <span v-if="cacheHitRate != null" data-testid="usage-cache-hit" class="text-teal-700 dark:text-teal-400">
            {{ t('usage.workbench.hitRate') }} {{ cacheHitRate }}%
          </span>
        </p>
        <p class="text-xl font-bold">{{ formatTokens(stats?.total_tokens || 0) }}</p>
        <p class="flex flex-wrap items-center gap-x-1 text-xs text-gray-500">
          <span>{{ t('usage.in') }}: {{ formatTokens(stats?.total_input_tokens || 0) }}</span>
          <span>/</span>
          <span>{{ t('usage.out') }}: {{ formatTokens(stats?.total_output_tokens || 0) }}</span>
          <span>/</span>
          <HelpTooltip width-class="w-56">
            <template #trigger>
              <span class="inline-flex cursor-help items-center gap-0.5">
                <span>{{ cacheLabel() }}: {{ formatTokens(stats?.total_cache_tokens || 0) }}</span>
                <svg
                  class="h-3.5 w-3.5 text-gray-400"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    stroke-width="2"
                    d="M13 16h-1v-4h-1m1-4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z"
                  />
                </svg>
              </span>
            </template>
            <span class="mb-2 block font-medium">{{ cacheDetailLabel() }}</span>
            <span class="flex items-center justify-between gap-3 text-gray-300">
              <span>{{ t('usage.cacheCreationTokensLabel') }}</span>
              <span class="tabular-nums">
                {{ formatTokens(stats?.total_cache_creation_tokens || 0) }}
              </span>
            </span>
            <span class="mt-1 flex items-center justify-between gap-3 text-gray-300">
              <span>{{ t('usage.cacheReadTokensLabel') }}</span>
              <span class="tabular-nums">
                {{ formatTokens(stats?.total_cache_read_tokens || 0) }}
              </span>
            </span>
          </HelpTooltip>
        </p>
      </div>
    </div>
    <div class="card p-4 flex items-center gap-3">
      <div class="rounded-lg bg-green-100 p-2 dark:bg-green-900/30 text-green-600">
        <Icon name="dollar" size="md" />
      </div>
      <div class="min-w-0 flex-1">
        <p class="text-xs font-medium text-gray-500">{{ t('usage.totalCost') }}</p>
        <p class="text-xl font-bold text-green-600">
          ${{ (stats?.total_actual_cost || 0).toFixed(4) }}
        </p>
        <p class="text-xs text-gray-400">
          <template v-if="showAccountCost && totalAccountCost != null">
            <span class="text-orange-500">{{ t('usage.accountCost') }} ${{ totalAccountCost.toFixed(4) }}</span>
            <span> · </span>
          </template>
          <span>
            {{ t('usage.standardCost') }}
            <span :class="{ 'line-through': strikeStandardCost }">${{ (stats?.total_cost || 0).toFixed(4) }}</span>
          </span>
        </p>
      </div>
    </div>
    <div class="card p-4 flex items-center gap-3">
      <div class="rounded-lg bg-purple-100 p-2 dark:bg-purple-900/30 text-purple-600">
        <Icon name="clock" size="md" />
      </div>
      <div><p class="text-xs font-medium text-gray-500">{{ t('usage.avgDuration') }}</p><p class="text-xl font-bold">{{ formatDuration(stats?.average_duration_ms || 0) }}</p></div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { duration, hitRate, resource } from './usageDisplay'
import { snapshotIntervals, type Snapshot } from './useUsageDisplaySnapshot'
import { useDisplayLabels } from './usageDisplayLabels'
import { useI18n } from 'vue-i18n'
import type { AdminUsageStatsResponse } from '@/api/admin/usage'
import type { AdminUsageLog, UsageStatsResponse } from '@/types'
import Icon from '@/components/icons/Icon.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'

const props = withDefaults(defineProps<{
  stats: (AdminUsageStatsResponse | UsageStatsResponse) | null
  display?: string[]
  completeRows?: Pick<AdminUsageLog, 'first_token_ms' | 'retry_count'>[]
  snapshot?: Snapshot | null
  interval?: number
  showAccountCost?: boolean
  strikeStandardCost?: boolean
}>(), {
  showAccountCost: true,
  strikeStandardCost: false,
  interval: 1,
})

const emit = defineEmits<{ interval: [seconds: number] }>()
const icons: Record<string, InstanceType<typeof Icon>['$props']['name']> = {
  requests: 'chartBar', tokenSum: 'cube', hit: 'database', spend: 'creditCard', p50: 'bolt', avg: 'clock'
}
const { t } = useI18n()
const label = useDisplayLabels()
const totals = computed(() => props.display?.filter(k => !resource(k)) ?? [])
const resources = computed(() => props.display?.filter(resource) ?? [])
const sampleTime = computed(() => {
  const time = Date.parse(props.snapshot?.created_at ?? '')
  return Number.isFinite(time) ? new Date(time) : null
})
const expired = ref(false)
watch([sampleTime, () => props.interval], ([time, interval], _, cleanup) => {
  const remaining = time ? time.getTime() + Math.max(5000, interval * 3000) - Date.now() : null
  expired.value = remaining != null && remaining <= 0
  if (remaining != null && remaining > 0 && remaining < 2_147_483_647) {
    const timer = window.setTimeout(() => { expired.value = true }, remaining)
    cleanup(() => window.clearTimeout(timer))
  }
}, { immediate: true })
function source(key: string) {
  const value = key === 'cpu' ? props.snapshot?.cpu_source : props.snapshot?.memory_source
  return label(value === 'container' || value === 'cgroup' ? 'container' : value === 'host' ? 'host' : 'ops')
}
function usage(key: string) {
  const s = props.snapshot
  if (key === 'cpu') return s?.cpu_usage_percent
  if (key === 'cacheDisk') {
    const limit = s?.cache_disk_limit_bytes
    return limit && limit > 0 && s.cache_disk_used_bytes != null ? s.cache_disk_used_bytes / limit * 100 : null
  }
  return s?.memory_usage_percent ?? (s?.memory_used_mb != null && s.memory_total_mb && s.memory_total_mb > 0
    ? s.memory_used_mb / s.memory_total_mb * 100 : null)
}
function formatBytes(bytes?: number | null) {
  if (bytes == null || !Number.isFinite(bytes) || bytes < 0) return '-'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 ** 2) return `${+(bytes / 1024).toFixed(1)} KiB`
  if (bytes < 1024 ** 3) return `${+(bytes / 1024 ** 2).toFixed(1)} MiB`
  return `${+(bytes / 1024 ** 3).toFixed(2)} GiB`
}
const capacity = computed(() => {
  const s = props.snapshot
  const container = s?.container_memory_mb
  const gib = (mb?: number | null) => mb == null ? '-' : +(mb / 1024).toFixed(2)
  return `${formatBytes(container == null ? null : container * 1024 ** 2)} / ${gib(s?.memory_used_mb)} / ${gib(s?.memory_total_mb)} GiB`
})
const disk = computed(() => `${formatBytes(props.snapshot?.cache_disk_used_bytes)} / ${formatBytes(props.snapshot?.cache_disk_limit_bytes)}`)
const percent = (n?: number | null) => n == null || !Number.isFinite(n) ? '-' : `${n.toFixed(1)}%`
const count = (n?: number | null) => n?.toLocaleString('en-US') ?? '-'
const money = (n?: number | null) => n != null ? `$${n.toFixed(4)}` : '-'
// Older stats responses lack these aggregates. Never substitute a partial page.
const fallback = computed(() => {
  const rows = props.completeRows
  if (!rows || rows.length !== props.stats?.total_requests) return {}
  const times = rows.map(r => r.first_token_ms).filter((n): n is number => n != null && Number.isFinite(n)).sort((a, b) => a - b)
  const middle = Math.floor(times.length / 2)
  const p50 = !times.length ? null : times.length % 2 ? times[middle] : (times[middle - 1] + times[middle]) / 2
  const retries = rows.every(row => Number.isFinite(row.retry_count)) ? rows.reduce((n, row) => n + row.retry_count, 0) : null
  return { p50, retries }
})
const shortCount = (n?: number | null) => n == null ? '-' : n < 10000 ? count(n) : formatTokens(n).replace(/\.00(?=[KMB])/, '')
const metrics = computed<Record<string, { value: string; note?: string; exact?: string; detail?: string }>>(() => {
  const s = props.stats as (AdminUsageStatsResponse & {
    total_retries?: number; total_retry_count?: number; first_token_p50_ms?: number; ttft_p50_ms?: number
  }) | null
  return {
    requests: { value: count(s?.total_requests), note: `${label('retry')} ${count(s?.total_retries ?? s?.total_retry_count ?? fallback.value.retries)}` },
    tokenSum: { value: shortCount(s?.total_tokens), exact: count(s?.total_tokens),
      note: `${label('in')} ${shortCount(s?.total_input_tokens)} · ${label('out')} ${shortCount(s?.total_output_tokens)}`,
      detail: `${label('in')} ${count(s?.total_input_tokens)} · ${label('out')} ${count(s?.total_output_tokens)}` },
    hit: { value: cacheHitRate.value == null ? '-' : `${cacheHitRate.value}%`,
      note: `${label('read')} ${shortCount(s?.total_cache_read_tokens)} · ${label('write')} ${shortCount(s?.total_cache_creation_tokens)}`,
      detail: `${label('read')} ${count(s?.total_cache_read_tokens)} · ${label('write')} ${count(s?.total_cache_creation_tokens)}` },
    spend: { value: money(s?.total_actual_cost), note: props.showAccountCost ? `${label('accountCost')} ${money(s?.total_account_cost)}` : undefined },
    p50: { value: duration(s?.first_token_p50_ms ?? s?.ttft_p50_ms ?? fallback.value.p50) },
    avg: { value: duration(s?.average_duration_ms) },
  }
})

const totalAccountCost = computed(() => {
  const stats = props.stats as (AdminUsageStatsResponse & { total_account_cost?: number }) | null
  return stats?.total_account_cost ?? null
})
const showAccountCost = computed(() => props.showAccountCost)
const strikeStandardCost = computed(() => props.strikeStandardCost)
const cacheHitRate = computed(() => {
  const stats = props.stats
  return hitRate(stats?.total_cache_read_tokens, stats?.total_input_tokens, stats?.total_cache_creation_tokens)?.toFixed(1) ?? null
})

const formatDuration = (ms: number) =>
  ms < 1000 ? `${ms.toFixed(0)}ms` : `${(ms / 1000).toFixed(2)}s`

const formatTokens = (value: number) => {
  if (value >= 1e9) return (value / 1e9).toFixed(2) + 'B'
  if (value >= 1e6) return (value / 1e6).toFixed(2) + 'M'
  if (value >= 1e3) return (value / 1e3).toFixed(2) + 'K'
  return value.toLocaleString()
}

const cacheLabel = () => t('usage.cacheTotal')
const cacheDetailLabel = () => t('usage.cacheBreakdown')
</script>

<style scoped>
.display-overview {
  @apply flex flex-wrap items-stretch border-y border-gray-200 bg-white text-xs text-gray-600 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-300;
  font-variant-numeric: tabular-nums;
  container-type: inline-size;
}
.totals { @apply grid content-center gap-y-3 py-4; flex: 4 1 530px; grid-template-columns: repeat(auto-fit, minmax(116px, 1fr)); }
.metric { @apply min-w-0 px-3; overflow-wrap: anywhere; }
.metric + .metric { @apply border-l border-gray-100 dark:border-dark-700; }
.metric-title { @apply flex items-center gap-1.5 font-medium; }
.metric-title :deep(svg) { @apply shrink-0 text-sky-600 dark:text-sky-400; }
[data-stat=hit] .metric-title :deep(svg), [data-stat=hit] strong { @apply text-teal-600 dark:text-teal-400; }
[data-stat=spend] .metric-title :deep(svg) { @apply text-amber-600 dark:text-amber-400; }
[data-stat=p50] .metric-title :deep(svg), [data-stat=avg] .metric-title :deep(svg) { @apply text-indigo-500 dark:text-indigo-400; }
.totals strong { @apply my-1.5 block text-xl font-semibold leading-6; }
.totals .metric:not([data-stat=hit]) strong, .resources b { @apply text-gray-900 dark:text-gray-100; }
.display-overview small, .source { @apply text-[11px] text-gray-500 dark:text-gray-400; }
.metric small { text-wrap: balance; }
.resources { @apply grid content-center gap-1.5 bg-gray-50 px-4 py-2.5 dark:bg-dark-900/50; flex: 1 1 306px; min-width: 0; }
.resource-row { @apply grid items-center gap-x-2; grid-template-columns: auto minmax(16px,1fr) auto; }
.resource-row small { @apply text-right; }
.meter { @apply block h-full rounded bg-sky-500 motion-safe:transition-[width]; }
[data-stat=cpu] .meter { @apply bg-teal-500; }
[data-stat=cacheDisk] .meter { @apply bg-amber-500; }
@container (max-width: 1070px) {
  .totals { grid-template-columns: repeat(3, minmax(0, 1fr)); }
  .metric:nth-child(3n+1) { border-left: 0; }
}
@container (max-width: 520px) {
  .totals { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .metric:nth-child(odd) { border-left: 0; }
  .metric:nth-child(even) { border-left-width: 1px; }
  .totals strong { font-size: 17px; }
  .resources { @apply px-3; }
}
.usage-overview > .card { @apply min-w-0 gap-2 rounded-lg px-3 py-2.5; }
.usage-overview > .card > div:last-child { @apply min-w-0 break-words; }
@media (max-width: 639px) {
  .usage-overview > .card > div:first-child { display: none; }
  .usage-overview .text-xl { @apply text-base; }
  .usage-overview > .card { @apply px-2.5 py-2; }
}
</style>
