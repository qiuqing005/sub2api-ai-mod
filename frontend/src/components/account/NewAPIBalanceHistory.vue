<template>
  <details class="disclosure min-w-0 text-sm" @toggle="toggle">
    <summary class="cursor-pointer font-medium text-gray-700 dark:text-gray-200">{{ t('admin.accounts.upstreamBilling.history') }}</summary>
    <div class="space-y-2 pt-2">
    <p v-if="loading" role="status">{{ t('common.loading') }}</p>
    <div v-else-if="failed" role="alert">
      {{ t('admin.accounts.upstreamBilling.historyError') }}
      <button type="button" class="btn btn-secondary btn-sm" @click="load">{{ t('common.retry') }}</button>
    </div>
    <p v-else-if="!items.length">{{ t('admin.accounts.upstreamBilling.historyEmpty') }}</p>
    <template v-else>
      <p v-if="items[0].last_success_at" class="text-xs text-gray-600 dark:text-gray-300">
        {{ t('admin.accounts.upstreamBilling.lastRead') }}: {{ date(items[0].last_success_at) }}
      </p>
      <div class="max-h-64 overflow-auto">
        <table class="w-full text-left text-xs tabular-nums">
          <thead><tr>
            <th scope="col">{{ t('admin.accounts.upstreamBilling.readTime') }}</th>
            <th scope="col">{{ t('admin.accounts.upstreamBilling.wallet') }}</th>
            <th scope="col">{{ t('admin.accounts.upstreamBilling.keyRemaining') }}</th>
          </tr></thead>
          <tbody><tr v-for="s in items" :key="s.observed_at" class="border-t border-gray-200 dark:border-dark-600">
            <td class="py-2">{{ date(s.observed_at) }}<span v-if="s.status !== 'ok'" class="block">{{ t('admin.accounts.upstreamBilling.historyError') }} {{ s.http_status || '' }}</span></td>
            <td>{{ amount(s.reading?.wallet_remaining,s.reading) }}</td>
            <td>{{ keyAmount(s.reading) }}</td>
          </tr></tbody>
        </table>
      </div>
    </template>
    </div>
  </details>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { newAPIBalanceHistory } from '@/api/admin/accounts'
import { useNewAPIBalanceFormat } from '@/composables/useNewAPIBalanceFormat'
import type { NewAPIBalanceSample } from '@/types'

const props=defineProps<{accountId:number}>()
const {t,locale}=useI18n()
const items=ref<NewAPIBalanceSample[]>([]), loading=ref(false), failed=ref(false), open=ref(false)
let active:AbortController|undefined
function date(value:string) {return new Date(value).toLocaleString(locale.value)}
const { amount, keyAmount } = useNewAPIBalanceFormat()
async function load(){
  active?.abort()
  const ctrl=new AbortController();active=ctrl;loading.value=true;failed.value=false;items.value=[]
  try{const rows=await newAPIBalanceHistory(props.accountId,ctrl.signal);if(!ctrl.signal.aborted)items.value=rows}
  catch {if(!ctrl.signal.aborted)failed.value=true}
  finally{if(active===ctrl)loading.value=false}
}
function toggle(e:Event){
  open.value=(e.currentTarget as HTMLDetailsElement).open
  if(open.value)void load();else active?.abort()
}
watch(()=>props.accountId,()=>{active?.abort();items.value=[];if(open.value)void load()})
onBeforeUnmount(()=>active?.abort())
</script>
