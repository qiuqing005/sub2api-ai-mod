<template>
  <div class="space-y-3 text-xs tabular-nums" data-testid="usage-waterfall">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <span v-if="first == null" class="text-gray-500 dark:text-gray-400">{{ tr('未采集可见首字', 'No recorded visible output') }}</span>
      <div v-else class="inline-flex gap-1 rounded-md bg-gray-100 p-1 dark:bg-dark-700">
        <button v-for="mode in ['first', 'full']" :key="mode" type="button" :data-mode="mode"
          :aria-pressed="(mode === 'full') === full" class="rounded px-3 py-1 aria-pressed:bg-white aria-pressed:shadow-sm dark:aria-pressed:bg-dark-900"
          @click="full = mode === 'full'">{{ mode === 'first' ? label('first') : tr('全程', 'Full') }}</button>
      </div>
      <span v-if="show('major')" data-field="major">
        {{ tr('最长实测阶段', 'Longest measured stage') }} ·
        <strong>{{ major ? `${major.name} ${duration(major.ms)}` : missing }}</strong>
      </span>
    </div>
    <div class="space-y-2">
      <div class="track text-gray-500 dark:text-gray-400">
        <span>{{ tr('阶段', 'Stage') }}</span>
        <div v-if="limit != null" class="flex justify-between text-[11px]">
          <span>0</span><span v-if="limit > 0">{{ duration(limit) }}</span>
        </div>
        <span v-else>{{ missing }}</span>
        <span class="text-right">{{ tr('耗时', 'Duration') }}</span>
      </div>
      <div v-for="(track, index) in tracks" :key="index" class="track" :data-track="track.key">
        <span>{{ track.name }}</span>
        <div class="relative h-2 rounded-sm bg-gray-100 dark:bg-dark-700">
          <div v-if="track.style" class="absolute h-full rounded-sm" :style="track.style" :title="track.range" />
        </div>
        <span class="text-right">{{ track.text }}</span>
      </div>
    </div>
    <p v-if="tracks.some(track => track.ms != null && !track.style)" class="text-gray-500 dark:text-gray-400">
      {{ tr('仅有耗时、缺少时间位置的阶段不绘制区间。', 'Durations without a timeline position have no bar.') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UsageInspectionConnection, UsageStage } from '@/api/admin/usage'
import type { AdminUsageLog } from '@/types'
import { duration } from './usageDisplay'
import { useDisplayLabels } from './usageDisplayLabels'
import { metric } from './usageDisplayRows'

const props = defineProps<{ row: AdminUsageLog; event?: UsageInspectionConnection; fields: string[] }>()
const label = useDisplayLabels()
const { locale } = useI18n()
const tr = (cn: string, en: string) => locale.value.startsWith('zh') ? cn : en
const missing = computed(() => tr('未采集', 'Not recorded'))
const show = (key: string) => props.fields.includes(key)
const valid = (n?: number | null): n is number => n != null && Number.isFinite(n) && n >= 0
const full = ref(false)
const metrics = computed(() => props.event?.connection)
const first = computed(() => valid(metrics.value?.first_visible_ms) ? metrics.value.first_visible_ms : undefined)
const start = computed(() => Date.parse(props.event?.started_at ?? ''))
const total = computed(() => {
  const span = Date.parse(props.event?.finished_at ?? '') - start.value
  return valid(span) ? span : undefined
})
const limit = computed(() => !full.value && first.value != null ? first.value : total.value)
const colors: Record<string, string> = {
  upload: '#4f84cd', parse: '#8c71ce', queue: '#cf6785', retryTime: '#d1703b', compress: '#8c71ce',
  connect: '#368da6', net: '#4a9db5', wait: '#dc922c', outputTime: '#139d8b'
}
interface Track {
  key: string
  name: string
  ms?: number
  text: string
  style?: { left: string; width: string; background: string }
  range?: string
  summary?: boolean
}
const tracks = computed(() => {
  const m = metrics.value
  const list: Track[] = []
  const stages = m?.stages?.filter(s => valid(s.start_ms) && valid(s.end_ms) && s.end_ms >= s.start_ms) ?? []
  function add(key: string, name: string, ms?: number | null, from?: number, summary = false, text?: string) {
    if (!show(key)) return
    const n = valid(ms) ? ms : undefined
    const track: Track = { key, name, ms: n, text: text ?? (n == null ? missing.value : duration(n)), summary }
    const max = limit.value
    if (valid(from) && n != null && max != null) {
      if (from > max) return
      const end = Math.min(max, from + n)
      track.ms = end - from
      track.range = `${duration(from)} → ${duration(end)}`
      if (!text) track.text = duration(track.ms)
      if (max > 0 && end > from) {
        track.style = { left: `${from * 100 / max}%`, width: `${(end - from) * 100 / max}%`, background: colors[key] }
      }
    }
    list.push(track)
  }
  function spans(kind: UsageStage['kind'], key: string, name: string, fallback?: number | null) {
    const found = stages.filter(s => s.kind === kind)
    for (const s of found) {
      const prefix = s.attempt ? `#${s.attempt} · ` : ''
      const reused = s.reused ? `${tr('已复用', 'Reused')} · ${duration(s.end_ms - s.start_ms)}` : undefined
      add(key, prefix + name, s.end_ms - s.start_ms, s.start_ms, false, reused)
    }
    if (!found.length) add(key, name, fallback)
  }
  spans('receive', 'upload', label('upload'), m?.body_read_ms ?? props.row.body_read_ms)
  spans('parse', 'parse', label('parse'), metric(props.row, 'parse'))
  if (stages.some(s => s.kind === 'queue')) spans('queue', 'queue', label('queue'))
  else if (m?.user_wait_ms == null && m?.account_wait_ms == null && metric(props.row, 'queue') != null) {
    add('queue', label('queue'), metric(props.row, 'queue'))
  } else {
    add('queue', tr('用户并发等待', 'User slot wait'), m?.user_wait_ms)
    add('queue', tr('账号并发等待', 'Account slot wait'), m?.account_wait_ms)
  }
  if ((m?.attempts ?? 0) > 1 || props.row.retry_count > 0) {
    const begin = m?.first_attempt_ms
    const last = m?.last_attempt_ms
    const measured = valid(begin) && valid(last) && last >= begin
    add('retryTime', tr('首次至末次发起', 'First to last dispatch'),
      measured ? last - begin : m?.retry_duration_ms ?? props.row.retry_duration_ms, measured ? begin : undefined, true)
  }
  if (m?.retry_wait_ms != null || stages.some(s => s.kind === 'backoff') || props.row.retry_count > 0) {
    spans('backoff', 'retryTime', tr('退避等待', 'Retry backoff'), m?.retry_wait_ms)
  }
  spans('compress', 'compress', label('compress'), metric(props.row, 'compress'))
  spans('connect', 'connect', label('connect'), metric(props.row, 'connect'))
  const connections = stages.filter(s => s.kind === 'connect')
  if (!show('connect')) {
    for (const s of connections.filter(s => s.reused)) {
      add('net', `${s.attempt ? `#${s.attempt} · ` : ''}${label('net')}`, undefined, undefined, false, tr('已复用', 'Reused'))
    }
  }
  for (const kind of ['dns', 'tcp', 'tls'] as const) {
    if (stages.some(s => s.kind === kind) || !connections.length || connections.some(s => !s.reused)) {
      spans(kind, 'net', kind.toUpperCase())
    }
  }
  if (stages.some(s => s.kind === 'wait')) spans('wait', 'wait', tr('发完至响应首字节', 'Sent to first byte'))
  const attempts = m?.retry_attempts ?? (m?.single_attempt ? [m.single_attempt] : props.row.retry_attempts)
  const lastStart = m?.last_attempt_ms ?? (m?.attempts === 1 ? m.first_attempt_ms : undefined)
  if (attempts?.length) {
    attempts.forEach((a, i) => {
      const offset = a.started_at_ms != null ? a.started_at_ms - start.value : undefined
      const from = i === 0 ? m?.first_attempt_ms ?? offset : offset
      add('wait', `#${i + 1} · ${a.status ? tr('发起至响应头', 'Dispatch to headers') : tr('发起至失败', 'Dispatch to failure')}`,
        a.elapsed_ms, from, true)
      if (a.stream_status) add('wait', `#${i + 1} · ${tr('发起至断流', 'Dispatch to stream failure')}`, a.stream_failure_ms, from, true)
    })
  } else if (valid(lastStart) && valid(m?.headers_ms) && m.headers_ms >= lastStart) {
    add('wait', tr('发起至响应头', 'Dispatch to headers'), m.headers_ms - lastStart, lastStart, true)
  } else if (!stages.some(s => s.kind === 'wait')) {
    add('wait', label('wait'), metric(props.row, 'wait'))
  }
  if (valid(m?.first_attempt_ms)) add('wait', tr('首次发起时间', 'First dispatch at'), 0, m.first_attempt_ms, true, `+${duration(m.first_attempt_ms)}`)
  if (valid(m?.headers_ms)) {
    add('wait', tr('末次响应头时间', 'Last headers at'), 0, m.headers_ms, true, `+${duration(m.headers_ms)}`)
    if (first.value != null && first.value >= m.headers_ms) {
      add('wait', tr('响应头至首字', 'Headers to visible output'), first.value - m.headers_ms, m.headers_ms)
    }
  }
  if (full.value || first.value == null) {
    const output = valid(total.value) && first.value != null && total.value >= first.value ? total.value - first.value : undefined
    add('outputTime', tr('首字至结束', 'Visible output to end'), output, first.value)
  }
  return list
})
const major = computed(() => tracks.value.filter(t => !t.summary && t.ms != null && t.ms > 0)
  .sort((a, b) => b.ms! - a.ms!)[0])
</script>

<style scoped>
.track { display: grid; grid-template-columns: minmax(0, 32%) minmax(0, 1fr) minmax(0, 25%); gap: .5rem; align-items: center; overflow-wrap: anywhere; }
</style>
