<template>
  <section class="min-w-0 space-y-2 text-xs leading-5 text-gray-600 dark:text-gray-300" data-testid="identity-panel">
    <div class="flex flex-wrap items-center gap-2">
      <h3 class="text-sm font-medium text-gray-900 dark:text-gray-100">{{ zh ? '身份状态' : 'Identity status' }}</h3>
      <span class="ml-auto">{{ platform }} · {{ type }}</span>
    </div>
    <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
      <dt>{{ zh ? '档案配置' : 'Browser draft' }}</dt>
      <dd class="break-words">{{ browserSupported ? browser.mode : state('unsupported') }}
        <span v-if="browserSupported && !browserEnabled"> · {{ state('global_off') }}</span>
      </dd>
      <dt>TLS</dt>
      <dd>{{ tlsSupported ? onOff(tls) : state('unsupported') }}</dd>
      <template v-if="platform === 'openai'">
        <dt>Codex</dt>
        <dd>
          {{ codexSupported ? `${mode} · klno ${onOff(experimental)}` : state('unsupported') }}
          <span v-if="codexSupported && !strategyEnabled"> · {{ state('global_off') }}</span>
        </dd>
        <dt>Zstd</dt>
        <dd>{{ compressionDraft }}</dd>
      </template>
      <template v-if="platform === 'antigravity'">
        <dt>{{ zh ? '会话复用' : 'Session reuse' }}</dt>
        <dd>{{ type !== 'oauth' ? state('unsupported') : !sessionEnabled ? state('global_off') : onOff(reuse) }}</dd>
      </template>
    </dl>
    <p v-if="shadow">{{ zh ? '影子账号引用凭据账号，独立浏览器档案和自动 Zstd 不适用。' : 'Shadow accounts use the credential account. Separate browser profiles and automatic Zstd are unavailable.' }}</p>
    <details v-if="accountId" class="disclosure" data-testid="identity-health" @toggle="onToggle">
      <summary class="flex cursor-pointer list-none flex-wrap items-center gap-2 font-medium text-primary-700 dark:text-primary-300">
        {{ zh ? '服务端状态、版本与会话诊断' : 'Server status, versions and session diagnostics' }}
        <Icon name="chevronDown" size="sm" class="disclosure-arrow" />
      </summary>
      <div class="mt-2 space-y-2 border-l-2 border-gray-200 pl-3 dark:border-dark-600">
        <div class="flex items-center justify-between gap-2">
          <span>{{ loading ? (zh ? '正在读取…' : 'Loading…') : (zh ? '已保存配置 · 当前支持范围' : 'Saved configuration · Current support') }}</span>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="loading || restoring || busy"
            :title="zh ? '刷新状态' : 'Refresh status'" :aria-label="zh ? '刷新状态' : 'Refresh status'" @click="load">
            <Icon name="refresh" size="sm" :class="{ 'animate-spin': loading }" />
          </button>
        </div>
        <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
        <p v-if="success" role="status" class="text-emerald-700 dark:text-emerald-400">{{ success }}</p>
        <template v-if="health">
          <p class="break-words" :class="issueClass('browser')">{{ zh ? '浏览器档案' : 'Browser' }} · {{ state(health.browser.state) }} · {{ versionText(health.browser) }}</p>
          <p :class="issueClass('tls')">TLS · {{ state(health.tls.state) }} <span v-if="health.tls.profile_id > 0">#{{ health.tls.profile_id }}</span></p>
          <p v-if="platform === 'openai'">
            Codex · {{ health.codex.mode }} · klno {{ onOff(health.codex.experimental) }} · Zstd {{ state(health.codex.compression) }}
          </p>
          <dl v-if="codexSupported" class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1" data-testid="codex-transport-scope">
            <dt>HTTP /responses</dt><dd>Zstd · {{ state(health.codex.compression) }}</dd>
            <dt>WebSocket</dt><dd>{{ zh ? '握手策略独立，不使用请求体 Zstd' : 'Separate handshake policy, no request-body Zstd' }}</dd>
            <dt>Compact</dt><dd>{{ zh ? '独立压缩上下文，不使用请求体 Zstd' : 'Context compaction, no request-body Zstd' }}</dd>
          </dl>
          <ul v-if="warnings.length" class="space-y-1 text-amber-700 dark:text-amber-300">
            <li v-for="message in warnings" :key="message">{{ message }}</li>
          </ul>
          <details v-if="browserSupported || health.history?.length" data-testid="identity-history">
            <summary class="cursor-pointer font-medium">{{ zh ? '档案版本' : 'Profile versions' }} · {{ health.history?.length || 0 }}</summary>
            <p v-if="!health.history?.length">{{ zh ? '暂无历史版本' : 'No earlier versions' }}</p>
            <p v-else-if="dirty">{{ zh ? '档案有未保存的修改，请先保存或撤销。' : 'Save or revert browser changes before restoring.' }}</p>
            <div v-for="v in health.history" :key="v.generation" class="flex flex-wrap items-center gap-2 border-t border-gray-100 py-2 dark:border-dark-700">
              <div class="min-w-0 flex-1 basis-48 break-words">
                {{ versionText(v) }}
                <time class="block text-gray-500 dark:text-gray-400" :datetime="v.saved_at">{{ formatDate(v.saved_at) }}</time>
              </div>
              <button v-if="v.restorable && v.generation > 0 && v.generation < health.browser.generation && browserSupported && browserEnabled" type="button" class="btn btn-secondary btn-sm"
                :data-testid="`restore-${v.generation}`" :disabled="busy || restoring || loading || dirty" @click="restore(v)">
                {{ zh ? '恢复配置' : 'Restore settings' }}
              </button>
              <span v-else>{{ zh ? '不可恢复' : 'Unavailable' }}</span>
            </div>
          </details>
          <details v-if="platform === 'antigravity' && type === 'oauth'" data-testid="identity-session">
            <summary class="cursor-pointer font-medium">{{ zh ? '会话诊断' : 'Session diagnostics' }} · {{ onOff(health.session.enabled) }}</summary>
            <p>{{ zh ? '仅本实例运行期，按转发尝试计数。近 30 分钟再次观察到相同会话记为复用，未确认上游是否成功。' : 'Per-instance dispatch attempts. Reuse means the same session was seen within 30 minutes. It does not confirm upstream success.' }}</p>
            <dl class="grid grid-cols-2 gap-x-3 gap-y-1 tabular-nums sm:grid-cols-3">
              <div v-for="(label, key) in sessionLabels" :key="key" class="flex justify-between gap-2">
                <dt>{{ label }}</dt><dd>{{ health.session[key] }}</dd>
              </div>
            </dl>
          </details>
        </template>
      </div>
    </details>
    <p v-else>{{ zh ? '创建后可查看服务端档案和诊断。' : 'Server status and diagnostics are available after creation.' }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getAccountIdentityHealth, restoreBrowserIdentityVersion, type AccountIdentityHealth, type BrowserIdentityVersion } from '@/api/admin/accountIdentityHealth'
import { supportsBrowserIdentity, type BrowserIdentityOptions } from '@/utils/accountBrowserIdentity'
import { supportsAccountTLSFingerprint } from '@/utils/accountTLS'

const props = defineProps<{
  accountId?: number
  platform: string
  type: string
  shadow?: boolean
  browser: BrowserIdentityOptions
  browserEnabled: boolean
  tls: boolean
  strategyEnabled: boolean
  mode: string
  experimental: boolean
  zstdEnabled: boolean
  compression?: boolean
  sessionEnabled: boolean
  reuse: boolean
  dirty?: boolean
  busy?: boolean
  refreshKey?: number
}>()
const emit = defineEmits<{ restoring: [boolean]; restored: [AccountIdentityHealth['browser']] }>()
const { locale } = useI18n()
const zh = computed(() => (locale?.value || 'zh').startsWith('zh'))
const browserSupported = computed(() => !props.shadow && supportsBrowserIdentity(props.platform, props.type))
const tlsSupported = computed(() => supportsAccountTLSFingerprint(props.platform, props.type))
const codexSupported = computed(() => props.platform === 'openai' && ['oauth', 'setup-token'].includes(props.type))
const compressionDraft = computed(() => {
  if (!codexSupported.value || props.shadow) return state('unsupported')
  if (!props.zstdEnabled) return state('global_off')
  if (props.compression !== undefined) return props.compression ? state('explicit') : (zh.value ? '显式关闭' : 'Explicitly off')
  return props.strategyEnabled && props.mode === 'device' && props.experimental ? state('automatic') : state('disabled')
})
const sessionLabels = computed(() => zh.value
  ? { attempts: '请求尝试', reused: '命中已有', new_sessions: '新建', missing_session: '缺少会话', missing_key: '缺少密钥' }
  : { attempts: 'Attempts', reused: 'Reused', new_sessions: 'New', missing_session: 'Missing session', missing_key: 'Missing key' })
const states: Record<string, [string, string]> = {
  active: ['生效中', 'Active'], disabled: ['关闭', 'Off'], global_off: ['全局关闭', 'Globally off'],
  unsupported: ['不支持', 'Unsupported'], fallback: ['兼容回退', 'Fallback'], invalid: ['档案无效', 'Invalid profile'],
  pending: ['交接中', 'Pending'], missing: ['配置缺失', 'Missing profile'], wrong_owner: ['归属不匹配', 'Wrong owner'],
  unbound: ['未绑定，使用默认模板', 'Unbound, default profile'], unverified: ['未验证', 'Unverified'], explicit: ['显式开启', 'Explicitly on'], automatic: ['自动开启', 'Automatic']
}
function state(key: string) {
  return states[key]?.[zh.value ? 0 : 1] ?? (zh.value ? '未知' : 'Unknown')
}
function onOff(enabled: boolean) {
  return enabled ? (zh.value ? '开启' : 'On') : state('disabled')
}
function versionText(v: AccountIdentityHealth['browser'] | BrowserIdentityVersion) {
  return [`#${v.generation}`, v.mode, v.template && `${v.template} @${v.revision}`, v.language].filter(Boolean).join(' · ')
}
function formatDate(raw: string) {
  const date = new Date(raw)
  return isNaN(date.getTime()) ? '' : date.toLocaleString(zh.value ? 'zh-CN' : 'en-US')
}
const health = ref<AccountIdentityHealth>()
const loading = ref(false)
const restoring = ref(false)
const error = ref('')
const success = ref('')
function issueClass(key: 'browser' | 'tls') {
  const data = health.value
  return data?.issues?.includes(`${key}_${data[key].state}`) ? 'text-amber-700 dark:text-amber-300' : ''
}
const warnings = computed(() => (health.value?.issues || []).filter(issue =>
  issue !== `tls_${health.value?.tls.state}` && issue !== `browser_${health.value?.browser.state}`
).map(issue => {
  if (issue === 'codex_scope_limited') return zh.value ? 'full + klno 不含 device 专属选项。' : 'full + klno excludes device-only options.'
  if (issue.startsWith('tls_')) return `TLS · ${state(issue.slice(4))}`
  if (issue.startsWith('browser_')) return `${zh.value ? '浏览器' : 'Browser'} · ${state(issue.slice(8))}`
  return zh.value ? '存在未知配置问题' : 'Unknown configuration issue'
}))
let controller: AbortController | undefined
let revision = 0
let expanded = false
function clear() {
  ++revision
  controller?.abort()
  health.value = undefined
  loading.value = restoring.value = false
  error.value = success.value = ''
}
onBeforeUnmount(clear)
watch(() => [props.accountId, props.refreshKey], () => {
  clear()
  if (expanded) void load()
})
function onToggle(event: Event) {
  expanded = (event.target as HTMLDetailsElement).open
  if (expanded && !health.value && !loading.value) void load()
}
async function load() {
  const id = props.accountId
  if (!id || restoring.value || loading.value) return
  clear()
  const request = revision
  controller = new AbortController()
  loading.value = true
  try {
    const data = await getAccountIdentityHealth(id, controller.signal)
    if (request !== revision || props.accountId !== id) return
    if (data.account_id !== id) throw new Error()
    health.value = data
  } catch {
    if (request === revision) error.value = zh.value ? '读取失败，请刷新状态。' : 'Could not load status. Refresh to retry.'
  } finally {
    if (request === revision) loading.value = false
  }
}
async function restore(v: BrowserIdentityVersion) {
  const id = props.accountId
  const expected = health.value?.browser.generation
  if (!id || !expected || !v.restorable || v.generation <= 0 || v.generation >= expected ||
    props.dirty || props.busy || restoring.value || loading.value) return
  if (!window.confirm(zh.value
    ? `立即将档案 #${expected} 恢复为 #${v.generation} 的配置？仅恢复档案配置，凭据和会话不会恢复。`
    : `Restore profile #${expected} to the settings of #${v.generation} now? Credentials and sessions are excluded.`)) return
  const request = ++revision
  restoring.value = true
  emit('restoring', true)
  error.value = success.value = ''
  try {
    const data = await restoreBrowserIdentityVersion(id, v.generation, expected)
    if (request !== revision || props.accountId !== id) return
    if (data.account_id !== id) throw new Error()
    health.value = data
    emit('restored', data.browser)
    success.value = zh.value ? '档案配置已恢复。' : 'Profile settings restored.'
  } catch {
    if (request !== revision) return
    health.value = undefined
    error.value = zh.value ? '恢复未确认，档案可能已变更。请刷新状态后核对。' : 'Restore unconfirmed. Refresh to check the current generation.'
  } finally {
    if (request === revision) {
      restoring.value = false
      emit('restoring', false)
    }
  }
}
</script>
