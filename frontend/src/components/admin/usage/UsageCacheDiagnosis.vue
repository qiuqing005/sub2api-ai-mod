<template>
  <div data-testid="cache-diagnosis" class="space-y-3 text-xs tabular-nums">
    <p role="status" class="text-gray-500 dark:text-gray-400">{{ status }}</p>
    <table v-if="fields.includes('trend') && diagnosis.trend?.length" class="w-full table-fixed text-right">
      <thead class="text-gray-500 dark:text-gray-400"><tr>
        <th class="text-left">{{ tr('轮次', 'Turn') }}</th><th>{{ tr('命中率', 'Hit') }}</th>
        <th>{{ tr('输入总量', 'Total') }}</th><th>{{ tr('读取', 'Read') }}</th><th>{{ tr('未命中', 'Miss') }}</th>
      </tr></thead>
      <tbody>
        <tr v-for="(point, i) in diagnosis.trend" :key="i" :title="formatDateTime(point.created_at)" class="border-t dark:border-dark-700">
          <td class="text-left">{{ turn(diagnosis.trend.length - i - 1) }}</td>
          <td>
            {{ point.rate == null ? '-' : `${formatRate(point.rate)}%` }}
            <span v-if="point.rate != null" class="mt-1 block h-1 rounded-sm bg-teal-500" :style="{ width: `${point.rate}%` }" />
          </td>
          <td>{{ point.total?.toLocaleString() ?? '-' }}</td><td>{{ point.read?.toLocaleString() ?? '-' }}</td>
          <td>{{ point.miss?.toLocaleString() ?? '-' }}</td>
        </tr>
      </tbody>
    </table>
    <dl class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-2">
      <template v-if="!diagnosis.trend?.length && fields.includes('trend')">
        <template v-if="diagnosis.current_rate != null"><dt>{{ tr('本次命中率', 'Current hit rate') }}</dt><dd>{{ formatRate(diagnosis.current_rate) }}%</dd></template>
        <template v-if="diagnosis.previous_rate != null"><dt>{{ tr('上次命中率', 'Previous hit rate') }}</dt><dd>{{ formatRate(diagnosis.previous_rate) }}%</dd></template>
        <template v-if="diagnosis.previous_at"><dt>{{ tr('上次时间', 'Previous time') }}</dt><dd>{{ formatDateTime(diagnosis.previous_at) }}</dd></template>
      </template>
      <template v-if="fields.includes('delta')">
        <template v-if="diagnosis.drop_pp != null"><dt>{{ tr('命中率变化（上次减本次）', 'Hit rate difference (previous minus current)') }}</dt><dd>{{ formatRate(diagnosis.drop_pp) }} {{ tr('百分点', 'pp') }}</dd></template>
        <template v-if="diagnosis.estimated_extra_cost != null"><dt>{{ tr('预估额外费用', 'Estimated extra cost') }}</dt><dd>${{ diagnosis.estimated_extra_cost }}</dd></template>
      </template>
    </dl>
    <template v-if="fields.includes('delta')">
      <p v-if="diagnosis.change === 'context_dilution'">{{ tr('输入总量增加，缓存读取量未减少，新增上下文稀释了命中率。', 'Input grew without a drop in reads, diluting the hit rate.') }}</p>
      <p v-if="diagnosis.change === 'read_decreased'">{{ tr('实际缓存读取量下降。', 'Actual cache reads decreased.') }}</p>
      <div v-if="diagnosis.signals?.length">
        <p class="text-gray-500 dark:text-gray-400">{{ tr('以下为相关变化，并非确定原因。', 'These are associated changes, not confirmed causes.') }}</p>
        <ul class="mt-1 list-inside list-disc"><li v-for="signal in diagnosis.signals" :key="signal">{{ signals[signal] ?? signal }}</li></ul>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CacheDiagnosis } from '@/api/admin/usage'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ diagnosis: CacheDiagnosis; fields: string[] }>()
const { locale } = useI18n()
const tr = (cn: string, en: string) => locale.value.startsWith('zh') ? cn : en
const formatRate = (value: number) => Number(value.toFixed(2))
const turn = (n: number) => n === 0 ? tr('本次', 'Now') : n === 1 ? tr('上次', 'Last') : tr(`前 ${n} 次`, `−${n}`)
const status = computed(() => ({
  compared: tr('与同一会话此前 24 小时内的上一次可比记录对比。', 'Compared with the most recent comparable request in the same session within the preceding 24 hours.'),
  no_session: tr('没有可用的会话', 'No session available'),
  no_history: tr('同一会话此前 24 小时内没有可比记录。', 'No comparable request in the same session within the preceding 24 hours.'),
  unavailable: tr('缓存诊断数据不可用', 'Cache diagnosis unavailable')
}[props.diagnosis.status]))
const signals = computed<Record<string, string>>(() => ({
  account_changed: tr('账号发生变化', 'Account changed'), model_changed: tr('模型发生变化', 'Model changed'),
  compaction: tr('上下文压缩', 'Context compaction'), context_shrank: tr('上下文缩短', 'Context shrank'),
  retried: tr('请求重试', 'Request retried'), channel_changed: tr('渠道发生变化', 'Channel changed')
}))
</script>

<style scoped>
th, td { padding: .375rem .125rem; overflow-wrap: anywhere; }
</style>
