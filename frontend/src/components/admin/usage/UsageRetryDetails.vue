<template>
  <span v-if="row.retry_count == null" class="text-xs text-gray-400">-</span>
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
              <span v-if="attempt.stream_status" class="block">{{ duration(attempt.stream_failure_ms ?? attempt.elapsed_ms) }}</span>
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
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import type { UsageRetryInfo } from '@/types'

defineProps<{ row: UsageRetryInfo }>()
const { t, locale } = useI18n()
function reason(code:number) {
  const zh=locale.value.startsWith('zh')
  if(!code) return zh?'未收到响应头':'No headers'
  if(code===429) return zh?'限流':'Rate limit'
  if(code===408 || code===504) return zh?'超时':'Timeout'
  if(code>=500) return zh?'服务错误':'Server error'
  return zh?'未采用':'Discarded'
}
const expanded = ref(false)
const duration = (ms: number) => ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(2)}s`
</script>
