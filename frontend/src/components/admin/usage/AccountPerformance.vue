<template>
  <button class="btn btn-secondary" type="button" @click="showReport">
    <Icon name="chartBar" size="sm" /><span class="max-sm:sr-only">{{ zh?'账号性能':'Performance' }}</span>
  </button>
  <BaseDialog :show="open" :title="current ? `${current.name} · ${current.model}` : (zh?'账号性能':'Account performance')" width="extra-wide" @close="close">
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <button v-if="current || cohort" type="button" class="btn btn-secondary" @click="back">
        {{ current && cohort ? (zh?'返回对照':'Comparison') : (zh?'返回排行':'Rankings') }}
      </button>
      <div class="inline-flex rounded-lg bg-gray-100 p-1 dark:bg-dark-700">
        <button v-for="n in [15,60,1440]" :key="n" type="button" class="rounded-md px-3 py-1 text-sm"
          :aria-pressed="minutes===n" :class="minutes===n && 'bg-white shadow-sm dark:bg-dark-600'" @click="minutes=n; load()">
          {{ n===15?'15 min':`${n/60} h` }}
        </button>
      </div>
      <span v-if="cohort && !current" class="min-w-0 break-all text-sm">
        {{ zh?'同模型对照':'Same model' }} · {{ cohort.model }}
        <template v-if="cohort.model !== cohort.effective_model"> → {{ cohort.effective_model }}</template>
      </span>
      <input v-if="!current && !cohort" v-model.trim="modelFilter" class="input min-w-0 flex-1 basis-36 text-sm"
        :aria-label="zh?'请求模型':'Requested model'" :placeholder="zh?'请求模型（精确匹配）':'Exact requested model'" @change="load()" />
      <button type="button" class="btn btn-secondary" :title="t('common.refresh')" @click="load()"><Icon name="refresh" size="sm" :class="loading && 'motion-safe:animate-spin'" /></button>
    </div>
    <div v-if="error" class="py-6 text-center text-sm text-red-500">{{ zh?'查询失败，请缩短时间范围后重试':'Query failed. Try a shorter window.' }}</div>
    <p v-else-if="loading" class="py-8 text-center text-sm">{{ t('common.loading') }}</p>
    <p v-else-if="!(current ? samples.length : sorted.length)" class="py-8 text-center text-sm">{{ zh?'暂无样本':'No samples' }}</p>
    <div v-else class="max-h-[55vh] overflow-auto">
      <p v-if="!current && cohort && sorted.length < 2" class="mb-2 text-xs text-amber-700 dark:text-amber-400">
        {{ zh?'缺少同模型的其他账号':'No other accounts with the same model' }}
      </p>
      <table v-if="!current" class="w-full whitespace-nowrap text-right text-xs tabular-nums">
        <thead class="sticky top-0 z-10 bg-gray-50 dark:bg-dark-700"><tr>
          <th class="sticky left-0 bg-gray-50 text-left dark:bg-dark-700">{{ zh?'账号 / 模型':'Account / model' }}</th>
          <th v-for="col in columns" :key="col.key" :title="col.hint"><button type="button" @click="sort(col.key)">{{ col.title }} {{ order===col.key?(asc?'↑':'↓'):'' }}</button></th>
        </tr></thead>
        <tbody><tr v-for="r in sorted" :key="`${r.id}:${r.model}`" class="border-t border-gray-100 dark:border-dark-700">
          <td class="sticky left-0 bg-white text-left dark:bg-dark-800">
            <button type="button" :disabled="!inspection || !r.samples || !r.model" class="block max-w-32 truncate text-left font-medium enabled:text-primary-600 sm:max-w-48" :title="r.name" @click="current=r;load()">{{ r.name || `#${r.id}` }}</button>
            <template v-if="!cohort">
              <span class="block max-w-32 truncate text-gray-500 sm:max-w-48" :title="modelLabel(r)">{{ modelLabel(r) }}</span>
              <button v-if="r.effective_model && r.model" type="button" class="text-primary-600 hover:underline dark:text-primary-400"
                @click="compare(r)">{{ zh?'同模型对照':'Compare model' }}</button>
              <span v-else-if="r.requests" class="text-gray-500">{{ zh?'上游模型混合或未知':'Mixed or unknown model' }}</span>
            </template>
          </td>
          <td v-for="col in columns" :key="col.key" :class="metricClass(r,col.key)">
            {{ format(r,col.key) }}
            <span v-if="sampleLabel(r,col.key)" class="block text-[11px] font-normal text-gray-500 dark:text-gray-400">
              {{ sampleLabel(r,col.key) }}
            </span>
          </td>
        </tr></tbody>
      </table>
      <div v-else class="divide-y dark:divide-dark-600">
        <div v-for="s in samples" :key="s.id" class="py-3 text-xs tabular-nums sm:hidden">
          <div class="mb-2 flex justify-between font-medium">
            <span>#{{ s.id }} · {{ new Date(s.created_at).toLocaleTimeString() }}</span>
            <span :class="(s.first_ms ?? 0)>=10000 && 'text-amber-600'">{{ zh?'首字':'TTFT' }} {{ ms(s.first_ms) }}</span>
          </div>
          <dl class="grid grid-cols-2 gap-x-4 gap-y-1">
            <div v-for="field in stages.filter(f=>f.key!=='first_ms')" :key="field.key" class="flex justify-between gap-1">
              <dt class="text-gray-500">{{ field.name }}</dt><dd>{{ ms(s[field.key]) }}</dd>
            </div>
          </dl>
        </div>
      <table class="hidden w-full whitespace-nowrap text-right text-xs tabular-nums sm:table">
        <thead class="sticky top-0 bg-gray-50 dark:bg-dark-700"><tr><th class="text-left">{{ zh?'请求 / 时间':'Request / time' }}</th>
          <th v-for="field in stages" :key="field.key">{{ field.name }}</th></tr></thead>
        <tbody><tr v-for="s in samples" :key="s.id" class="border-t dark:border-dark-600">
          <td class="text-left">#{{ s.id }} · {{ new Date(s.created_at).toLocaleTimeString() }}</td>
          <td v-for="field in stages" :key="field.key">{{ ms(s[field.key]) }}</td>
        </tr></tbody>
      </table>
      </div>
    </div>
    <p v-if="!current && !loading && !error && rows.length" class="mt-2 text-xs text-gray-500 dark:text-gray-400">
      {{ zh?'每项至少 20 个样本参与对照。重试率按用量记录计算，断流率仅统计可唯一关联的已完成和流内错误。':'Comparison requires 20 samples per metric. Retry rate uses usage logs. Interrupted streams include only matched completions and in-stream errors.' }}
      <span v-if="rows.length===500">{{ zh?'按 P95 仅取前 500 项。':'Limited to the top 500 by P95.' }}</span>
    </p>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import { accountPerformance, type Metric, type PerformanceRow as Row, type SlowSample as Sample, type Stage } from '@/api/admin/accountPerformance'
import { firstTokenSeverity, LATENCY_TEXT_CLASSES } from '@/utils/latencyHealth'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
const props=defineProps<{inspection?:boolean; model?:string}>()
const {locale,t}=useI18n()
const zh=computed(()=>locale.value.startsWith('zh'))
const columns=computed<{key:Metric;title:string;hint?:string}[]>(()=>[
  {key:'samples',title:zh.value?'首字样本':'Samples'}, {key:'p95',title:zh.value?'首字 P95':'TTFT P95'},
  {key:'tps',title:zh.value?'输出 TPS':'Output TPS',hint:zh.value?'总输出 Token / 完整请求总秒数':'Output tokens / total request seconds'},
  {key:'cache',title:zh.value?'缓存命中率':'Cache hit',hint:zh.value?'缓存读取 /（输入 + 缓存创建 + 缓存读取）':'Cache read / (input + cache write + cache read)'},
  {key:'retry_rate',title:zh.value?'重试率':'Retried'}, {key:'interrupt_rate',title:zh.value?'断流率':'Interrupted'},
  {key:'p50',title:'P50'},{key:'p99',title:'P99'},
  {key:'upstream_errors',title:zh.value?'上游错误':'Failures'}, {key:'requests',title:zh.value?'记录数':'Logs'}
])
const stages=computed<{key:Stage;name:string}[]>(()=>[
  {key:'body_ms',name:zh.value?'读取包体':'Upload'}, {key:'queue_ms',name:zh.value?'排队':'Queue'},
  {key:'retry_ms',name:zh.value?'重试':'Retries'}, {key:'headers_ms',name:zh.value?'至响应头':'To headers'},
  {key:'first_ms',name:zh.value?'首字':'TTFT'}, {key:'visible_ms',name:zh.value?'至可见输出':'To visible'}
])
const ms=(n:number|null)=>n==null?'-':n>=1000?`${(n/1000).toFixed(2)}s`:`${Math.round(n)}ms`
const minSamples = 20
function count(r: Row, k: Metric) {
  switch (k) {
    case 'p50': case 'p95': case 'p99': return r.samples
    case 'tps': return r.tps_samples
    case 'cache': return r.cache_samples
    case 'retry_rate': return r.requests
    case 'interrupt_rate': return r.streams
    default: return null
  }
}
function insufficient(r: Row, k: Metric) {
  const n = count(r,k)
  return n !== null && (!Number.isFinite(n) || n < minSamples)
}
function sampleLabel(r: Row, k: Metric) {
  const n = count(r,k)
  if (n == null || k === 'p50' || k === 'p99') return ''
  if (n === 0) return cohort.value ? '' : (zh.value?'无样本':'No samples')
  if (k === 'retry_rate' && r.retries != null) return `${r.retries}/${n}`
  if (k === 'interrupt_rate' && r.interruptions != null) return `${r.interruptions}/${n}`
  if (k === 'p95') return !cohort.value && insufficient(r,k) ? (zh.value?'样本不足':'Low sample') : ''
  return `n=${n}`
}
function metricClass(r: Row, k: Metric) {
  if (insufficient(r,k)) return 'text-gray-500 dark:text-gray-400'
  if (k==='p95' && r.p95!=null) return LATENCY_TEXT_CLASSES[firstTokenSeverity(r.p95)]
  return ''
}
function format(r:Row,k:Metric){
  const n=r[k]
  if(cohort.value && insufficient(r,k))return zh.value?'样本不足':'Low sample'
  if(n==null || !Number.isFinite(n))return '-'
  if(k.startsWith('p'))return ms(n)
  if(k==='cache'||k==='retry_rate'||k==='interrupt_rate')return `${n.toFixed(1)}%`
  if(k==='tps')return n.toFixed(1)
  return n
}
const minutes=ref(1440), modelFilter=ref(''),open=ref(false),loading=ref(false),error=ref(false)
const cohort=ref<Row>()
function modelLabel(r: Row) {
  return r.effective_model && r.model !== r.effective_model ? `${r.model} → ${r.effective_model}` : r.model
}
function compare(r: Row) {
  cohort.value=r
  void load()
}
const rows=ref<Row[]>([]),current=ref<Row>(),samples=ref<Sample[]>([])
const order=ref<Metric>('p95'),asc=ref(false)
const sorted=computed(()=>rows.value.filter(r=>!cohort.value ||
  (r.model===cohort.value.model && r.effective_model===cohort.value.effective_model)
).sort((a,b)=>{
  const aSmall=insufficient(a,order.value), bSmall=insufficient(b,order.value)
  if(aSmall!==bSmall)return Number(aSmall)-Number(bSmall)
  if(aSmall && cohort.value)return a.id-b.id
  const first=a[order.value],second=b[order.value]
  if(first==null||second==null)return Number(first==null)-Number(second==null)
  return (first-second)*(asc.value?1:-1)
}))
function sort(key:Metric){asc.value=key===order.value?!asc.value:false;order.value=key}
let pending:AbortController|undefined
function close(){pending?.abort();open.value=false}
onBeforeUnmount(close)
function showReport(){
  minutes.value=1440
  modelFilter.value=props.model?.trim()||''
  current.value=undefined
  cohort.value=undefined
  open.value=true
  void load()
}
function back(){
  if (current.value) current.value=undefined
  else cohort.value=undefined
  void load()
}
async function load(){
  pending?.abort()
  const req=pending=new AbortController()
  loading.value=true
  error.value=false
  try {
    const data=await accountPerformance({
      minutes:minutes.value,model:current.value?.model||cohort.value?.model||modelFilter.value,account_id:current.value?.id
    }, req.signal)
    if(req.signal.aborted)return
    if(current.value)samples.value=data.slow||[]
    else rows.value=data.rows||[]
  } catch {if(!req.signal.aborted)error.value=true}
  finally{if(req===pending)loading.value=false}
}
</script>
<style scoped>
th,td { padding: .65rem .55rem; }
</style>
