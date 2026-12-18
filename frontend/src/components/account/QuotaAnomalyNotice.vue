<template>
  <div v-if="notices.length" class="mt-1 max-w-[230px] space-y-0.5 text-[11px] leading-4">
    <div v-for="item in notices" :key="item.window" :data-quota-state="item.state"
      :class="item.warning ? 'text-amber-700 dark:text-amber-400' : 'text-gray-500 dark:text-gray-400'">
      <span class="font-medium">{{ item.window }} · {{ item.label }}</span>
      <span v-if="item.detail" class="block whitespace-normal tabular-nums">{{ item.detail }}</span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useNowTicker } from '@/composables/useNowTicker'
import type { AccountUsageInfo } from '@/types'

const windows = { '5h': 'five_hour', '7d': 'seven_day', sonnet: 'seven_day_sonnet', fable: 'seven_day_fable' } as const
const labels = {
  consumption: ['消耗异常', 'High consumption'],
  estimate_deviation: ['估算偏差', 'Estimate deviation'],
  unexpected_reset: ['疑似提前重置', 'Possible early reset'],
  insufficient: ['样本不足', 'Insufficient data'],
  stale: ['采样已过时', 'Stale observation'],
  plan_changed: ['套餐已变更', 'Plan changed'],
  reset: ['周期已重置', 'Cycle reset']
}
interface Observation {
  window: keyof typeof windows
  state: keyof typeof labels | 'observed'
  sampled_at: string
  valid_until: string
  previous_at?: string
  used_change?: number
  expected_use?: number
  requests?: number
  cost_change?: number
}
const props = defineProps<{ usage: AccountUsageInfo & { quota_anomalies?: Observation[] } }>()
const { locale } = useI18n()
const now = useNowTicker()
const notices = computed(() => {
  const usage = props.usage
  if (usage.error || usage.error_code || !Array.isArray(usage.quota_anomalies)) return []
  const zh = locale?.value?.startsWith('zh')
  return usage.quota_anomalies.flatMap(item => {
    const window = usage[windows[item.window]]
    if (!window || window.utilization_unknown || !window.resets_at) return []
    const sampled = Date.parse(item.sampled_at)
    const actual = Date.parse((item.window === 'fable' ? window.sampled_at : usage.updated_at) ?? '')
    const reset = Date.parse(window.resets_at)
    const until = Date.parse(item.valid_until)
    if (sampled !== actual || !Number.isFinite(until) || !Number.isFinite(reset) || sampled > now.value) return []
    const state = reset <= now.value ? 'reset' : until <= now.value ? 'stale' : item.state
    if (state === 'observed' || !Object.prototype.hasOwnProperty.call(labels, state)) return []
    const warning = state === 'consumption' || state === 'estimate_deviation' || state === 'unexpected_reset'
    let detail = ''
    if (warning) {
      const { used_change: used, expected_use: expected, requests, cost_change: cost } = item
      if (used == null || !Number.isFinite(used) || !item.previous_at || !(Date.parse(item.previous_at) < sampled) ||
          requests == null || !Number.isSafeInteger(requests) || requests < 0 ||
          cost == null || !Number.isFinite(cost) || cost < 0) return []
      const points = zh ? ' 个百分点' : ' pp'
      const changes = [`${zh ? '余量' : 'Remaining '}${used > 0 ? '-' : '+'}${Math.abs(used).toFixed(1)}${points}`]
      if (expected != null && Number.isFinite(expected)) {
        changes.push(`${zh ? '预计消耗' : 'Expected use '}${expected.toFixed(1)}${points}`)
      }
      changes.push(`${requests} ${zh ? '次请求' : 'requests'}`, `$${cost.toFixed(4)}`)
      detail = changes.join(' · ')
    }
    return [{
      window: item.window, state, warning, detail,
      label: labels[state][zh ? 0 : 1]
    }]
  })
})
</script>
