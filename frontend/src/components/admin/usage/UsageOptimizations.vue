<template>
  <button type="button" data-testid="optimization-stats" class="btn btn-secondary" :title="title" @click="load">
    <Icon name="cpu" size="sm" /><span class="max-sm:sr-only">{{ title }}</span>
  </button>
  <BaseDialog :show="open" :title="title" width="extra-wide" @close="close">
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <div class="flex flex-wrap gap-1 rounded-lg bg-gray-100 p-1 dark:bg-dark-700">
        <button v-for="(name, key) in names" :key="key" type="button" class="rounded-md px-3 py-1 text-sm"
          :class="key === mode && 'bg-white shadow-sm dark:bg-dark-600'" :aria-pressed="key === mode" @click="mode = key">{{ name }}</button>
      </div>
      <button type="button" class="btn btn-secondary ml-auto" :title="t('common.refresh')" @click="load">
        <Icon name="refresh" :class="busy && 'motion-safe:animate-spin'" size="sm" />
      </button>
    </div>
    <p v-if="busy" class="py-8 text-center text-sm">{{ t('common.loading') }}</p>
    <p v-else-if="!snapshot" class="py-8 text-center text-sm text-red-500">{{ tr('统计暂不可用', 'Metrics unavailable') }}</p>
    <section v-else class="space-y-3 text-xs tabular-nums" data-testid="optimization-report">
      <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-gray-500 dark:text-gray-400">
        <span>{{ tr('本实例启动以来', 'Instance lifetime') }} · {{ new Date(snapshot.sampled_at).toLocaleTimeString() }}</span>
        <strong class="text-primary-600 dark:text-primary-400">{{ strategy }}</strong>
        <span>{{ tr('策略切换', 'Switches') }} {{ snapshot.resources.switches }} · {{ tr('恢复', 'Recoveries') }} {{ snapshot.resources.recoveries }}</span>
        <span v-if="pressure" class="text-amber-600 dark:text-amber-400">{{ tr('资源紧张', 'Pressure') }} · {{ pressure }}</span>
      </div>
      <p>{{ tr('命中率按命中数除以适用数计算，关闭和条件不符的请求不计入分母。', 'Hit rate uses eligible decisions only, excluding disabled and ineligible cases.') }}
        {{ notes[mode] }}</p>
      <details v-for="{ size, m } in rows" :key="size" class="border-t border-gray-200 pt-2 dark:border-dark-600">
        <summary class="cursor-pointer select-none">
          <span class="inline-flex w-[calc(100%-1.5rem)] flex-wrap items-center gap-x-4 gap-y-1 align-middle">
            <strong class="min-w-28">{{ size }}</strong>
            <span class="min-w-20 text-sm font-semibold text-primary-600 dark:text-primary-400">{{ m.applicable ? `${(100 * m.hits / m.applicable).toFixed(1)}%` : '—' }}</span>
            <span>{{ tr('命中 / 适用', 'Hits / eligible') }} {{ m.hits }} / {{ m.applicable }}</span>
            <span>{{ tr('回退', 'Fallbacks') }} {{ m.fallbacks }}</span>
            <span :class="m.failures > 0 && 'text-red-500'">{{ tr('失败', 'Failures') }} {{ m.failures }}</span>
            <span class="ml-auto">{{ tr('累计', 'Total') }} {{ (m.elapsed_ns / 1e6).toFixed(2) }} ms</span>
          </span>
        </summary>
        <div class="mt-2 flex flex-wrap gap-x-4 gap-y-1 pl-4 text-gray-600 dark:text-gray-300">
          <span>{{ tr('总数', 'Seen') }} {{ m.seen }}</span>
          <span>{{ tr('关闭', 'Disabled') }} {{ m.disabled }}</span>
          <span>{{ tr('条件不符', 'Ineligible') }} {{ m.ineligible }}</span>
          <span v-if="mode === 'compression'">{{ tr('其中复用', 'Reused hits') }} {{ m.reused }}</span>
          <span v-if="mode === 'segment' || mode === 'compression'">{{ mode === 'segment' ? tr('借用正文', 'Borrowed') : tr('传输节省', 'Wire savings') }} {{ bytes(m.saved_bytes) }}</span>
          <span v-for="(count, reason) in m.reasons" :key="reason">{{ reasonLabels[reason] || reason }} × {{ count }}</span>
        </div>
      </details>
    </section>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { apiClient } from '@/api/client'

interface Counts {
  seen: number; applicable: number; hits: number; reused: number; failures: number; fallbacks: number
  disabled: number; ineligible: number; elapsed_ns: number; saved_bytes: number; reasons: Record<string, number> | null
}
type Mode = 'compression' | 'segment' | 'rust_scan' | 'rust_decode'
interface Snapshot {
  sampled_at: string
  buckets: ({ min_bytes: number } & Record<Mode, Counts>)[]
  resources: { strategy: string; switches: number; recoveries: number; cpu: boolean; memory: boolean; disk: boolean }
}
const { t, locale } = useI18n()
const tr = (cn: string, en: string) => locale.value.startsWith('zh') ? cn : en
const names = computed(() => ({
  compression: tr('压缩', 'Compression'), segment: tr('分段', 'Segments'),
  rust_scan: tr('Rust 扫描', 'Rust scan'), rust_decode: tr('Rust 解码', 'Rust decode')
}))
const notes = computed(() => ({
  compression: tr('每次压缩决策计一次，复用计入命中。', 'One decision per compression attempt. Reuse counts as a hit.'),
  segment: tr('按 HTTP 转发计数，借用正文为避免复制的字节。', 'Per HTTP forward. Borrowed bytes measure avoided copies.'),
  rust_scan: tr('64 KiB 起扫描。遇到 \\u 片段或末尾反斜杠时由 Go 复核，不代表请求失败。', 'Scans start at 64 KiB. A \\u sequence or trailing backslash requires a Go check, not a failed request.'),
  rust_decode: tr('按历史文本解码块计数。', 'Per history block decoded.')
}))
const title = computed(() => tr('优化统计', 'Optimizations'))
const mode = ref<Mode>('compression')
const open = ref(false)
const busy = ref(false)
const snapshot = shallowRef<Snapshot>()
const strategy = computed(() => {
  const strategies: Record<string, string> = {
    static: '固定策略', idle: '暂无采样', fast: '快速压缩', balanced: '均衡', compact: '减少预分配',
    fast_compact: '快速压缩并减少预分配', io_guard: '磁盘保护'
  }
  const key = snapshot.value?.resources.strategy ?? ''
  return tr(strategies[key] || key, key.replace(/_/g, ' '))
})
const pressure = computed(() => {
  const r = snapshot.value?.resources
  return [r?.cpu && 'CPU', r?.memory && tr('内存', 'Memory'), r?.disk && tr('磁盘', 'Disk')].filter(Boolean).join(' / ')
})
const reasonLabels = computed((): Record<string, string> => locale.value.startsWith('zh') ? {
  disabled: '已关闭', below_threshold: '小于阈值', tools_disabled: '工具优化关闭', codec_unavailable: '编码器不可用',
  unavailable: '未加载', needs_go_scan: '转义复核（Go）', native_declined: '由 Go 解码', shape: '请求结构', endpoint: '端点不适用',
  one_shot: '不可重读', empty: '无正文', encode: '编码失败', encoder: '编码器', read: '读取失败', canceled: '请求取消',
  account: '账号类型', strict_decode: '严格解析', late_edit: '后续改写', materialize: '生成完整正文', budget: '内存预算',
  wire_changed: '出站内容变化', zstd_window: '压缩窗口', zstd_encode: '压缩失败'
} : { needs_go_scan: 'Escape check (Go)', unavailable: 'Native core unavailable', below_threshold: 'Below threshold' })
function bytes(n: number) {
  const size = Math.abs(n)
  if (size < 1024) return `${n} B`
  return size < 1048576 ? `${+(n / 1024).toFixed(2)} KiB` : `${+(n / 1048576).toFixed(2)} MiB`
}
const rows = computed(() => snapshot.value?.buckets.map((b, i, buckets) => ({
  size: buckets[i + 1] ? `${bytes(b.min_bytes)} – < ${bytes(buckets[i + 1].min_bytes)}` : `≥ ${bytes(b.min_bytes)}`,
  m: b[mode.value]
})))
let pending: AbortController | undefined
async function load() {
  pending?.abort()
  const controller = pending = new AbortController()
  open.value = busy.value = true
  snapshot.value = undefined
  try {
    const { data } = await apiClient.get<Snapshot>('/admin/usage/optimization-stats', { signal: controller.signal })
    if (controller === pending && Array.isArray(data?.buckets) && data.resources) snapshot.value = data
  } catch {
    // The dialog shows a retry control when the snapshot is unavailable.
  } finally {
    if (controller === pending) busy.value = false
  }
}
function close() {
  pending?.abort()
  pending = undefined
  open.value = false
  snapshot.value = undefined
}
onBeforeUnmount(close)
</script>
