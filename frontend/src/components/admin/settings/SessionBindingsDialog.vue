<template>
  <BaseDialog :show="true" width="wide" :title="tr('会话绑定', 'Session bindings')" :close-on-escape="!pending && !busy" @close="close">
    <div class="space-y-4 text-sm text-gray-800 dark:text-gray-100">
      <div class="flex flex-wrap items-end gap-2">
        <label class="min-w-24 flex-1 text-xs">{{ tr('账号 ID', 'Account ID') }}
          <input v-model="account" class="input input-sm mt-1 w-full" type="number" min="1" :disabled="busy" @keydown.enter.prevent="reload" />
        </label>
        <label class="min-w-24 flex-1 text-xs">{{ tr('分组 ID', 'Group ID') }}
          <input v-model="group" class="input input-sm mt-1 w-full" type="number" min="0" :disabled="busy" @keydown.enter.prevent="reload" />
        </label>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="busy" :title="tr('查询绑定', 'Find bindings')" @click="reload"><Icon name="refresh" size="sm" /></button>
        <button type="button" class="btn btn-secondary btn-sm text-red-600" :disabled="busy || !filter.account_id || changed" @click="confirmAccount">
          {{ tr('按账号解绑', 'Detach account') }}
        </button>
      </div>
      <p v-if="error" role="alert" class="text-red-600">{{ error }}</p>
      <p v-if="notice" role="status" class="text-primary-600">{{ notice }}</p>
      <div class="divide-y divide-gray-100 dark:divide-dark-700">
        <div v-for="item in rows" :key="item.session" class="flex flex-wrap items-center justify-between gap-2 py-2">
          <div class="min-w-0">
            <code class="text-xs font-semibold">{{ item.session }}</code>
            <div class="text-xs text-gray-500 dark:text-gray-400">{{ kindLabel(item.kind) }} · {{ tr('分组', 'Group') }} #{{ item.group_id }} · {{ tr('账号', 'Account') }} #{{ item.account_id }}</div>
          </div>
          <div class="flex items-center gap-3">
            <span class="text-xs tabular-nums text-gray-500">TTL {{ item.ttl_seconds }}s</span>
            <button type="button" class="btn btn-secondary btn-sm" :disabled="busy || changed" @click="confirmSession(item)">{{ tr('解绑', 'Detach') }}</button>
          </div>
        </div>
      </div>
      <p v-if="!rows.length && !error" class="py-4 text-center text-gray-500" role="status">
        {{ busy ? tr('读取中…', 'Loading…') : next ? tr('此批次没有匹配项', 'No matches in this batch') : tr('没有匹配的会话', 'No matching sessions') }}
      </p>
      <button v-if="next" type="button" class="btn btn-secondary w-full" :disabled="busy || changed" @click="readPage(next)">{{ tr('继续查询', 'Load more') }}</button>
    </div>
  </BaseDialog>
  <ConfirmDialog :show="!!pending" :title="tr('确认解绑', 'Confirm detachment')" :message="confirmation" danger @cancel="pending = null" @confirm="detach" />
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { useStepUp, isStepUpCancelled } from '@/composables/useStepUp'
import { listBindings, detachBindings, type StickyBinding, type BindingFilter, type DetachFilter } from '@/api/admin/gatewayEnhancements'

const emit = defineEmits<{close: []}>()
const { locale } = useI18n()
const tr = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const kindLabel = (kind: string) => ({openai: 'OpenAI', openai_legacy: 'OpenAI (legacy)', gemini: 'Gemini', generic: tr('通用', 'General')}[kind] ?? kind)
const account = ref<number | ''>('')
const group = ref<number | ''>('')
const filter = ref<BindingFilter>({})
const changed = computed(() => (account.value === '' ? undefined : account.value) !== filter.value.account_id ||
  (group.value === '' ? undefined : group.value) !== filter.value.group_id)
const busy = ref(false)
const rows = ref<StickyBinding[]>([])
const next = ref('')
const notice = ref('')
const error = ref('')
const pending = ref<DetachFilter | null>(null)
const stepUp = useStepUp()
const confirmation = computed(() => {
  const p = pending.value
  if (!p) return ''
  const where = p.group_id === undefined ? tr('所有分组', 'All groups') : `${tr('分组', 'Group')} #${p.group_id}`
  return `${where} · ${tr('账号', 'Account')} #${p.account_id} · ${p.session ?? tr('全部调度绑定', 'All routing bindings')}`
})
function close() { if (!busy.value && !pending.value) emit('close') }
function confirmSession(item: StickyBinding) {
  pending.value = { scope: 'session', account_id: item.account_id, group_id: item.group_id, session: item.session }
}
function confirmAccount() {
  if (!changed.value && filter.value.account_id) pending.value = { ...filter.value, account_id: filter.value.account_id, scope: 'account' }
}
async function readPage(cursor = '') {
  busy.value = true
  error.value = ''
  if (!cursor) { rows.value = []; next.value = '' }
  try {
    const page = await listBindings({ ...filter.value, cursor })
    const merged = new Map(rows.value.map(row => [row.session, row]))
    for (const item of page.items) merged.set(item.session, item)
    rows.value = [...merged.values()]
    next.value = page.next
  } catch {
    error.value = tr('读取会话失败', 'Could not load bindings')
  } finally { busy.value = false }
}
function reload() {
  if (busy.value) return
  if ((account.value !== '' && (!Number.isSafeInteger(account.value) || account.value <= 0)) ||
    (group.value !== '' && (!Number.isSafeInteger(group.value) || group.value < 0))) {
    error.value = tr('账号和分组 ID 必须是有效整数', 'Enter valid integer IDs')
    return
  }
  notice.value = ''
  filter.value = { account_id: account.value === '' ? undefined : account.value, group_id: group.value === '' ? undefined : group.value }
  return readPage()
}
async function detach() {
  const target = pending.value
  pending.value = null
  if (!target || busy.value) return
  busy.value = true
  notice.value = error.value = ''
  let count = 0
  try {
    let cursor = ''
    let pages = 0
    do {
      const page = await stepUp.run(() => detachBindings({ ...target, cursor }))
      count += page.detached
      cursor = page.next
      if (++pages >= 256 && cursor) throw new Error('Scan limit')
    } while (cursor)
    notice.value = count ? `${tr('已解除绑定', 'Detached')}: ${count}` : tr('绑定已变化或过期', 'Binding changed or expired')
    await readPage()
  } catch (e) {
    if (!isStepUpCancelled(e) || count) error.value = tr(`已解绑 ${count} 条，操作中断，请重新查询`, `Stopped after ${count} detachments. Refresh the list.`)
  } finally { busy.value = false }
}
onMounted(reload)
</script>
