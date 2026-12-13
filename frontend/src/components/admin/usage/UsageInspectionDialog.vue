<template>
  <BaseDialog show :title="row.model" width="wide" @close="$emit('close')">
    <p class="mb-3 break-all font-mono text-xs text-gray-500">{{ row.request_id }}</p>
    <nav class="mb-4 flex gap-4 border-b dark:border-dark-700">
      <button v-for="option in tabs" :key="option.id" type="button" class="border-b-2 py-2 text-sm"
        :class="tab === option.id ? 'border-primary-500 text-primary-600' : 'border-transparent'"
        :aria-pressed="tab === option.id" @click="tab = option.id">{{ option.label }}</button>
    </nav>
    <p v-if="loading" role="status">{{ t('common.loading') }}</p>
    <p v-else-if="error" role="status">{{ error }} <button class="text-primary-600" @click="revision++">{{ t('common.retry') }}</button></p>
    <dl v-else-if="tab === 'timing'" class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-2 text-sm">
      <template v-for="stage in stages" :key="stage.key">
        <dt>{{ stage.label }}</dt><dd class="text-right tabular-nums">{{ ms(connection?.connection?.[stage.key]) }}</dd>
      </template>
    </dl>
    <template v-else>
      <p class="mb-3 text-sm text-gray-500">{{ zh ? '同分组、同请求模型、同请求类型 · 此前 24 小时' : 'Same group, requested model and request type · preceding 24 hours' }}</p>
      <p v-if="!peers.length" role="status">{{ zh ? '没有匹配的历史请求' : 'No matching earlier requests' }}</p>
      <table v-else class="w-full text-left text-sm tabular-nums">
        <thead><tr><th>{{ t('usage.time') }}</th><th>{{ t('usage.firstToken') }}</th><th>{{ t('usage.retryCount') }}</th><th>{{ t('usage.retryDuration') }}</th></tr></thead>
        <tbody><tr v-for="peer in peers" :key="peer.id" class="border-t dark:border-dark-700">
          <td class="py-1">{{ formatDateTime(peer.created_at) }}</td><td>{{ ms(peer.first_token_ms) }}</td>
          <td>{{ peer.retry_count }}</td><td>{{ ms(peer.retry_duration_ms) }}</td>
        </tr></tbody>
      </table>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { recentPeers, usageConnection, type UsagePeer } from '@/api/admin/usage'
import type { TrafficConnection, ConnectionMetric } from '@/api/traffic'
import type { AdminUsageLog } from '@/types'
import { formatDateTime } from '@/utils/format'

type Tab = 'timing' | 'peers'
const props = defineProps<{ row: AdminUsageLog; initialTab: Tab }>()
defineEmits<{ close: [] }>()
const { locale, t } = useI18n()
const zh = computed(() => locale.value.startsWith('zh'))
const tab = ref<Tab>(props.initialTab)
const tabs = computed(() => [
  {id: 'timing' as const, label: zh.value ? '分段耗时' : 'Timing details'},
  {id: 'peers' as const, label: zh.value ? '对比最近请求' : 'Compare recent requests'}
])
const fields: [ConnectionMetric, string, string][] = [
  ['body_read_ms', '网关读取请求体', 'Gateway body read'],
  ['user_wait_ms', '等待用户并发', 'User slot wait'],
  ['account_wait_ms', '等待账号', 'Account slot wait'],
  ['retry_wait_ms', '重试等待', 'Retry wait'],
  ['first_attempt_ms', '从开始到首次上游请求', 'Start to first upstream attempt'],
  ['headers_ms', '从开始到上游响应头（最后一次）', 'Start to upstream headers (last attempt)'],
  ['first_visible_ms', '从开始到首个可见输出', 'Start to first visible output']
]
const stages = computed(() => fields.map(([key, cn, en]) => ({key, label: zh.value ? cn : en})))
const ms = (value?: number | null) => value == null ? (zh.value ? '未采集' : 'Not recorded') : `${value} ms`
const revision = ref(0)
const loading = ref(false)
const error = ref('')
const connection = ref<TrafficConnection>()
const peers = ref<UsagePeer[]>([])
watch([() => props.row.id, tab, revision], async ([id, view], _, onCleanup) => {
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  loading.value = true
  error.value = ''
  peers.value = []
  connection.value = undefined
  try {
    if (view === 'peers') {
      const rows = await recentPeers(id, controller.signal)
      if (!controller.signal.aborted) peers.value = rows
    } else {
      const row = await usageConnection(id, controller.signal)
      if (!controller.signal.aborted) connection.value = row
    }
  } catch (e) {
    if (controller.signal.aborted) return
    const err = e as { status?: number; response?: { status: number } }
    const status = err.status ?? err.response?.status
    if (view === 'timing' && status === 404) return
    error.value = status === 409 ? (zh.value ? '有多个相同请求标识的连接，请在流量明细中选择。' : 'Multiple connections match. Choose an event in traffic details.')
      : (zh.value ? '读取失败' : 'Could not load details')
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}, { immediate: true })
</script>
