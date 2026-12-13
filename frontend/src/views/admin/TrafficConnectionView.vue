<template>
  <AppLayout>
    <main class="mx-auto max-w-5xl space-y-5 px-4 py-5">
      <div class="flex items-center justify-between gap-3">
        <h1 class="text-xl font-semibold">{{ title }}</h1>
        <button class="btn btn-secondary" :disabled="loading" :title="t('common.refresh')" :aria-label="t('common.refresh')" @click="load">
          <Icon name="refresh" size="sm" aria-hidden="true"/>
        </button>
      </div>
      <p class="break-all font-mono text-sm text-gray-600 dark:text-gray-300">{{ item?.request_id || identifier }}</p>
      <p v-if="loading" role="status">{{ t('common.loading') }}</p>
      <p v-else-if="error" role="status">{{ error }}</p>
      <template v-else-if="item">
        <p class="break-words font-mono text-sm">{{ item.method }} {{ item.endpoint }} · HTTP {{ item.status_code }} · {{ t(`traffic.outcomes.${item.outcome}`) }}</p>
        <section class="border-y border-gray-200 py-4 dark:border-dark-700">
          <h2 class="font-semibold">{{ zh ? '请求时间线' : 'Request timeline' }}</h2>
          <time :datetime="item.started_at" class="mt-1 block text-sm">{{ new Date(item.started_at).toLocaleString(locale) }}</time>
          <ol class="mt-3 space-y-2">
            <li v-for="[label, ms] in stages" :key="label" class="grid grid-cols-[minmax(0,1fr)_auto] gap-4 text-sm">
              <span>{{ label }}</span><span class="tabular-nums">{{ ms == null ? unknown : `+${ms} ms` }}</span>
            </li>
          </ol>
        </section>
        <dl class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-2 text-sm">
          <template v-for="field in metrics" :key="field.key">
            <dt>{{ zh ? field.zh : field.en }}</dt><dd class="text-right tabular-nums">{{ item.connection?.[field.key] == null ? unknown : `${item.connection[field.key]}${field.unit}` }}</dd>
          </template>
          <dt>{{ zh ? '请求体已读' : 'Request bytes read' }}</dt><dd>{{ item.upload_bytes }} B</dd>
          <dt>{{ zh ? '响应体已写' : 'Response bytes written' }}</dt><dd>{{ item.download_bytes }} B</dd>
        </dl>
      </template>
    </main>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import { getTrafficConnection, type ConnectionLookup, type ConnectionMetric, type TrafficConnection } from '@/api/traffic'
import trafficZh from '@/i18n/locales/zh/traffic'
import trafficEn from '@/i18n/locales/en/traffic'

const { t,locale } = useI18n({useScope:'local',messages:{zh:{traffic:trafficZh},en:{traffic:trafficEn}}})
const route = useRoute()
const zh = computed(() => locale.value.startsWith('zh'))
const title = computed(() => zh.value ? '连接详情' : 'Connection details')
const unknown = computed(() => zh.value ? '未观测' : 'Not observed')
const lookup = computed<ConnectionLookup | null>(() => {
  const args = (['event_id','error_id','request_id'] as const).filter(key => typeof route.query[key] === 'string' && route.query[key])
  return args.length === 1 ? { [args[0]]: route.query[args[0]] as string } as ConnectionLookup : null
})
const identifier = computed(() => lookup.value ? Object.values(lookup.value)[0] : '')
const item = ref<TrafficConnection | null>(null), error = ref(''), loading = ref(false)
const metrics: {key:ConnectionMetric; en:string; zh:string;unit:string}[] = [
  {key:'body_read_ms',zh:'网关读取请求体',en:'Gateway request body read',unit:' ms'},
  {key:'user_wait_ms',zh:'用户并发等待',en:'User slot wait',unit:' ms'},
  {key:'account_wait_ms',zh:'账号并发等待',en:'Account slot wait',unit:' ms'},
  {key:'retry_wait_ms',zh:'重试等待',en:'Retry wait',unit:' ms'},
  {key:'upstream_total_ms',zh:'上游尝试累计耗时',en:'Cumulative upstream attempt time',unit:' ms'},
  {key:'attempts',zh:'上游尝试次数',en:'Upstream attempts',unit:''},
  {key:'transport_errors',zh:'传输错误次数',en:'Transport errors',unit:''},
  {key:'upstream_status',zh:'最后一次上游 HTTP 状态',en:'Last upstream HTTP status',unit:''}
]
const stages = computed<[string, number | undefined][]>(() => {
  const c = item.value?.connection
  return [[zh.value?'请求开始':'Request started',0],
    [zh.value?'首次上游请求':'First upstream attempt',c?.first_attempt_ms],
    [zh.value?'最后收到的上游响应头':'Last observed upstream headers',c?.headers_ms],
    [zh.value?'网关观测到首个可见输出':'First visible output observed at gateway',c?.first_visible_ms],
    [zh.value?'网关处理结束':'Gateway finished',item.value ? Math.max(0,Date.parse(item.value.finished_at)-Date.parse(item.value.started_at)) : undefined]]
})
let current: AbortController | undefined
async function load() {
  current?.abort()
  item.value=null;error.value=''
  const key=lookup.value
  if(!key){loading.value=false;error.value=zh.value?'无效的连接标识':'Invalid connection identifier';return}
  const call=new AbortController();current=call;loading.value=true
  try {const data=await getTrafficConnection(key,call.signal); if(!call.signal.aborted)item.value=data}
  catch(e) {
    if(call.signal.aborted)return
    const status=(e as {status?:number;response?:{status:number}})?.response?.status ?? (e as {status?:number})?.status
    error.value=status===404 ? (zh.value?'暂无已完成的连接记录':'No completed observation available')
      : status===409 ? (zh.value?'请求 ID 不唯一，请从流量明细选择记录':'Ambiguous request ID; select an event in the traffic report')
      : (zh.value?'连接详情加载失败':'Could not load connection details')
  } finally {if(current===call)loading.value=false}
}
watch(lookup,load,{immediate:true})
onUnmounted(()=>current?.abort())
</script>
