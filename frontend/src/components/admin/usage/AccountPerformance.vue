<template>
  <button class="btn btn-secondary" type="button" @click="showReport">
    <Icon name="chartBar" size="sm" /><span class="max-sm:sr-only">{{ zh?'账号性能':'Performance' }}</span>
  </button>
  <BaseDialog :show="open" :title="current ? `${current.name} · ${current.model}` : (zh?'账号性能':'Account performance')" width="wide" @close="close">
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <button v-if="current" type="button" class="btn btn-secondary" @click="back">{{ zh?'返回排行':'Rankings' }}</button>
      <div class="inline-flex rounded-lg bg-gray-100 p-1 dark:bg-dark-700">
        <button v-for="n in [15,60,1440]" :key="n" type="button" class="rounded-md px-3 py-1 text-sm"
          :aria-pressed="minutes===n" :class="minutes===n && 'bg-white shadow-sm dark:bg-dark-600'" @click="minutes=n; load()">
          {{ n===15?'15 min':`${n/60} h` }}
        </button>
      </div>
      <input v-if="!current" v-model.trim="modelFilter" class="input min-w-0 flex-1 basis-36 text-sm" :placeholder="zh?'模型名称':'Model ID'" @change="load()" />
      <button type="button" class="btn btn-secondary" :title="t('common.refresh')" @click="load()"><Icon name="refresh" size="sm" :class="loading && 'motion-safe:animate-spin'" /></button>
    </div>
    <div v-if="error" class="py-6 text-center text-sm text-red-500">{{ zh?'查询失败，请缩短时间范围后重试':'Query failed. Try a shorter window.' }}</div>
    <p v-else-if="loading" class="py-8 text-center text-sm">{{ t('common.loading') }}</p>
    <p v-else-if="!(current ? samples.length : rows.length)" class="py-8 text-center text-sm">{{ zh?'暂无样本':'No samples' }}</p>
    <div v-else class="max-h-[55vh] overflow-auto">
      <table v-if="!current" class="w-full whitespace-nowrap text-right text-xs tabular-nums">
        <thead class="sticky top-0 z-10 bg-gray-50 dark:bg-dark-700"><tr>
          <th class="text-left">{{ zh?'账号 / 模型':'Account / model' }}</th>
          <th v-for="col in columns" :key="col.key"><button type="button" @click="sort(col.key)">{{ col.title }} {{ order===col.key?(asc?'↑':'↓'):'' }}</button></th>
        </tr></thead>
        <tbody><tr v-for="r in sorted" :key="`${r.id}:${r.model}`" class="border-t border-gray-100 dark:border-dark-700">
          <td class="text-left"><button type="button" :disabled="!inspection || !r.samples" class="block max-w-48 truncate text-left font-medium enabled:text-primary-600" :title="r.name" @click="current=r;load()">{{ r.name || `#${r.id}` }}</button>
            <span class="block max-w-48 truncate text-gray-500" :title="r.model">{{ r.model }}</span></td>
          <td v-for="col in columns" :key="col.key" :class="col.key==='p95' && (r.p95||0)>=10000 ? 'font-semibold text-amber-600':''">
            {{ format(r,col.key) }}
            <span v-if="col.key==='samples' && r.samples && r.samples < 20" class="block text-[11px] text-gray-500">{{ t('usage.workbench.sample') }}</span>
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
    <p v-if="!current && rows.length===500" class="mt-2 text-xs text-gray-500">{{ zh?'按 P95 显示前 500 项':'Top 500 by P95' }}</p>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
const props=defineProps<{inspection?:boolean; model?:string}>()
const {locale,t}=useI18n()
const zh=computed(()=>locale.value.startsWith('zh'))
type Metric='p50'|'p95'|'p99'|'samples'|'requests'|'retries'|'upstream_errors'|'tps'|'cache'
type Row={id:number;name:string;model:string} & Record<Metric,number|null>
type Stage='body_ms'|'queue_ms'|'retry_ms'|'headers_ms'|'first_ms'|'visible_ms'
type Sample={id:number;created_at:string} & Record<Stage,number|null>
const columns=computed<{key:Metric;title:string}[]>(()=>[
  {key:'samples',title:zh.value?'首字样本':'Samples'}, {key:'p50',title:'P50'},{key:'p95',title:'P95'},{key:'p99',title:'P99'},
  {key:'tps',title:'TPS'}, {key:'cache',title:zh.value?'缓存':'Cache'}, {key:'retries',title:zh.value?'有重试':'Retried'},
  {key:'upstream_errors',title:zh.value?'上游错误':'Failures'}, {key:'requests',title:zh.value?'记录数':'Logs'}
])
const stages=computed<{key:Stage;name:string}[]>(()=>[
  {key:'body_ms',name:zh.value?'读取包体':'Upload'}, {key:'queue_ms',name:zh.value?'排队':'Queue'},
  {key:'retry_ms',name:zh.value?'重试':'Retries'}, {key:'headers_ms',name:zh.value?'至响应头':'To headers'},
  {key:'first_ms',name:zh.value?'首字':'TTFT'}, {key:'visible_ms',name:zh.value?'至可见输出':'To visible'}
])
const ms=(n:number|null)=>n==null?'-':n>=1000?`${(n/1000).toFixed(2)}s`:`${Math.round(n)}ms`
function format(r:Row,k:Metric){
  const n=r[k]
  if(n==null)return '-'
  if(k.startsWith('p'))return ms(n)
  if(k==='cache')return `${n.toFixed(1)}%`
  if(k==='tps')return n.toFixed(1)
  return n
}
const minutes=ref(60), modelFilter=ref(''),open=ref(false),loading=ref(false),error=ref(false)
const rows=ref<Row[]>([]),current=ref<Row>(),samples=ref<Sample[]>([])
const order=ref<Metric>('p95'),asc=ref(false)
const sorted=computed(()=>[...rows.value].sort((a,b)=>{
  const first=a[order.value],second=b[order.value]
  if(first==null||second==null)return Number(first==null)-Number(second==null)
  return (first-second)*(asc.value?1:-1)
}))
function sort(key:Metric){asc.value=key===order.value?!asc.value:false;order.value=key}
let pending:AbortController|undefined
function close(){pending?.abort();open.value=false}
onBeforeUnmount(close)
function showReport(){modelFilter.value=props.model||'';open.value=true;back()}
function back(){current.value=undefined;void load()}
async function load(){
  pending?.abort()
  const req=pending=new AbortController()
  loading.value=true
  error.value=false
  try {
    const {data}=await apiClient.get<{rows:Row[];slow:Sample[]}>('/admin/usage/account-performance',{
      params:{minutes:minutes.value,model:current.value?.model||modelFilter.value,account_id:current.value?.id},signal:req.signal
    })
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
