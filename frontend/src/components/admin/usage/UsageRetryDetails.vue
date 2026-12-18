<template>
  <div v-if="fields" class="space-y-2 text-xs tabular-nums">
    <p v-if="fields.includes('retry')" data-field="retry">
      {{ row.retry_count == null ? missing : row.retry_count ? t('usage.retrySummary', { count: row.retry_count }) : t('usage.withoutRetries') }}
    </p>
    <template v-if="fields.includes('attempts')">
      <div v-if="lastFirstMs != null" class="font-medium">
        {{ tr('末次发起至首字', 'Last dispatch to visible output') }} · {{ duration(lastFirstMs) }}
      </div>
      <p v-if="!attempts.length">{{ t('usage.noAttemptTrace') }}</p>
      <ol v-else class="divide-y divide-gray-100 dark:divide-dark-700" data-field="attempts">
        <li v-for="(attempt, index) in attempts" :key="index" class="flex flex-wrap items-start justify-between gap-2 py-2">
          <div class="min-w-0 space-y-1">
            <strong>#{{ index + 1 }} · {{ account(attempt) }}</strong>
            <div class="text-gray-500 dark:text-gray-400">{{ stamp(attempt.started_at_ms) }}</div>
            <div>{{ attempt.status ? `HTTP ${attempt.status}` : t('usage.noHeaders') }}</div>
            <div v-if="attempt.stream_status" class="text-amber-700 dark:text-amber-400">
              {{ t('usage.streamFailure') }} {{ attempt.stream_status }} · {{ duration(attempt.stream_failure_ms) }}
            </div>
            <div v-if="attempt.failure_stage || attempt.discarded || attempt.stream_status || attempt.status >= 400 || !attempt.status">
              {{ tr('失败阶段', 'Failure stage') }} · {{ failure(attempt) }}
            </div>
          </div>
          <div class="space-y-1 text-right">
            <div>{{ attempt.status ? tr('至响应头', 'To headers') : tr('至失败', 'To failure') }} · {{ duration(attempt.elapsed_ms) }}</div>
            <div v-if="extra(index) != null">{{ tr('至下次发起', 'To next dispatch') }} · {{ duration(extra(index)) }}</div>
          </div>
        </li>
      </ol>
      <p v-if="attempts.length && row.retry_count != null && attempts.length < row.retry_count + 1">
        {{ t('usage.partialAttemptTrace', { count: attempts.length }) }}
      </p>
    </template>
    <div v-if="fields.includes('route')" class="space-y-1 text-gray-600 dark:text-gray-300" data-field="route">
      <p v-for="(a, i) in attempts.slice(1)" :key="i">
        #{{ i + 1 }} → #{{ i + 2 }} · {{ switchType(attempts[i], a) }} · {{ switchReason(attempts[i]) }}
      </p>
      <p v-if="attempts.length < 2">{{ tr('切换原因', 'Switch reason') }} · {{ row.retry_count === 0 ? t('usage.withoutRetries') : missing }}</p>
    </div>
  </div>
  <span v-else-if="row.retry_count == null" class="text-xs text-gray-400">-</span>
  <span v-else-if="row.retry_count === 0" class="text-xs text-gray-500 dark:text-gray-400">{{ t('usage.withoutRetries') }}</span>
  <div v-else class="whitespace-nowrap text-xs tabular-nums" @click.stop>
    <button type="button" class="inline-flex items-center gap-1 font-medium text-primary-600 hover:underline dark:text-primary-400"
      :aria-expanded="expanded" @click="expanded = !expanded">
      <Icon name="chevronRight" class="disclosure-arrow" :class="expanded && 'rotate-90'" size="xs" aria-hidden="true" />
      {{ t('usage.retrySummary', { count: row.retry_count }) }}
    </button>
    <div v-if="row.retry_duration_ms != null" class="text-gray-500 dark:text-gray-400">
      {{ t('usage.retryDuration') }}: {{ duration(row.retry_duration_ms) }}
    </div>
    <ExpandablePanel :open="expanded" class="mt-1.5 space-y-1 border-l-2 border-primary-200 pl-2 text-gray-600 dark:border-primary-800 dark:text-gray-300">
      <div>{{ t('usage.attemptTotal', { count: row.retry_count + 1 }) }}</div>
      <div v-if="!row.retry_attempts?.length" class="text-gray-500">{{ t('usage.noAttemptTrace') }}</div>
      <template v-else>
        <ol class="max-h-48 space-y-1 overflow-y-auto pr-1" :title="t('usage.attemptTiming')">
          <li v-for="(attempt, index) in row.retry_attempts" :key="index" class="flex items-center justify-between gap-3">
            <span>{{ index === 0 ? t('usage.initialAttempt') : t('usage.retryNumber', { n: index }) }}
              <time v-if="attempt.started_at_ms" class="block text-[11px]" :title="new Date(attempt.started_at_ms).toISOString()">{{ new Date(attempt.started_at_ms).toLocaleTimeString() }}</time>
              <span v-if="attempt.discarded" class="block text-[11px] text-amber-600">{{ reason(attempt.stream_status || attempt.status) }}</span>
            </span>
            <span :class="!attempt.status || attempt.status >= 400 || attempt.stream_status ? 'text-amber-700 dark:text-amber-400' : ''">
              <span class="block">{{ attempt.status ? `HTTP ${attempt.status}` : t('usage.noHeaders') }}</span>
              <span v-if="attempt.stream_status" class="block">{{ t('usage.streamFailure') }} {{ attempt.stream_status }}</span>
            </span>
            <span class="text-right">
              <span class="block">{{ duration(attempt.elapsed_ms) }}</span>
              <span v-if="attempt.stream_status" class="block">{{ duration(attempt.stream_failure_ms) }}</span>
            </span>
          </li>
        </ol>
        <div v-if="row.retry_attempts.length < row.retry_count + 1">
          {{ t('usage.partialAttemptTrace', { count: row.retry_attempts.length }) }}
        </div>
      </template>
    </ExpandablePanel>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import type { UsageRetryInfo } from '@/types'
import type { InspectionAttempt } from '@/api/admin/usage'

const props = defineProps<{ row: UsageRetryInfo; fields?: string[]; lastFirstMs?: number }>()
const { t, locale } = useI18n()
const tr = (cn: string, en: string) => locale?.value?.startsWith('zh') ? cn : en
const missing = computed(() => tr('未采集', 'Not recorded'))
const attempts = computed<InspectionAttempt[]>(() => props.row.retry_attempts ?? [])
const account = (a: InspectionAttempt) => a.account_name || (a.account_id ? `#${a.account_id}` : tr('账号未采集', 'Account not recorded'))
function stamp(value?: number) {
  if (value == null || !Number.isFinite(new Date(value).getTime())) return missing.value
  const date = new Date(value)
  return `${date.toLocaleString()}.${String(date.getMilliseconds()).padStart(3, '0')}`
}
function extra(index: number) {
  const start = attempts.value[index]?.started_at_ms
  const next = attempts.value[index + 1]?.started_at_ms
  if (start != null && next != null && next >= start) return next - start
}
function failure(a: InspectionAttempt) {
  if (a.failure_stage) return a.failure_stage
  if (a.stream_status) return tr('流式响应', 'Response stream')
  if (!a.status) return tr('收到响应头前', 'Before headers')
  return a.status >= 400 ? tr('上游响应', 'Upstream response') : missing.value
}
function switchType(prev: InspectionAttempt, next: InspectionAttempt) {
  if (!prev.account_id || !next.account_id) return tr('账号变化未知', 'Account change unknown')
  return prev.account_id === next.account_id ? tr('同号重试', 'Same account') : tr('换号重试', 'Account switched')
}
function switchReason(a: InspectionAttempt) {
  if (a.switch_reason) return a.switch_reason
  const code = a.stream_status || a.status
  if (a.stream_status) return `${t('usage.streamFailure')} ${a.stream_status}`
  if (!code || code >= 400) return `${reason(code)}${code ? ` (HTTP ${code})` : ''}`
  return missing.value
}
function reason(code:number) {
  const zh=locale?.value?.startsWith('zh')
  if(!code) return zh?'未收到响应头':'No headers'
  if(code===429) return zh?'限流':'Rate limit'
  if(code===408 || code===504) return zh?'超时':'Timeout'
  if(code>=500) return zh?'服务错误':'Server error'
  return zh?'未采用':'Discarded'
}
const expanded = ref(false)
watch(() => props.row, () => { expanded.value = false })
const duration = (ms?: number) => ms == null || ms < 0 ? missing.value : ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(2)}s`
</script>
