<template>
  <div v-if="selected.length || results.length || groups.length > 1 || groups[0]?.host" class="flex flex-wrap items-center gap-2 px-3 py-1.5 text-xs">
    <select v-if="groups.length > 1 || groups[0]?.host" class="input max-w-64 py-1 text-xs" value="" :aria-label="zh?'本页按上游选择':'Select by host on this page'" @change="selectHost">
      <option value="" disabled>{{ zh ? '本页按上游选择' : 'Select by host on this page' }}</option>
      <option v-for="g in groups" :key="g.key" :value="g.key">
        {{ g.host || (zh ? '默认地址':'Default') }} · {{ g.accounts.length }} · {{ zh?'可用':'Ready' }} {{ g.activeCount }} · {{ zh?'异常':'Issues' }} {{ g.issueCount }}
      </option>
    </select>
    <button v-if="selected.length" class="btn btn-secondary py-1 text-xs" type="button" :disabled="running" @click="start(selected)">
      <Icon name="refresh" size="sm" :class="running && 'motion-safe:animate-spin'" />{{ zh?'同步上游模型':'Sync models' }} ({{ selected.length }})
    </button>
    <button v-if="results.length" type="button" class="font-medium text-primary-600" @click="open=true">
      {{ zh?'同步结果':'Results' }} {{ finished }}/{{ results.length }} · {{ zh?'失败':'Failed' }} {{ failures.length }}
    </button>
    <BaseDialog :show="open" :title="zh?'上游模型同步':'Model sync'" @close="open=false">
      <div class="mb-3 flex gap-2">
        <button v-if="running" class="btn btn-secondary" type="button" @click="stop">{{ zh?'停止排队':'Stop queue' }}</button>
        <button v-else-if="failures.length" type="button" class="btn btn-secondary" @click="start(failures, true)">{{ zh?'仅重试失败账号':'Retry failed' }} ({{ failures.length }})</button>
        <button v-if="!running" class="btn btn-secondary" type="button" @click="clear">{{ zh?'清除结果':'Clear results' }}</button>
      </div>
      <div class="max-h-80 divide-y overflow-y-auto text-sm dark:divide-dark-600">
        <div v-for="r in results" :key="r.id" class="flex justify-between gap-2 py-2">
          <span class="truncate">#{{ r.id }} {{ r.name }}</span>
          <span class="shrink-0" :class="r.state==='failed'?'text-red-500':'text-gray-500'">{{ zh ? labels[r.state] : r.state }}{{ r.count ? ` +${r.count}`:'' }}</span>
        </div>
      </div>
    </BaseDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import type { AccountListItem } from '@/types'
import { groupAccountsByUpstream } from '@/utils/accountUpstreamGroup'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'

const props = defineProps<{ rows:AccountListItem[]; selected:number[] }>()
const emit = defineEmits<{ select:[ids:number[]]; updated:[] }>()
const { locale }=useI18n()
const zh=computed(()=>locale.value.startsWith('zh'))
const groups=computed(()=>groupAccountsByUpstream(props.rows))
function selectHost(e:Event) {
  const select=e.target as HTMLSelectElement
  const group=groups.value.find(g=>g.key===select.value)
  if(group) emit('select',group.accounts.map(a=>a.id))
  select.value=''
}
const labels={ pending:'等待', running:'同步中', saved:'已保存', current:'无变化', empty:'未获得有效目录', changed:'配置已更改', failed:'失败', stopped:'已停止' }
type Result={id:number; name:string; state:keyof typeof labels; count?:number}
const results=ref<Result[]>([])
const open=ref(false)
const running=ref(false)
const failures=computed(()=>results.value.filter(r=>r.state==='failed').map(r=>r.id))
const finished=computed(()=>results.value.filter(r=>!['pending','running'].includes(r.state)).length)
let stopped=false
let disposed=false
function stop(){ stopped=true }
function clear(){ open.value=false; results.value=[] }
onBeforeUnmount(()=>{ disposed=true; stop() })
async function start(ids:number[],retry=false){
  if (running.value || !ids.length) return
  const selected=new Set(ids)
  if (!window.confirm(zh.value ? `为 ${selected.size} 个账号分别补充上游模型？保留原映射，已有白名单可能扩大。` : `Add upstream models to ${selected.size} accounts? Existing mappings are retained.`)) return
  if(!retry) results.value=Array.from(selected,id=>({ id,name:'',state:'pending' }))
  const queue=results.value.filter(r=>selected.has(r.id))
  for(const row of queue) row.state='pending'
  running.value=open.value=true
  stopped=false
  let next=0
  const worker=async ()=>{
    while(!stopped && next<queue.length){
      const row=queue[next++]
      row.state='running'
      try {
        const a=await adminAPI.accounts.getById(row.id)
        row.name=a.name
        const catalog=await adminAPI.accounts.syncUpstreamModels(row.id)
        const models=[...new Set(catalog.models.map(m=>m.trim()).filter(m=>m && !['__proto__','prototype','constructor'].includes(m)))]
        if(!models.length || catalog.discovery_source==='configured_fallback' || catalog.warnings?.length){ row.state='empty'; continue }
        const old=a.credentials?.model_mapping
        if(old && (typeof old!=='object' || Array.isArray(old))) throw new Error('Invalid mapping')
        const mapping:Record<string,unknown>={...(old as Record<string,unknown>)}
        const additions=models.filter(m=>!Object.prototype.hasOwnProperty.call(mapping,m))
        if(!additions.length){ row.state='current'; continue }
        for(const m of additions) mapping[m]=m
        const fresh=await adminAPI.accounts.getById(row.id)
        if(fresh.updated_at!==a.updated_at || JSON.stringify(fresh.credentials?.model_mapping)!==JSON.stringify(old)){ row.state='changed'; continue }
        // Bulk update merges credential fields without resubmitting redacted secrets.
        const result=await adminAPI.accounts.bulkUpdate([row.id],{credentials:{model_mapping:mapping}})
        if(result.success!==1) throw new Error('Update failed')
        row.state='saved'
        row.count=additions.length
      } catch { row.state='failed' }
    }
  }
  try { await Promise.all([worker(),worker(),worker()]) }
  finally {
    for(const row of queue) if(row.state==='pending') row.state='stopped'
    running.value=false
    if(!disposed && queue.some(r=>r.state==='saved')) emit('updated')
  }
}
</script>
