<template>
  <button type="button" class="font-medium text-primary-600" @click="edit">{{ zh?'账号与上下文':'Accounts & context' }}</button>
  <BaseDialog :show="open" :title="zh?'密钥策略':'Key policy'" @close="close">
    <label class="block text-sm">{{ zh?'估算输入上限（Token，0 不限制）':'Estimated input tokens (0 = unlimited)' }}
      <input v-model.number="limit" class="input mt-1" type="number" min="0" max="10000000" :disabled="!ready || saving" />
    </label>
    <div class="mb-2 mt-4 flex items-center justify-between text-sm">
      <span>{{ zh?'指定上游账号':'Allowed accounts' }} · {{ ids.length || (zh?'不限制':'Unrestricted') }}</span>
      <button type="button" class="text-primary-600" :disabled="!ids.length || saving" @click="ids=[]">{{ zh?'清空':'Clear' }}</button>
    </div>
    <div class="mb-2 flex flex-wrap gap-1">
      <button v-for="id in ids" :key="id" class="rounded bg-gray-100 px-2 py-1 text-xs dark:bg-dark-700" type="button" :disabled="saving" @click="ids=ids.filter(x=>x!==id)">#{{ id }} ×</button>
    </div>
    <input v-model.trim="search" type="search" class="input" :placeholder="zh?'搜索账号':'Search accounts'" @input="queueSearch" />
    <div class="mt-2 max-h-56 overflow-y-auto">
      <label v-for="a in options" :key="a.id" class="flex items-center gap-2 py-1.5 text-sm">
        <input v-model="ids" type="checkbox" :value="a.id" :disabled="!ready || saving || (ids.length>=100 && !ids.includes(a.id))" />
        <span class="truncate">{{ a.name }}</span><span class="ml-auto text-xs text-gray-500">#{{ a.id }} · {{ a.platform }}</span>
      </label>
    </div>
    <p v-if="error" class="my-2 text-sm text-red-600">{{ zh?'加载或保存失败，请重试':'Request failed. Retry.' }}</p>
    <template #footer>
      <button class="btn btn-secondary" type="button" @click="close">{{ t('common.cancel') }}</button>
      <button class="btn btn-primary" type="button" :disabled="!ready || saving || !Number.isInteger(limit) || limit<0 || limit>10000000" @click="save">{{ t('common.save') }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref,computed,onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import { adminAPI } from '@/api'
import BaseDialog from '@/components/common/BaseDialog.vue'
import type { AccountListItem } from '@/types'
const props=defineProps<{keyId:number;group?:number|null}>()
const {t,locale}=useI18n()
const zh=computed(()=>locale.value.startsWith('zh'))
const path=computed(()=>`/admin/api-keys/${props.keyId}/route-policy`)
const open=ref(false),ready=ref(false),saving=ref(false),error=ref(false),limit=ref(0),search=ref('')
const ids=ref<number[]>([]),options=ref<AccountListItem[]>([])
let timer:ReturnType<typeof setTimeout>|undefined
let revision=0,query=0
function close(){clearTimeout(timer);revision++;query++;open.value=false}
onBeforeUnmount(close)
async function loadOptions(){
  const n=++query
  try{
    const result=await adminAPI.accounts.list(1,100,{search:search.value,group:props.group?String(props.group):undefined,lite:'1'})
    if(query===n)options.value=result.items
  }catch{if(query===n)error.value=true}
}
function queueSearch(){clearTimeout(timer);timer=setTimeout(loadOptions,250)}
async function edit(){
  const n=++revision
  ready.value=error.value=false
  search.value=''
  open.value=true
  ids.value=[];options.value=[];limit.value=0
  void loadOptions()
  try{
    const {data}=await apiClient.get<{account_ids:number[]|null;max_input_tokens:number}>(path.value)
    if(n!==revision)return
    ids.value=data.account_ids||[]
    limit.value=data.max_input_tokens
    ready.value=true
  } catch{if(n===revision)error.value=true}
}
async function save(){
  if(!ready.value || saving.value)return
  const n=revision
  saving.value=true
  try{
    await apiClient.put(path.value,{account_ids:ids.value,max_input_tokens:limit.value})
    if(n===revision)close()
  } catch{if(n===revision)error.value=true}
  finally{saving.value=false}
}
</script>
