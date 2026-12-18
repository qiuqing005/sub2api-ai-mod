<template>
  <div :class="flat ? 'p-3 sm:px-4' : 'card p-6'" data-testid="usage-filters">
    <div>
      <div class="grid min-w-0 grid-cols-2 gap-2 lg:grid-cols-4 lg:gap-3">
        <!-- User Search -->
        <div ref="userSearchRef" class="usage-filter-dropdown relative min-w-0">
          <label class="input-label">{{ t('admin.usage.userFilter') }}</label>
          <input
            v-model="userKeyword"
            type="text"
            class="input pr-8"
            :placeholder="t('admin.usage.searchUserPlaceholder')"
            :title="t('usage.workbench.byNumber')"
            @input="debounceUserSearch"
            @focus="showUserDropdown = true"
            @keydown.esc="showUserDropdown = false"
            @keydown.enter.prevent="submitSearch('user')"
          />
          <button
            v-if="filters.user_id || userKeyword"
            type="button"
            @click="clearUser"
            class="absolute right-1 top-7 p-1.5 text-gray-400"
            :aria-label="t('usage.workbench.clearSearch')"
          >
            <Icon name="x" size="sm" />
          </button>
          <div
            v-if="showUserDropdown && userResults.length"
            class="absolute z-50 mt-1 max-h-60 w-full min-w-[min(17rem,75vw)] overflow-auto rounded-lg border bg-white shadow-lg dark:bg-dark-800"
          >
            <button
              v-for="u in userResults"
              :key="u.id"
              type="button"
              @click="selectUser(u)"
              class="w-full px-4 py-2 text-left hover:bg-gray-100 dark:hover:bg-dark-700"
            >
              <span>{{ u.email }}<span v-if="u.deleted" class="ml-1 text-xs text-gray-400">（{{ t('admin.usage.userDeletedBadge') }}）</span></span>
              <span class="ml-2 text-xs text-gray-400">#{{ u.id }}</span>
            </button>
          </div>
        </div>

        <!-- Model Filter -->
        <div class="min-w-0">
          <label class="input-label">{{ t('usage.model') }}</label>
          <Select v-model="filters.model" :options="modelOptions" searchable @change="emitChange" />
        </div>

        <!-- Account Filter -->
        <div ref="accountSearchRef" class="usage-filter-dropdown relative min-w-0">
          <label class="input-label">{{ t('admin.usage.account') }}</label>
          <input
            v-model="accountKeyword"
            type="text"
            class="input pr-8"
            :placeholder="t('admin.usage.searchAccountPlaceholder')"
            :title="t('usage.workbench.byNumber')"
            @input="debounceAccountSearch"
            @focus="showAccountDropdown = true"
            @keydown.esc="showAccountDropdown = false"
            @keydown.enter.prevent="submitSearch('account')"
          />
          <button
            v-if="filters.account_id || accountKeyword"
            type="button"
            @click="clearAccount"
            class="absolute right-1 top-7 p-1.5 text-gray-400"
            :aria-label="t('usage.workbench.clearSearch')"
          >
            <Icon name="x" size="sm" />
          </button>
          <div
            v-if="showAccountDropdown && accountResults.length"
            class="absolute z-50 mt-1 max-h-60 w-full overflow-auto rounded-lg border bg-white shadow-lg dark:bg-dark-800"
          >
            <button
              v-for="a in accountResults"
              :key="a.id"
              type="button"
              @click="selectAccount(a)"
              class="w-full px-4 py-2 text-left hover:bg-gray-100 dark:hover:bg-dark-700"
            >
              <span class="truncate">{{ a.name }}</span>
              <span class="ml-2 text-xs text-gray-400">#{{ a.id }}</span>
            </button>
          </div>
        </div>

        <div v-if="mode !== 'cleanup'" class="min-w-0" data-testid="retry-filter">
          <label class="input-label">{{ t('usage.retry') }}</label>
          <Select v-model="filters.has_retries" :options="retryOptions" @change="emitChange" />
        </div>
      </div>

      <ExpandablePanel :open="advanced" keep-mounted class="grid grid-cols-2 gap-2 pt-2 lg:grid-cols-4 lg:gap-3 lg:pt-3">
        <!-- API Key Search -->
        <div ref="apiKeySearchRef" class="usage-filter-dropdown relative min-w-0">
          <label class="input-label">{{ t('usage.apiKeyFilter') }}</label>
          <input
            v-model="apiKeyKeyword"
            type="text"
            class="input pr-8"
            :placeholder="t('admin.usage.searchApiKeyPlaceholder')"
            :title="t('usage.workbench.byNumber')"
            @input="debounceApiKeySearch"
            @focus="onApiKeyFocus"
            @keydown.esc="showApiKeyDropdown = false"
            @keydown.enter.prevent="submitSearch('key')"
          />
          <button
            v-if="filters.api_key_id || apiKeyKeyword"
            type="button"
            @click="onClearApiKey"
            class="absolute right-1 top-7 p-1.5 text-gray-400"
            :aria-label="t('usage.workbench.clearSearch')"
          >
            <Icon name="x" size="sm" />
          </button>
          <div
            v-if="showApiKeyDropdown && apiKeyResults.length > 0"
            class="absolute z-50 mt-1 max-h-60 w-full overflow-auto rounded-lg border bg-white shadow-lg dark:bg-dark-800"
          >
            <button
              v-for="k in apiKeyResults"
              :key="k.id"
              type="button"
              @click="selectApiKey(k)"
              class="w-full px-4 py-2 text-left hover:bg-gray-100 dark:hover:bg-dark-700"
            >
              <span class="truncate">{{ k.name || `#${k.id}` }}</span>
              <span class="ml-2 text-xs text-gray-400">#{{ k.id }}</span>
            </button>
          </div>
        </div>
        <div v-if="mode === 'usage'" class="min-w-0">
          <label class="input-label" for="usage-request-id">{{ t('usage.workbench.requestId') }}</label>
          <input id="usage-request-id" v-model.trim="filters.request_id" type="search" maxlength="256" autocomplete="off"
            class="input" :placeholder="t('usage.workbench.requestHint')" @keydown.enter.prevent="submitQuery" />
        </div>
        <div v-if="mode !== 'errors'" class="min-w-0">
          <label class="input-label">{{ t('usage.type') }}</label>
          <Select v-model="filters.request_type" :options="requestTypeOptions" @change="emitChange" />
        </div>

        <!-- Native compaction is independent of the transport request type. -->
        <div v-if="mode !== 'errors' && mode !== 'cleanup'" data-testid="compaction-filter" class="min-w-0">
          <label class="input-label">{{ t('usage.compactionFilter') }}</label>
          <Select v-model="filters.native_compaction_v2" :options="compactionOptions" @change="emitChange" />
        </div>

        <!-- Billing Type Filter (usage only) -->
        <div v-if="mode !== 'errors'" class="min-w-0">
          <label class="input-label">{{ t('admin.usage.billingType') }}</label>
          <Select v-model="filters.billing_type" :options="billingTypeOptions" @change="emitChange" />
        </div>

        <!-- Billing Mode Filter (usage only；用户排行的 user-breakdown 接口不支持该维度) -->
        <div v-if="mode === 'usage'" class="min-w-0">
          <label class="input-label">{{ t('admin.usage.billingMode') }}</label>
          <Select v-model="filters.billing_mode" :options="billingModeOptions" @change="emitChange" />
        </div>
        <div v-if="mode === 'usage'" class="min-w-0">
          <label class="input-label">{{ t('admin.usage.upstreamModelAudit') }}</label>
          <Select v-model="filters.upstream_model_mismatch" :options="upstreamModelMismatchOptions" @change="emitChange" />
        </div>

        <!-- Error Phase Filter (errors only) -->
        <div v-if="mode === 'errors'" class="min-w-0">
          <label class="input-label">{{ t('admin.ops.errorLog.type') }}</label>
          <Select v-model="filters.error_phase" :options="errorPhaseOptions" @change="emitChange" />
        </div>

        <!-- Error Category Filter (errors only) -->
        <div v-if="mode === 'errors'" class="min-w-0">
          <label class="input-label">{{ t('usage.errors.category') }}</label>
          <Select v-model="filters.error_category" :options="errorCategoryOptions" @change="emitChange" />
        </div>

        <!-- Status Code Filter (errors only) -->
        <div v-if="mode === 'errors'" class="min-w-0">
          <label class="input-label">{{ t('admin.ops.errorLog.status') }}</label>
          <Select v-model="filters.status_code" :options="statusCodeOptions" @change="emitChange" />
        </div>

        <!-- Group Filter -->
        <div class="min-w-0">
          <label class="input-label">{{ t('admin.usage.group') }}</label>
          <Select v-model="filters.group_id" :options="groupOptions" searchable @change="emitChange" />
        </div>

      </ExpandablePanel>

      <div v-if="showActions" class="usage-actions mt-3 flex w-full flex-wrap items-center gap-1 sm:gap-1.5">
        <button v-if="manual" type="button" class="inline-flex min-h-9 items-center gap-1 text-sm text-primary-600 dark:text-primary-400"
          :aria-expanded="advanced" data-testid="usage-filters-advanced-toggle" @click="advanced = !advanced">
          <Icon name="filter" size="sm" /><span class="hidden sm:inline">{{ t('usage.workbench.advanced') }}</span><span class="sm:hidden">{{ t('usage.workbench.filters') }}</span>
          <span v-if="advancedCount" class="rounded-full bg-primary-100 px-1.5 text-xs text-primary-800">{{ advancedCount }}</span>
          <Icon name="chevronDown" size="xs" class="disclosure-arrow" :class="advanced && 'rotate-180'" />
        </button>
        <span v-if="pending" class="text-xs text-amber-700 dark:text-amber-400 max-sm:sr-only">{{ t('usage.workbench.changed') }}</span>
        <div class="flex-1"></div>
        <button v-if="manual" type="button" data-testid="usage-query" class="btn btn-primary" :class="pending && 'ring-2 ring-teal-300'" @click="submitQuery">
          <Icon name="search" size="sm" />{{ t('usage.workbench.query') }}
        </button>
        <button type="button" :aria-label="t('common.refresh')" :title="t('common.refresh')" :disabled="pending" class="btn btn-secondary px-2" @click="$emit('refresh')">
          <Icon name="refresh" size="sm" />
        </button>
        <button type="button" class="btn btn-secondary px-2" :aria-label="t('common.reset')" :title="t('common.reset')" @click="reset">
          <Icon name="xCircle" size="sm" /><span class="max-sm:hidden">{{ t('common.reset') }}</span>
        </button>
        <button v-if="mode === 'usage'" type="button" :disabled="pending || filters.has_retries != null || !!filters.request_id || filters.native_compaction_v2 != null || filters.billing_mode != null || filters.upstream_model_mismatch != null"
          :title="t('admin.usage.cleanup.button')" :aria-label="t('admin.usage.cleanup.button')" class="p-2 text-gray-500 enabled:hover:text-red-600 disabled:opacity-40" @click="$emit('cleanup')">
          <Icon name="trash" size="sm" />
        </button>
        <template v-if="mode === 'usage' && !manual">
          <button type="button" @click="$emit('export')" :disabled="exporting" class="btn btn-primary">
            {{ t('usage.exportExcel') }}
          </button>
          <button type="button" @click="$emit('export', 'csv')" :disabled="exporting" class="btn btn-secondary">
            {{ t('usage.exportCsv') }}
          </button>
        </template>
        <slot name="after-reset" />
      </div>
      <p v-if="manual && unresolved" role="status" class="mt-3 text-xs text-amber-700 dark:text-amber-400">
        {{ t('usage.workbench.chooseResult') }}
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, onMounted, onUnmounted, watch, computed } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import { COMMON_ERROR_STATUS_CODES } from '@/utils/errorBadges'
import type { SimpleApiKey, SimpleUser } from '@/api/admin/usage'

type ModelValue = Record<string, any>

interface Props {
  modelValue: ModelValue
  exporting: boolean
  startDate: string
  endDate: string
  showActions?: boolean
  manual?: boolean
  modelOptions?: string[]
  /**
   * errors 模式:隐藏用量专属字段/按钮,显示错误类型+状态码(错误请求 tab 用)
   * ranking 模式:同 usage 但隐藏计费模式筛选与清理/导出按钮(用户排行 tab 用)
   * cleanup 模式:只显示清理接口支持的筛选项(清理弹窗用)
   */
  // cleanup: 清理弹窗复用这张筛选条，但删除任务的 payload 只认其中一部分维度，
  // 不支持的维度必须不渲染——显示了却不生效，在不可逆删除上就是删多。
  mode?: 'usage' | 'errors' | 'ranking' | 'cleanup'
  /** 嵌入统一卡片内使用：去掉自身卡片外观 */
  flat?: boolean
}

const props = withDefaults(defineProps<Props>(), {
  showActions: true,
  mode: 'usage',
  flat: false
})
const emit = defineEmits([
  'update:modelValue',
  'change',
  'pending',
  'refresh',
  'reset',
  'export',
  'cleanup'
])

const { t } = useI18n()
const draft = ref<ModelValue>({ ...props.modelValue })
const filters = computed(() => props.manual ? draft.value : props.modelValue)
const advanced = ref(!props.manual)
const advancedCount = computed(() => {
  const keys = ['api_key_id', 'group_id']
  if (props.mode === 'errors') keys.push('error_phase', 'error_category', 'status_code')
  else keys.push('request_type', 'native_compaction_v2', 'billing_type')
  if (props.mode === 'usage') keys.push('request_id', 'billing_mode', 'upstream_model_mismatch')
  return keys.filter(k => filters.value[k] != null && filters.value[k] !== '').length
})
const editing = ref({ user: false, key: false, account: false })
const unresolved = computed(() => Object.values(editing.value).some(Boolean))
const pending = computed(() => props.manual && (unresolved.value || Object.keys(draft.value).some(k =>
  (draft.value[k] ?? '') !== (props.modelValue[k] ?? ''))))
watch(pending, value => emit('pending', value))
watch(() => props.modelValue, (value, old) => {
  if (!props.manual) return
  if (value.start_date !== old.start_date || value.end_date !== old.end_date) {
    if (Object.keys({ ...old, ...value }).every(k => k === 'start_date' || k === 'end_date' || old[k] === value[k])) {
      draft.value.start_date = value.start_date
      draft.value.end_date = value.end_date
      return
    }
  }
  draft.value = { ...value }
})

const userSearchRef = ref<HTMLElement | null>(null)
const apiKeySearchRef = ref<HTMLElement | null>(null)
const accountSearchRef = ref<HTMLElement | null>(null)

const userKeyword = ref('')
const userResults = ref<SimpleUser[]>([])
const showUserDropdown = ref(false)
let userSearchTimeout: ReturnType<typeof setTimeout> | null = null
let userSearchSequence = 0

const apiKeyKeyword = ref('')
const apiKeyResults = ref<SimpleApiKey[]>([])
const showApiKeyDropdown = ref(false)
let apiKeySearchTimeout: ReturnType<typeof setTimeout> | null = null
let apiKeySearchSequence = 0

interface SimpleAccount {
  id: number
  name: string
}
const accountKeyword = ref('')
const accountResults = ref<SimpleAccount[]>([])
const showAccountDropdown = ref(false)
let accountSearchTimeout: ReturnType<typeof setTimeout> | null = null
let accountSearchSequence = 0

const modelOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('admin.usage.allModels') },
  ...(props.modelOptions ?? []).map((m) => ({ value: m, label: m })),
])
const groupOptions = ref<SelectOption[]>([{ value: null, label: t('admin.usage.allGroups') }])

const requestTypeOptions = ref<SelectOption[]>([
  { value: null, label: t('admin.usage.allTypes') },
  { value: 'ws_v2', label: t('usage.ws') },
  { value: 'live', label: t('usage.live') },
  { value: 'stream', label: t('usage.stream') },
  { value: 'sync', label: t('usage.sync') },
  { value: 'cyber', label: t('usage.cyber') }
])

const retryOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.retryAll') },
  { value: true, label: t('usage.withRetries') },
  { value: false, label: t('usage.withoutRetries') },
])

const compactionOptions = ref<SelectOption[]>([
  { value: null, label: t('usage.allCompactionTypes') },
  { value: true, label: t('usage.compactionOnly') }
])

const billingTypeOptions = ref<SelectOption[]>([
  { value: null, label: t('admin.usage.allBillingTypes') },
  { value: 0, label: t('admin.usage.billingTypeBalance') },
  { value: 1, label: t('admin.usage.billingTypeSubscription') }
])

// 错误类型对应后端 phase 参数(与错误表"类型"徽章同语义)
const errorPhaseOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('admin.usage.allTypes') },
  { value: 'upstream', label: t('admin.ops.errorLog.typeUpstream') },
  { value: 'account_auth', label: t('admin.ops.errorLog.typeAccountAuth') },
  { value: 'request', label: t('admin.ops.errorLog.typeRequest') },
  { value: 'auth', label: t('admin.ops.errorLog.typeAuth') },
  { value: 'routing', label: t('admin.ops.errorLog.typeRouting') },
  { value: 'internal', label: t('admin.ops.errorLog.typeInternal') },
])

// 分类码同用户端 /usage 错误筛选;"other" 无法反查为过滤条件,刻意不列
const errorCategoryCodes = ['auth', 'rate_limit', 'quota', 'invalid_request', 'service_unavailable', 'upstream', 'internal', 'cyber']

const errorCategoryOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.errors.allCategories') },
  ...errorCategoryCodes.map((c) => ({ value: c, label: t('usage.errors.categories.' + c) })),
])

const statusCodeOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.errors.allStatuses') },
  ...COMMON_ERROR_STATUS_CODES.map((c) => ({ value: c, label: String(c) })),
])

const billingModeOptions = ref<SelectOption[]>([
  { value: null, label: t('admin.usage.allBillingModes') },
  { value: 'token', label: t('admin.usage.billingModeToken') },
  { value: 'per_request', label: t('admin.usage.billingModePerRequest') },
  { value: 'image', label: t('admin.usage.billingModeImage') },
  { value: 'video', label: t('admin.usage.billingModeVideo') }
])

const upstreamModelMismatchOptions = ref<SelectOption[]>([
  { value: null, label: t('admin.usage.allUpstreamModelAudit') },
  { value: true, label: t('admin.usage.upstreamModelMismatchOnly') },
  { value: false, label: t('admin.usage.upstreamModelMatchedOnly') }
])

const emitChange = () => { if (!props.manual) emit('change') }
function submitQuery() {
  if (props.manual && unresolved.value) {
    for (const kind of ['user', 'key', 'account'] as const) {
      if (!editing.value[kind]) continue
      if (kind === 'user' && userResults.value.length === 1) selectUser(userResults.value[0])
      if (kind === 'key' && apiKeyResults.value.length === 1) selectApiKey(apiKeyResults.value[0])
      if (kind === 'account' && accountResults.value.length === 1) selectAccount(accountResults.value[0])
    }
    if (unresolved.value) return
  }
  if (props.manual) emit('update:modelValue', { ...draft.value })
  emit('change')
}
function submitSearch(kind: 'user' | 'key' | 'account') {
  if (kind === 'user' && showUserDropdown.value && userResults.value.length === 1) selectUser(userResults.value[0])
  if (kind === 'key' && showApiKeyDropdown.value && apiKeyResults.value.length === 1) selectApiKey(apiKeyResults.value[0])
  if (kind === 'account' && showAccountDropdown.value && accountResults.value.length === 1) selectAccount(accountResults.value[0])
  if (props.manual) submitQuery()
}
function reset() {
  editing.value = { user: false, key: false, account: false }
  if (props.manual) draft.value = {}
  clearPendingUserSearch()
  clearApiKey()
  clearAccountSearch()
  userKeyword.value = accountKeyword.value = ''
  userResults.value = []
  accountResults.value = []
  showUserDropdown.value = showAccountDropdown.value = false
  emit('reset')
}

const clearPendingUserSearch = () => {
  if (userSearchTimeout) {
    clearTimeout(userSearchTimeout)
    userSearchTimeout = null
  }
  userSearchSequence += 1
}

function explicitID(text: string) {
  const value = text.trim()
  if (!props.manual || !/^#[1-9]\d*$/.test(value)) return
  const n = Number(value.slice(1))
  if (Number.isSafeInteger(n)) return n
}

const debounceUserSearch = () => {
  clearPendingUserSearch()
  userResults.value = []
  showUserDropdown.value = true
  const query = userKeyword.value.trim()
  if (props.manual) {
    editing.value.user = !!query
    if (!query) return clearUser()
    const id = explicitID(query)
    if (id) return void selectUser({ id, email: query, deleted: false })
  }
  if (!query) {
    userResults.value = []
    return
  }

  const sequence = userSearchSequence
  userSearchTimeout = setTimeout(async () => {
    userSearchTimeout = null
    try {
      const results = await adminAPI.usage.searchUsers(query)
      if (sequence === userSearchSequence) {
        userResults.value = results.sort((a, b) => Number(a.deleted) - Number(b.deleted))
      }
    } catch {
      if (sequence === userSearchSequence) {
        userResults.value = []
      }
    }
  }, 300)
}

const debounceApiKeySearch = (event?: Event) => {
  if (apiKeySearchTimeout) clearTimeout(apiKeySearchTimeout)
  const sequence = ++apiKeySearchSequence
  apiKeyResults.value = []
  showApiKeyDropdown.value = true
  if (props.manual && event) {
    editing.value.key = !!apiKeyKeyword.value.trim()
    if (!editing.value.key) return onClearApiKey()
    const id = explicitID(apiKeyKeyword.value)
    if (id) return selectApiKey({ id, name: `#${id}` })
  }
  apiKeySearchTimeout = setTimeout(async () => {
    try {
      const results = await adminAPI.usage.searchApiKeys(
        filters.value.user_id,
        apiKeyKeyword.value || ''
      )
      if (sequence === apiKeySearchSequence) apiKeyResults.value = results
    } catch {
      if (sequence === apiKeySearchSequence) apiKeyResults.value = []
    }
  }, 300)
}

const selectUser = async (u: SimpleUser) => {
  clearPendingUserSearch()
  editing.value.user = false
  userKeyword.value = u.email
  showUserDropdown.value = false
  filters.value.user_id = u.id
  clearApiKey()
  emitChange()
  if (props.manual) return
  const sequence = ++apiKeySearchSequence
  try {
    const results = await adminAPI.usage.searchApiKeys(u.id, '')
    if (sequence === apiKeySearchSequence) apiKeyResults.value = results
  } catch {
    if (sequence === apiKeySearchSequence) apiKeyResults.value = []
  }
}

const clearUser = () => {
  editing.value.user = false
  clearPendingUserSearch()
  userKeyword.value = ''
  userResults.value = []
  showUserDropdown.value = false
  filters.value.user_id = undefined
  clearApiKey()
  emitChange()
}

const selectApiKey = (k: Pick<SimpleApiKey, 'id' | 'name'>) => {
  editing.value.key = false
  apiKeyKeyword.value = k.name || String(k.id)
  showApiKeyDropdown.value = false
  filters.value.api_key_id = k.id
  emitChange()
}

const clearApiKey = () => {
  editing.value.key = false
  if (apiKeySearchTimeout) clearTimeout(apiKeySearchTimeout)
  apiKeySearchSequence++
  apiKeyKeyword.value = ''
  apiKeyResults.value = []
  showApiKeyDropdown.value = false
  filters.value.api_key_id = undefined
}

const onClearApiKey = () => {
  clearApiKey()
  emitChange()
}

const clearAccountSearch = () => {
  if (accountSearchTimeout) clearTimeout(accountSearchTimeout)
  accountSearchSequence++
}

const debounceAccountSearch = () => {
  clearAccountSearch()
  const sequence = accountSearchSequence
  accountResults.value = []
  showAccountDropdown.value = true
  if (props.manual) {
    editing.value.account = !!accountKeyword.value.trim()
    if (!editing.value.account) return clearAccount()
    const id = explicitID(accountKeyword.value)
    if (id) return selectAccount({ id, name: `#${id}` })
  }
  accountSearchTimeout = setTimeout(async () => {
    if (!accountKeyword.value) {
      accountResults.value = []
      return
    }
    try {
      const res = await adminAPI.accounts.list(1, 20, { search: accountKeyword.value })
      if (sequence === accountSearchSequence) accountResults.value = res.items.map((a) => ({ id: a.id, name: a.name }))
    } catch {
      if (sequence === accountSearchSequence) accountResults.value = []
    }
  }, 300)
}

const selectAccount = (a: SimpleAccount) => {
  editing.value.account = false
  accountKeyword.value = a.name
  showAccountDropdown.value = false
  filters.value.account_id = a.id
  emitChange()
}

const clearAccount = () => {
  editing.value.account = false
  clearAccountSearch()
  accountKeyword.value = ''
  accountResults.value = []
  showAccountDropdown.value = false
  filters.value.account_id = undefined
  emitChange()
}

const onApiKeyFocus = () => {
  showApiKeyDropdown.value = true
  // Trigger search if no results yet
  if (apiKeyResults.value.length === 0) {
    debounceApiKeySearch()
  }
}

const onDocumentClick = (e: MouseEvent) => {
  const target = e.target as Node | null
  if (!target) return

  const clickedInsideUser = userSearchRef.value?.contains(target) ?? false
  const clickedInsideApiKey = apiKeySearchRef.value?.contains(target) ?? false
  const clickedInsideAccount = accountSearchRef.value?.contains(target) ?? false

  if (!clickedInsideUser) showUserDropdown.value = false
  if (!clickedInsideApiKey) showApiKeyDropdown.value = false
  if (!clickedInsideAccount) showAccountDropdown.value = false
}

watch(
  () => props.startDate,
  (value) => {
    filters.value.start_date = value
  },
  { immediate: true }
)

watch(
  () => props.endDate,
  (value) => {
    filters.value.end_date = value
  },
  { immediate: true }
)

watch(
  () => filters.value.user_id,
  (userId) => {
    if (!userId) {
      clearPendingUserSearch()
      userKeyword.value = ''
      userResults.value = []
    }
  }
)

watch(
  () => filters.value.api_key_id,
  (apiKeyId) => {
    if (!apiKeyId) {
      apiKeyKeyword.value = ''
      apiKeyResults.value = []
    }
  }
)

watch(
  () => filters.value.account_id,
  (accountId) => {
    if (!accountId) {
      accountKeyword.value = ''
      accountResults.value = []
    }
  }
)

onMounted(async () => {
  document.addEventListener('click', onDocumentClick)
  try {
    const gs = await adminAPI.groups.list(1, 1000)
    groupOptions.value.push(...gs.items.map((g: any) => ({ value: g.id, label: g.name })))
  } catch {
    // Ignore filter option loading errors (page still usable)
  }
})

onUnmounted(() => {
  clearPendingUserSearch()
  clearAccountSearch()
  if (apiKeySearchTimeout) clearTimeout(apiKeySearchTimeout)
  apiKeySearchSequence++
  document.removeEventListener('click', onDocumentClick)
})

// 供外部(如用户排行下钻)在程序化设置 user_id 后回显选中的用户邮箱
const setUserKeyword = (email: string) => {
  clearPendingUserSearch()
  editing.value.user = false
  userKeyword.value = email
  userResults.value = []
  showUserDropdown.value = false
}

const getUserSearchRevision = () => userSearchSequence

defineExpose({ getUserSearchRevision, setUserKeyword })
</script>

<style scoped>
.usage-actions :deep(.btn) { @apply h-9 px-2.5 py-1.5; }
@media (max-width: 639px) {
  .usage-actions :deep(.btn) { @apply min-w-8 px-2; }
}
</style>
