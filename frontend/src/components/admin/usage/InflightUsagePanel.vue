<template>
  <section class="min-w-0 px-3 py-2 sm:px-4" data-testid="inflight-panel">
    <div class="flex items-center gap-3">
      <span class="h-px flex-1 bg-gray-100 dark:bg-dark-700"></span>
      <button
        :id="`${regionId}-toggle`" type="button" data-testid="inflight-toggle"
        class="inline-flex min-h-9 max-w-full items-center gap-2 rounded-full border px-3 text-xs font-medium transition-colors focus-visible:ring-2 focus-visible:ring-amber-500 motion-reduce:transition-none"
        :class="open
          ? 'border-amber-300 bg-amber-50 text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-300'
          : 'border-gray-200 text-gray-600 hover:border-amber-300 hover:text-amber-700 dark:border-dark-600 dark:text-gray-300'"
        :aria-expanded="open" :aria-controls="regionId" @click="toggle"
      >
        <Icon name="clock" size="sm" class="text-amber-600 dark:text-amber-400" />
        <span class="truncate">{{ t('usage.inflight.title') }}</span>
        <span data-testid="inflight-count" aria-live="polite" aria-atomic="true" class="shrink-0 tabular-nums"
          :class="failed ? 'text-red-600 dark:text-red-400' : 'text-amber-800 dark:text-amber-200'">[{{ countLabel }}]</span>
        <Icon name="chevronDown" size="xs" class="disclosure-arrow" :class="open && 'rotate-180'" />
      </button>
      <span class="h-px flex-1 bg-gray-100 dark:bg-dark-700"></span>
    </div>
    <ExpandablePanel :open="open" @closed="clearRows" :id="regionId" role="region" :aria-labelledby="`${regionId}-toggle`" :aria-busy="loading"
      class="mt-2 overflow-hidden rounded-lg border border-amber-200 text-xs dark:border-amber-800/60">
      <div class="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 bg-amber-50/70 px-2 py-1 dark:bg-amber-950/20 sm:gap-x-4 sm:px-3">
        <span role="status" class="mr-auto tabular-nums" :class="[failed && 'text-red-600 dark:text-red-400', !failed && loaded && 'max-sm:sr-only']">
          {{ status }}
          <span v-if="filtered" class="text-gray-500" :title="t(admin ? 'usage.inflight.scope' : 'usage.inflight.userScope')"> · {{ t('usage.inflight.filtered') }}</span>
        </span>
        <label class="flex cursor-pointer items-center gap-1.5"><input v-model="oldest" type="checkbox" class="accent-amber-600" />{{ t('usage.inflight.longest') }}</label>
        <label class="flex cursor-pointer items-center gap-1.5"><input v-model="auto" type="checkbox" class="accent-amber-600" />{{ t('usage.inflight.auto') }}</label>
        <button type="button" :title="t('common.refresh')" :aria-label="t('common.refresh')" class="p-1.5 hover:text-amber-600" :disabled="loading" @click="load">
          <Icon name="refresh" size="sm" :class="loading && 'motion-safe:animate-spin'" />
        </button>
      </div>
      <div v-if="admin && drainStats" data-testid="drain-stats" class="flex flex-wrap gap-x-4 gap-y-1 border-t border-amber-100 px-3 py-2 text-gray-600 dark:border-amber-900 dark:text-gray-300">
        <span class="font-medium">{{ zh ? '本实例续跑' : 'Continuation on this instance' }}</span>
        <span>{{ zh ? '进行中' : 'Active' }} {{ drainStats.active }}</span>
        <span :title="zh ? '进入计费流程，不保证扣费成功' : 'Entered billing; successful charging is not guaranteed'">{{ zh ? '进入计费' : 'Entered billing' }} {{ drainStats.completed }}</span>
        <span>{{ zh ? '未计费' : 'Unbilled' }} {{ drainStats.unbilled }}</span>
        <span>{{ zh ? '超时' : 'Timed out' }} {{ drainStats.timed_out }}</span>
        <span>{{ zh ? '拒绝' : 'Rejected' }} {{ drainStats.rejected }}</span>
        <span>{{ zh ? '超时' : 'Timeout' }} {{ drainStats.timeout_seconds }}s · {{ zh ? '上限' : 'Limit' }} {{ drainStats.max_concurrent || (zh ? '不限' : 'Unlimited') }}</span>
        <span class="w-full text-gray-500 dark:text-gray-400">{{ zh ? '计数按实例累计；进入计费不保证已扣费成功。' : 'Counts are per instance; entering billing does not guarantee a successful charge.' }}</span>
      </div>
      <div v-if="rows.length" class="max-h-[min(40vh,21rem)] overflow-auto overscroll-contain md:max-h-[min(25vh,16rem)]">
        <ul class="divide-y divide-gray-100 dark:divide-dark-700 md:hidden">
          <li v-for="row in rows" :key="rowKey(row)">
            <details class="disclosure px-3 py-2">
              <summary class="cursor-pointer py-1">
                <strong class="break-all">{{ row.model || unknown }}</strong>
                <span class="float-right ml-1 font-medium tabular-nums">{{ elapsed(row) }}</span>
                <span class="mt-1.5 flex flex-wrap justify-between gap-1 text-gray-500 dark:text-gray-300">
                  <span class="truncate">{{ row.api_key_name || row.group_name || unknown }}</span>
                  <span :class="waitingClass(row)">{{ first(row) }}</span>
                </span>
                <span v-if="admin && row.disconnected_at" class="mt-1 block text-amber-700 dark:text-amber-400">{{ zh ? '断连续跑' : 'Disconnected' }} · {{ disconnected(row) }}</span>
                <span v-if="admin" class="mt-1 block tabular-nums" :class="{ 'text-amber-600': stale(row) }">{{ progress(row) }}</span>
              </summary>
              <dl class="mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5">
                <template v-if="admin">
                  <dt>{{ t('admin.usage.user') }}</dt><dd>{{ row.user_id ? `#${row.user_id}` : unknown }}</dd>
                  <dt>{{ t('usage.inflight.account') }}</dt><dd class="break-all">{{ account(row) }}</dd>
                </template>
                <dt>{{ t('admin.usage.group') }}</dt><dd class="break-all">{{ row.group_name || unknown }}</dd>
                <dt>{{ t('usage.inflight.started') }}</dt><dd>{{ time(row) }} · {{ transport(row) }}</dd>
                <dt>{{ t('usage.inflight.tokens') }}</dt><dd>{{ tokens(row) }}</dd>
                <dt>{{ t('usage.inflight.reserved') }}</dt><dd>{{ reserved(row) }}</dd>
                <dt>ID</dt><dd class="break-all font-mono"><a v-if="admin && inspect" class="underline" :href="connectionHref({request_id: row.request_id})">{{ row.request_id }}</a><span v-else>{{ row.request_id }}</span></dd>
              </dl>
            </details>
          </li>
        </ul>
        <table class="hidden w-full whitespace-nowrap text-left tabular-nums md:table">
          <thead class="sticky top-0 bg-gray-50 text-gray-600 dark:bg-dark-800 dark:text-gray-300"><tr>
            <th v-if="admin" scope="col">{{ t('admin.usage.user') }}</th>
            <th scope="col">{{ t('usage.apiKeyFilter') }}</th>
            <th v-if="admin" scope="col">{{ t('usage.inflight.account') }}</th>
            <th scope="col">{{ t('usage.model') }}</th>
            <th v-if="admin" scope="col">{{ zh ? '当前阶段 · 停留' : 'Stage · elapsed' }}</th>
            <th scope="col">{{ t('usage.inflight.elapsed') }}</th><th scope="col">{{ t('usage.firstToken') }}</th>
            <th scope="col">{{ t('usage.inflight.tokens') }}</th><th scope="col">{{ t('usage.inflight.reserved') }}</th>
            <th scope="col">{{ t('usage.workbench.requestId') }}</th>
          </tr></thead>
          <tbody><tr v-for="row in rows" :key="rowKey(row)" class="border-t border-gray-100 hover:bg-amber-50/40 dark:border-dark-700 dark:hover:bg-dark-700">
            <td v-if="admin">
              <button v-if="row.user_id" type="button" class="text-primary-600 hover:underline dark:text-primary-400" @click="emit('userClick',row.user_id)">#{{ row.user_id }}</button>
              <span v-else>{{ unknown }}</span>
            </td>
            <td class="max-w-36 truncate" :title="row.api_key_name">{{ row.api_key_name || unknown }}<small>{{ row.group_name }}</small></td>
            <td v-if="admin" class="max-w-36 truncate" :title="account(row)">{{ account(row) }}</td>
            <td class="max-w-48 truncate" :title="row.model">{{ row.model || unknown }}<small>{{ transport(row) }}</small></td>
            <td v-if="admin" :class="{ 'text-amber-600': stale(row) }">{{ progress(row) }}</td>
            <td>{{ elapsed(row) }}<small>{{ time(row) }}</small><small v-if="admin && row.disconnected_at">{{ zh ? '断连续跑' : 'Disconnected' }} · {{ disconnected(row) }}</small></td>
            <td><span :class="waitingClass(row)">{{ row.first_token_ms == null ? t('usage.inflight.waiting') : seconds(row.first_token_ms) }}</span></td>
            <td>{{ tokens(row) }}</td><td>{{ reserved(row) }}</td>
            <td class="max-w-40 truncate font-mono" :title="row.request_id">
              <a v-if="admin && inspect" class="text-primary-600 hover:underline dark:text-primary-400" :href="connectionHref({request_id: row.request_id})">{{ row.request_id }}</a>
              <span v-else>{{ row.request_id }}</span>
            </td>
          </tr></tbody>
        </table>
      </div>
      <div v-if="loaded && total === 0" class="flex items-center justify-center gap-2 p-4 text-gray-500" data-testid="inflight-empty">
        <Icon name="checkCircle" size="sm" />{{ t('usage.inflight.empty') }}
      </div>
      <div v-if="pages > 1" class="flex items-center gap-3 border-t border-gray-100 px-3 py-1 dark:border-dark-700">
        <span class="mr-auto tabular-nums">{{ t('usage.inflight.showing', { shown: rows.length, total }) }}</span>
        <button v-if="page === 1 && pageSize < 100" type="button" class="inline-flex items-center gap-1 py-2 font-medium text-amber-700 dark:text-amber-400"
          data-testid="inflight-more" :disabled="loading" @click="more">{{ t('usage.inflight.more') }}<Icon name="chevronDown" size="xs" /></button>
        <template v-else>
          <button type="button" class="p-1.5" :disabled="loading || page <= 1" :aria-label="t('usage.inflight.prev')" @click="move(-1)"><Icon name="chevronLeft" size="sm" /></button>
          <span>{{ page }} / {{ pages }}</span>
          <button type="button" class="p-1.5" :disabled="loading || page >= pages" :aria-label="t('common.next')" @click="move(1)"><Icon name="chevronRight" size="sm" /></button>
        </template>
      </div>
    </ExpandablePanel>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import { connectionHref } from '@/api/traffic'
import Icon from '@/components/icons/Icon.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import type { PaginatedResponse, UsageQueryParams } from '@/types'

interface Row {
  request_id: string; model: string; user_id?: number; account_id?: number; started_at: string; first_token_ms: number | null
  input_tokens: number | null; output_tokens: number | null; reserved_amount?: number
  account_name?: string; api_key_name?: string; group_name?: string; request_type?: string
  disconnected_at?: string
  stage?: string; stage_started_at?: string; updated_at?: string; snapshot_at?: string
}
interface DrainStats { active: number; completed: number; unbilled: number; timed_out: number; rejected: number; timeout_seconds: number; max_concurrent: number }
const props = withDefaults(defineProps<{ admin?: boolean; inspect?: boolean; filters?: UsageQueryParams }>(), { inspect: true })
const emit = defineEmits<{ userClick: [id: number] }>()
const { t, locale } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))
const regionId = `inflight-${useId()}`
const open = ref(false), loading = ref(false), failed = ref(false), loaded = ref(false)
const auto = ref(true), oldest = ref(false), now = ref(Date.now())
const receivedAt = ref(0)
const page = ref(1), pageSize = ref(10), pages = ref(1), total = ref<number | null>(null), rows = ref<Row[]>([])
const drainStats = ref<DrainStats>()
const unknown = computed(() => t('usage.inflight.unknown'))
const countLabel = computed(() => {
  if (failed.value) return zh.value ? '读取失败' : 'Unavailable'
  if (total.value === null) return loading.value ? t('common.loading') : (zh.value ? '未获取' : 'Unknown')
  if (total.value === 0) return zh.value ? '无请求' : 'No requests'
  return zh.value ? `${total.value}条请求` : `${total.value} request${total.value === 1 ? '' : 's'}`
})
const status = computed(() => {
  if (failed.value) return t('usage.inflight.failed')
  if (!loaded.value || total.value === null) return loading.value ? t('common.loading') : unknown.value
  return t('usage.inflight.count', { count: total.value })
})
const liveFilters = computed(() => {
  const f = props.filters ?? {}
  const params: Record<string, number | string> = {}
  if (props.admin && f.user_id) params.user_id = f.user_id
  if (props.admin && f.account_id) params.account_id = f.account_id
  if (f.api_key_id) params.api_key_id = f.api_key_id
  if (f.group_id) params.group_id = f.group_id
  if (f.model) params.model = f.model
  if (f.request_id) params.request_id = f.request_id
  if (f.request_type && ['stream', 'sync', 'ws_v2'].includes(f.request_type)) params.request_type = f.request_type
  return params
})
const filtered = computed(() => Object.keys(liveFilters.value).length > 0)
const seconds = (ms: number) => `${(ms / 1000).toFixed(2)} s`
const rowKey = (row: Row) => `${row.user_id ?? ''}:${row.request_id}`
const stageLabels: Record<string, [string, string]> = {
  receive: ['接收请求', 'Receiving'], parse: ['网关解析', 'Parsing'], schedule: ['调度中', 'Scheduling'],
  queue: ['排队', 'Queued'], prepare: ['准备转发', 'Preparing'], compress: ['请求压缩', 'Compressing'],
  connect: ['连接上游', 'Connecting'], send: ['发送中', 'Sending'], wait: ['等待首字', 'Waiting for output'],
  output: ['输出中', 'Streaming'], drain: ['断连续跑', 'Continuing'], backoff: ['重试退避', 'Backoff']
}
const sampledAt = (row: Row) => row.snapshot_at ? Date.parse(row.snapshot_at) : receivedAt.value
const serverNow = (row: Row) => sampledAt(row) + (now.value - receivedAt.value)
const stale = (row: Row) => serverNow(row) - Date.parse(row.updated_at || row.snapshot_at || '') > 15000
const asOf = (row: Row) => stale(row) ? Date.parse(row.updated_at || '') || sampledAt(row)
  : auto.value ? serverNow(row) : sampledAt(row)
const elapsedMs = (row: Row) => Math.max(0, asOf(row) - Date.parse(row.started_at))
function progress(row: Row) {
  const stage = row.disconnected_at ? 'drain' : row.stage
  const name = (stage && stageLabels[stage]?.[zh.value ? 0 : 1]) || unknown.value
  const since = Date.parse(row.disconnected_at || row.stage_started_at || '')
  const elapsed = asOf(row) - since
  const value = stage && elapsed >= 0 ? ` · ${seconds(elapsed)}` : ''
  if (stale(row)) return name + value + (zh.value ? ' · 快照已过期' : ' · Stale snapshot')
  return name + value + (!auto.value ? (zh.value ? ' · 已暂停' : ' · Paused') : '')
}
const elapsed = (row: Row) => `${Math.floor(elapsedMs(row) / 1000)} s`
const disconnected = (row: Row) => {
  const start = Date.parse(row.disconnected_at || '')
  return Number.isFinite(start) ? `${Math.floor(Math.max(0, asOf(row) - start) / 1000)} s` : unknown.value
}
const time = (row: Row) => new Date(row.started_at).toLocaleTimeString()
const waitingClass = (row: Row) => (row.first_token_ms ?? elapsedMs(row)) >= 10000 ? 'font-semibold text-amber-700 dark:text-amber-400' : ''
const first = (row: Row) => row.first_token_ms == null ? t('usage.inflight.waiting') : `${t('usage.firstToken')} ${seconds(row.first_token_ms)}`
const tokens = (row: Row) => row.input_tokens == null ? unknown.value : `${row.input_tokens} / ${row.output_tokens}`
const reserved = (row: Row) => row.reserved_amount == null ? unknown.value : `$${row.reserved_amount}`
const account = (row: Row) => row.account_name || (row.account_id ? `#${row.account_id}` : unknown.value)
const transport = (row: Row) => row.request_type === 'ws_v2' ? t('usage.ws') : row.request_type === 'stream' ? t('usage.stream') : row.request_type === 'sync' ? t('usage.sync') : ''

let request: AbortController | undefined
let statsRequest: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined
let clock: ReturnType<typeof setInterval> | undefined
let active = false
function startClock() {
  clearInterval(clock)
  if (active && open.value && !document.hidden && rows.value.length && (auto.value || props.admin)) {
    clock = setInterval(() => { now.value = Date.now() }, 1000)
  }
}
function stop() {
  clearTimeout(timer)
  clearInterval(clock)
  request?.abort()
  statsRequest?.abort()
  request = undefined
  statsRequest = undefined
  loading.value = false
}
async function load() {
  if (!active || document.hidden || request) return
  clearTimeout(timer)
  const details = open.value
  const call = new AbortController()
  request = call
  loading.value = true
  if (details && props.admin && !statsRequest) {
    statsRequest = new AbortController()
    void loadDrainStats(statsRequest)
  }
  let retryPage = false
  try {
    const params = details
      ? { ...liveFilters.value, page: page.value, page_size: pageSize.value, sort_order: oldest.value ? 'asc' : 'desc' }
      : { ...liveFilters.value, page: 1, page_size: 1, count_only: true }
    const { data } = await apiClient.get<PaginatedResponse<Row>>(props.admin ? '/admin/usage/inflight' : '/usage/inflight',
      { params, signal: call.signal })
    if (request !== call) return
    if (!Number.isSafeInteger(data.total) || data.total < 0) throw new Error('Invalid inflight total')
    total.value = data.total
    failed.value = false
    if (!details) return
    if (!Array.isArray(data.items) || data.items.length > data.total || !Number.isSafeInteger(data.pages) || data.pages < 0) {
      throw new Error('Invalid inflight page')
    }
    pages.value = Math.max(1, data.pages)
    if (page.value > pages.value) {
      page.value = pages.value
      if (data.total > 0) { retryPage = true; return }
    }
    rows.value = data.items
    receivedAt.value = now.value = Date.now()
    loaded.value = true
  } catch {
    if (request !== call) return
    failed.value = true
    total.value = null
    loaded.value = false
    rows.value = []
    pages.value = 1
  } finally {
    if (request === call) {
      loading.value = false
      request = undefined
      startClock()
      if (retryPage) void load()
      else if (auto.value) timer = setTimeout(load, failed.value ? 15000 : details ? 5000 : 1000)
    }
  }
}
async function loadDrainStats(call: AbortController) {
  try {
    const { data } = await apiClient.get<DrainStats>('/admin/usage/drain-stats', { signal: call.signal })
    if (statsRequest === call && !call.signal.aborted && open.value && props.admin) drainStats.value = data
  } catch {
    if (statsRequest === call && !call.signal.aborted) drainStats.value = undefined
  } finally {
    if (statsRequest === call) statsRequest = undefined
  }
}
function clearRows() {
  loaded.value = false
  page.value = pages.value = 1
  pageSize.value = 10
  rows.value = []
  drainStats.value = undefined
}
function reset() {
  stop()
  clearRows()
  total.value = null
  failed.value = false
  void load()
}
async function toggle() {
  stop()
  open.value = !open.value
  if (!open.value) {
    if (auto.value) void load()
    return
  }
  void load()
  await nextTick()
  if (!active || !open.value) return
  const heading = document.getElementById(`${regionId}-toggle`)
  if (heading && heading.getBoundingClientRect().top > window.innerHeight * 0.55) {
    heading.scrollIntoView({ block: 'start' })
  }
}
// Re-read the expanded window in one snapshot: appending a later page can duplicate live rows.
function more() {
  if (request) return
  pageSize.value = Math.min(100, pageSize.value + 10)
  void load()
}
function move(by: number) {
  if (request) return
  page.value += by
  void load()
}
function visibility() {
  if (document.hidden) { stop(); return }
  now.value = Date.now()
  startClock()
  if (auto.value || (open.value && !loaded.value && !failed.value)) void load()
}
function activate() {
  if (active) return
  active = true
  document.addEventListener('visibilitychange', visibility)
  visibility()
}
function deactivate() {
  active = false
  stop()
  document.removeEventListener('visibilitychange', visibility)
}
watch([() => props.admin, () => JSON.stringify(liveFilters.value), oldest], reset)
watch(auto, enabled => {
  if (enabled) void load()
  else { stop(); startClock() }
})
onMounted(activate)
onActivated(activate)
onDeactivated(deactivate)
onBeforeUnmount(deactivate)
</script>

<style scoped>
button[data-testid="inflight-toggle"] { scroll-margin-top: 4.75rem; }
td, th { padding: .38rem .65rem; }
small { @apply block truncate text-[11px] text-gray-500 dark:text-gray-400; }
</style>
