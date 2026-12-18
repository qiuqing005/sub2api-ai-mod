<template>
  <component :is="embedded ? 'div' : BaseDialog" v-bind="embedded ? {} : { show: true, title: row.model, width: 'wide' }"
    @close="emit('close')">
    <article class="inspection min-w-0 text-sm text-gray-800 dark:text-gray-200" :class="{ 'px-4 sm:px-5': embedded }">
      <header class="space-y-1 pb-3" :class="{ 'pt-4': embedded }">
        <h3 v-if="embedded" class="font-semibold">{{ row.model }}</h3>
        <div class="flex items-center gap-2 font-mono text-xs text-gray-500 dark:text-gray-400">
          <span>{{ row.request_id }}</span>
          <button v-if="row.request_id" type="button" class="shrink-0 p-1 hover:text-primary-600" :title="t('keys.copyToClipboard')"
            :aria-label="t('keys.copyToClipboard')" @click="copyId"><Icon :name="copied ? 'check' : 'copy'" size="sm" /></button>
        </div>
      </header>
      <nav v-if="!embedded" class="mb-2 flex flex-wrap gap-x-4 border-b dark:border-dark-700">
        <button v-for="option in tabs" :key="option.id" type="button" class="border-b-2 py-2 text-sm"
          :class="tab === option.id ? 'border-primary-500 text-primary-600' : 'border-transparent'"
          :aria-pressed="tab === option.id" @click="tab = option.id">{{ option.label }}</button>
      </nav>
      <p v-for="q in pending" :key="q.name" class="py-2 text-xs" role="status">
        {{ q.name }} · {{ q.error || t('common.loading') }}
        <button v-if="q.error" type="button" class="ml-2 text-primary-600 dark:text-primary-400" @click="q.retry">{{ t('common.retry') }}</button>
      </p>
      <section v-for="block in blocks" :key="block.id" :data-module="block.id"
        class="space-y-3 border-t border-gray-200 py-4 dark:border-dark-700">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h4 class="font-semibold">{{ label(block.id) }}</h4>
          <button v-if="embedded && block.id === 'timing'" class="text-xs text-primary-600 dark:text-primary-400"
            type="button" :aria-expanded="compare" @click="compare = !compare">{{ tr('对比最近请求', 'Compare recent requests') }}</button>
        </div>
        <UsageTimingWaterfall v-if="block.id === 'timing'" :key="row.id" :row="row" :fields="block.fields" :event="event" />
        <UsageRetryDetails v-else-if="block.id === 'attempts'" :row="retryRow" :fields="block.fields" :last-first-ms="event?.connection?.last_first_ms" />
        <template v-else>
          <dl v-if="block.pairs.length" class="pairs grid grid-cols-2 gap-x-4 gap-y-3 tabular-nums">
            <div v-for="key in block.pairs" :key="key" :data-field="key"
              :class="{ 'col-span-2': ['endpoint', 'agent', 'detail', 'upstream', 'settled'].includes(key) }">
              <dt class="text-xs text-gray-500 dark:text-gray-400">{{ label(key === 'first' ? 'visibleFirst' : key) }}</dt>
              <dd class="mt-1" :class="[block.id === 'focus' && 'text-base font-semibold', health(key)]">
                {{ value(key) }}
                <div v-if="key === 'settled' && event?.settlement" class="mt-1 text-xs">
                  <span v-if="event.settlement.balance_usd != null">{{ tr('账本余额扣款', 'Balance charged') }} ${{ event.settlement.balance_usd }}</span>
                  <span v-if="event.settlement.subscription_usd != null" class="ml-2">{{ tr('订阅用量', 'Subscription usage') }} ${{ event.settlement.subscription_usd }}</span>
                </div>
              </dd>
            </div>
          </dl>
          <UsageCacheDiagnosis v-if="block.id === 'cache' && diagnosis" :diagnosis="diagnosis" :fields="block.fields" />
          <div v-if="block.id === 'transport' && identity.length" data-testid="usage-identity" class="space-y-2 text-xs">
            <h5 class="font-medium">{{ tr('最后一次尝试实测', 'Observed on the last attempt') }}</h5>
            <dl class="flex flex-wrap gap-x-5 gap-y-2">
              <div v-for="[title, text] in identity" :key="title">
                <dt class="text-gray-500 dark:text-gray-400">{{ title }}</dt><dd class="mt-1">{{ text }}</dd>
              </div>
            </dl>
          </div>
        </template>
      </section>
      <section v-if="showPeers && peers" class="py-3">
        <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">{{ tr('同分组、同请求模型、同请求类型 · 此前 24 小时', 'Same group, requested model and request type · preceding 24 hours') }}</p>
        <p v-if="!peers.length" role="status">{{ tr('没有匹配的历史请求', 'No matching earlier requests') }}</p>
        <table v-else class="w-full table-fixed text-left text-xs tabular-nums">
          <thead><tr><th>{{ t('usage.time') }}</th><th>{{ t('usage.firstToken') }}</th><th>{{ t('usage.retryCount') }}</th><th>{{ t('usage.retryDuration') }}</th></tr></thead>
          <tbody><tr v-for="peer in peers" :key="peer.id" class="border-t dark:border-dark-700">
            <td class="py-1">{{ formatDateTime(peer.created_at) }}</td><td>{{ duration(peer.first_token_ms) }}</td>
            <td>{{ peer.retry_count ?? '-' }}</td><td>{{ duration(peer.retry_duration_ms) }}</td>
          </tr></tbody>
        </table>
      </section>
    </article>
  </component>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { cacheDiagnosis, recentPeers, usageConnection } from '@/api/admin/usage'
import type { AdminUsageLog } from '@/types'
import { formatDateTime } from '@/utils/format'
import { getBillingModeLabel, getDisplayBillingMode } from '@/utils/billingMode'
import { durationSeverity, firstTokenSeverity, LATENCY_TEXT_CLASSES } from '@/utils/latencyHealth'
import { duration, fieldGroups, preset, type Display } from './usageDisplay'
import { cellValue } from './usageDisplayRows'
import { useDisplayLabels } from './usageDisplayLabels'
import UsageCacheDiagnosis from './UsageCacheDiagnosis.vue'
import UsageRetryDetails from './UsageRetryDetails.vue'
import UsageTimingWaterfall from './UsageTimingWaterfall.vue'

type Tab = 'timing' | 'peers' | 'cache'
const props = withDefaults(defineProps<{ row: AdminUsageLog; initialTab?: Tab; display?: Display; embedded?: boolean }>(), { initialTab: 'timing' })
const emit = defineEmits<{ close: [] }>()
const { locale, t } = useI18n()
const label = useDisplayLabels()
const tr = (cn: string, en: string) => locale.value.startsWith('zh') ? cn : en
const tab = ref<Tab>(props.initialTab)
const compare = ref(props.initialTab === 'peers')
const copied = ref(false)
async function copyId() {
  const id = props.row.request_id
  try {
    await navigator.clipboard.writeText(id)
    if (id === props.row.request_id) copied.value = true
  } catch { copied.value = false }
}
watch([() => props.row.id, () => props.initialTab], () => {
  tab.value = props.initialTab
  compare.value = props.initialTab === 'peers'
  copied.value = false
})
const defaults = preset('report')
const groups = fieldGroups('report')
const sections = computed(() => {
  const { order, fields } = props.display ?? defaults
  return [...new Set(order)].flatMap(id => {
    const keys = groups.find(g => g.id === id)?.fields.filter(key => fields.includes(key)) ?? []
    return keys.length ? [{ id, fields: keys, pairs: keys.filter(k => k !== 'trend' && k !== 'delta') }] : []
  })
})
const tabs = computed<{id: Tab; label: string}[]>(() => [
  { id: 'timing', label: tr('分段耗时', 'Timing details') },
  { id: 'peers', label: tr('对比最近请求', 'Compare recent requests') },
  { id: 'cache', label: tr('缓存诊断', 'Cache diagnosis') }
].filter(item => sections.value.some(s => item.id === 'timing' ? s.id !== 'cache' : s.id === (item.id === 'peers' ? 'timing' : 'cache'))) as {id: Tab; label: string}[])
const activeTab = computed(() => tabs.value.find(item => item.id === tab.value)?.id ?? tabs.value[0]?.id)
const blocks = computed(() => props.embedded ? sections.value : sections.value.filter(s =>
  activeTab.value !== 'peers' && (activeTab.value === 'cache') === (s.id === 'cache')))
const showPeers = computed(() => props.embedded ? compare.value && blocks.value.some(s => s.id === 'timing') : activeTab.value === 'peers')
const needsConnection = computed(() => blocks.value.some(block =>
  ['timing', 'transport'].includes(block.id) || block.fields.some(k => ['first', 'attempts', 'route', 'drain', 'settled', 'detail'].includes(k))))
const needsCache = computed(() => blocks.value.some(b => b.id === 'cache' && b.fields.some(k => k === 'trend' || k === 'delta')))

// Watch primitive dependencies so reordering sections does not restart requests.
function query<T>(name: string, enabled: () => boolean, load: (id: number, signal: AbortSignal) => Promise<T>) {
  const data = shallowRef<T>()
  const revision = ref(0)
  const loading = ref(false)
  const error = ref('')
  watch([() => props.row.id, enabled, revision], async ([id, active], _, onCleanup) => {
    data.value = undefined
    error.value = ''
    loading.value = false
    if (!active || !Number.isSafeInteger(id) || id <= 0) return
    const call = new AbortController()
    onCleanup(() => call.abort())
    loading.value = true
    try {
      const result = await load(id, call.signal)
      if (!call.signal.aborted) data.value = result
    } catch (e) {
      if (call.signal.aborted) return
      const err = e as { status?: number; response?: { status?: number } }
      const status = err?.status ?? err?.response?.status
      if (name === 'timing' && status === 404) return
      error.value = status === 409 ? tr('有多个相同请求标识的连接，请在流量明细中选择。', 'Multiple connections match. Choose an event in traffic details.')
        : tr('读取失败', 'Could not load details')
    } finally {
      if (!call.signal.aborted) loading.value = false
    }
  }, { immediate: true })
  const state = computed(() => loading.value || error.value
    ? { name: name === 'peers' ? tr('最近请求', 'Recent requests') : label(name), error: error.value, retry: () => revision.value++ } : null)
  return { data, state }
}
const { data: event, state: connectionState } = query('timing', () => needsConnection.value, usageConnection)
const { data: diagnosis, state: cacheState } = query('cache', () => needsCache.value, cacheDiagnosis)
const { data: peers, state: peersState } = query('peers', () => showPeers.value, recentPeers)
const pending = computed(() => [connectionState.value, cacheState.value, peersState.value].filter(q => q != null))
const retryRow = computed(() => {
  const m = event.value?.connection
  const attempts = m?.retry_attempts ?? (m?.single_attempt ? [m.single_attempt] : props.row.retry_attempts)
  return {
    retry_count: m?.attempts != null && m.attempts > 0 ? m.attempts - 1 : props.row.retry_count,
    retry_attempts: attempts?.map((attempt, i) => {
      const account = m?.attempt_accounts?.[i + 1]
      return account ? { ...attempt, account_id: account } : attempt
    }),
    retry_duration_ms: m?.retry_duration_ms ?? props.row.retry_duration_ms
  }
})
const identity = computed(() => {
  const obs = event.value?.connection?.identity
  if (!obs) return []
  const rows: [string, string][] = []
  function add(title: string, code: string | undefined, names: Record<string, string>) {
    if (code && Object.prototype.hasOwnProperty.call(names, code)) rows.push([title, names[code]])
  }
  add(tr('传输', 'Transport'), obs.transport, { http: 'HTTP', ws: 'WebSocket', compact: 'Compact' })
  add(tr('连接指纹', 'Profile'), obs.profile, { browser: tr('浏览器', 'Browser'), account_tls: tr('账号 TLS', 'Account TLS'), standard: tr('标准', 'Standard') })
  add(tr('会话', 'Session'), obs.session, { reused: tr('已复用', 'Reused'), new: tr('新建', 'New'), missing_key: tr('缺少密钥', 'Missing key'), missing_session: tr('缺少会话', 'Missing session'), disabled: tr('已禁用', 'Disabled') })
  add(tr('Codex 模式', 'Codex mode'), obs.codex_mode, { off: tr('关闭', 'Off'), device: tr('设备', 'Device'), session: tr('会话', 'Session'), full: tr('完整', 'Full') })
  if (obs.experimental != null) rows.push([tr('klno 配置', 'klno setting'), obs.experimental ? tr('开启', 'On') : tr('关闭', 'Off')])
  return rows
})
const first = computed(() => event.value?.connection?.first_visible_ms)
function health(key: string) {
  if (key === 'first' && first.value != null) return LATENCY_TEXT_CLASSES[firstTokenSeverity(first.value)]
  if (key === 'total' && props.row.duration_ms != null) return LATENCY_TEXT_CLASSES[durationSeverity(props.row.duration_ms)]
}
function value(key: string) {
  const row = props.row
  const m = event.value?.connection
  const transport = m?.transport
  const missing = label('missing')
  const id = (n?: number | null) => n ? `#${n}` : missing
  const mode = getDisplayBillingMode(row)
  switch (key) {
    case 'first': return first.value == null ? missing : duration(first.value)
    case 'at': return row.created_at ? formatDateTime(row.created_at) : missing
    case 'user': return row.user?.email || id(row.user_id)
    case 'username': return row.user?.username || missing
    case 'account': return row.account?.name || id(row.account_id)
    case 'keyName': return row.api_key?.name || missing
    case 'group': return row.group?.name || id(row.group_id)
    case 'endpoint': return row.inbound_endpoint || event.value?.endpoint || missing
    case 'effort': return row.reasoning_effort || missing
    case 'type': return row.request_type || missing
    case 'ip': return row.ip_address || missing
    case 'agent': return row.user_agent || missing
    case 'routeGateway': return row.route_gateway || missing
    case 'upstream': return row.upstream_request_id || missing
    case 'detail': return event.value?.outcome && event.value.outcome !== 'completed' ? event.value.outcome : missing
    case 'billing': return mode ? getBillingModeLabel(mode, t) : missing
    case 'drain': return m?.drain ? ({
      submitted: tr('已提交计费', 'Submitted for billing'), unbilled: tr('未提交计费', 'Not submitted'),
      timed_out: tr('续跑超时', 'Timed out'), rejected: tr('续跑被拒绝', 'Rejected'),
      pending: tr('续跑结果待确认', 'Outcome pending'), not_triggered: tr('未触发', 'Not triggered')
    }[m.drain] ?? missing) : missing
    case 'settled': return ({
      full: tr('完整入账', 'Fully charged'), partial: tr('部分计费', 'Partially charged'),
      unbilled: tr('未计费', 'Unbilled'), pending: tr('待核对', 'Pending verification')
    })[event.value?.settlement?.status ?? 'pending']
    case 'encoding': {
      const compression = m?.identity?.compression
      if (compression) return `${compression === 'none' ? tr('未压缩', 'None') : compression} · ${tr('末次实测', 'Last attempt')}`
      break
    }
    case 'tokens': case 'inTokens': case 'rate':
      if (row.cache_creation_tokens == null) return missing
  }
  const displayRow = transport ? {
    ...row, original_bytes: transport.raw_bytes, compressed_bytes: transport.wire_bytes,
    compression_encoding: transport.encoding, segmented: transport.segmented, rust_hit: transport.rust
  } : row
  const text = cellValue(displayRow, key)
  if (typeof text === 'boolean') return text ? tr('命中', 'Used') : tr('未命中', 'Not used')
  return text === '-' || text === '—' ? missing : text
}
</script>

<style scoped>
.inspection { overflow-wrap: anywhere; container-type: inline-size; }
@container (min-width: 28rem) {
  [data-module="focus"] .pairs { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
</style>
