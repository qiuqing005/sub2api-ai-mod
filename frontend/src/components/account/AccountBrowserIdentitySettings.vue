<template>
  <section v-if="status?.enabled || error" class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600" data-testid="browser-identity-settings">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="text-sm font-medium">{{ zh ? '浏览器身份档案' : 'Browser identity' }}</h3>
    </div>
    <div class="grid gap-3 sm:grid-cols-2">
      <label data-testid="browser-account-mode" class="min-w-0 text-xs text-gray-600 dark:text-gray-300">{{ zh ? '账号模式' : 'Account mode' }}
        <select class="input mt-1" :value="modelValue.mode" :disabled="busy || locked || !status?.enabled" @change="update('mode', $event)">
          <option value="off">{{ zh ? '关闭' : 'Off' }}</option>
          <option value="auto">{{ zh ? '自动绑定' : 'Automatic' }}</option>
          <option value="custom">{{ zh ? '指定模板' : 'Custom template' }}</option>
        </select>
      </label>
      <slot name="tls" :inline="true" />
      <label v-if="modelValue.mode !== 'off'" class="min-w-0 text-xs text-gray-600 dark:text-gray-300">{{ zh ? '语言' : 'Language' }}
        <select class="input mt-1" :disabled="busy || locked || !status?.enabled" :value="modelValue.language" @change="update('language', $event)">
          <option v-for="lang in ['en-US', 'en-GB', 'zh-CN', 'ja-JP']" :key="lang" :value="lang">{{ lang }}</option>
        </select>
      </label>
      <label v-if="modelValue.mode === 'custom'" class="min-w-0 text-xs text-gray-600 dark:text-gray-300">{{ zh ? '浏览器模板' : 'Browser template' }}
        <select class="input mt-1" :disabled="busy || locked || !status?.enabled" :value="modelValue.template" @change="update('template', $event)">
          <option v-if="!templates.some(t => t.id === modelValue.template)" :value="modelValue.template">{{ modelValue.template }} ({{ zh ? '兼容回退' : 'fallback' }})</option>
          <option v-for="template in templates" :key="template.id" :value="template.id">{{ template.id }} @{{ template.revision }}</option>
        </select>
      </label>
    </div>
    <p v-if="accountId && dirty && modelValue.mode !== 'off'" class="text-xs text-gray-600 dark:text-gray-300" role="status">
      {{ zh ? '保存后将自动更新身份。' : 'Saving these changes will update the identity.' }}
    </p>
    <div v-else-if="canReset" class="flex flex-wrap items-center gap-x-3 gap-y-2 text-xs text-gray-600 dark:text-gray-300">
      <span v-if="extra?.browser_id_template" class="break-all">{{ extra.browser_id_template }}<template v-if="extra.browser_id_revision"> @{{ extra.browser_id_revision }}</template></span>
      <span>{{ zh ? '代数' : 'Generation' }} {{ extra?.browser_id_gen }}</span>
      <button type="button" class="btn btn-secondary btn-sm" :disabled="busy || locked" :aria-busy="busy" @click="reset">
        {{ busy ? (zh ? '正在生成…' : 'Resetting…') : (zh ? '重新生成身份' : 'Reset identity') }}
      </button>
    </div>
    <div v-if="status" class="flex flex-wrap gap-x-4 gap-y-1 text-xs text-gray-500 dark:text-gray-400">
      <span>{{ zh ? '实例总计' : 'Instance totals' }}</span>
      <span>{{ zh ? '连接' : 'Clients' }} {{ status.stats.active }}</span>
      <span>{{ zh ? '排空' : 'Draining' }} {{ status.stats.draining }}</span>
      <span>{{ zh ? '在途操作' : 'Operations' }} {{ status.stats.leases }}</span>
      <span>Cookie {{ status.stats.jars }}</span>
    </div>
    <p v-if="success" role="status" class="text-xs text-emerald-700 dark:text-emerald-400">{{ success }}</p>
    <div v-if="error" role="alert" class="flex flex-wrap items-center gap-2 text-xs text-red-600 dark:text-red-400">
      <span class="min-w-0 break-words">{{ error }}</span>
      <button v-if="failedLoad" type="button" class="underline" :disabled="busy" @click="loadStatus">
        {{ zh ? '重新加载' : 'Reload' }}
      </button>
    </div>
  </section>
  <slot v-else name="tls" :inline="false" />
</template>
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getBrowserIdentityStatus, resetBrowserIdentity, type BrowserIdentityStatus } from '@/api/admin/browserIdentity'
import { readBrowserIdentity, type BrowserIdentityOptions } from '@/utils/accountBrowserIdentity'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ modelValue: BrowserIdentityOptions; accountId?: number; extra?: Record<string, unknown> | null; locked?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [BrowserIdentityOptions]; reset: [Record<string, unknown>]; resetting: [boolean] }>()
const { locale } = useI18n()
const zh = computed(() => (locale?.value || 'zh').startsWith('zh'))
const status = ref<BrowserIdentityStatus>()
const templates = computed(() => status.value?.templates.filter(t => t.status === 'verified') ?? [])
const busy = ref(false)
const error = ref('')
const success = ref('')
const failedLoad = ref(false)
const dirty = computed(() => {
  const saved = readBrowserIdentity(props.extra)
  const draft = props.modelValue
  return saved.mode !== draft.mode || saved.language !== draft.language ||
    (draft.mode === 'custom' && saved.template !== draft.template)
})
// The server retains the generation when switched off. Reset acts on the saved account only.
const canReset = computed(() => !!props.accountId && status.value?.enabled && !dirty.value &&
  props.modelValue.mode !== 'off' && Number(props.extra?.browser_id_gen) > 0)

function update(key: keyof BrowserIdentityOptions, event: Event) {
  if (!failedLoad.value) error.value = ''
  success.value = ''
  emit('update:modelValue', { ...props.modelValue, [key]: (event.target as HTMLSelectElement).value })
}

function message(err: unknown, fallback: string) {
  const disabled = zh.value ? '浏览器身份档案已关闭。' : 'Browser identity is disabled.'
  const text = extractApiErrorMessage(err, fallback, {
    BROWSER_ID_DISABLED: zh.value ? '账号身份未启用，请先保存账号模式。' : 'Save an enabled account mode first.',
    BROWSER_IDENTITY_DISABLED: disabled,
    BROWSER_ID_GLOBAL_DISABLED: disabled,
    BROWSER_ID_LANGUAGE_INVALID: zh.value ? '不支持所选语言。' : 'Unsupported browser language.',
    BROWSER_ID_TEMPLATE_INVALID: zh.value ? '请选择可用的浏览器模板。' : 'Select a verified browser template.',
    ERR_NETWORK: zh.value ? '网络连接失败，请检查连接。' : 'Network error. Check your connection.'
  })
  return typeof text === 'string' && text.trim() && text !== '[object Object]' ? text : fallback
}

async function loadStatus() {
  busy.value = true
  error.value = ''
  try {
    status.value = await getBrowserIdentityStatus()
    failedLoad.value = false
  } catch (err) {
    failedLoad.value = true
    const prefix = zh.value ? '身份状态加载失败' : 'Could not load identity status'
    const detail = message(err, '')
    error.value = detail ? `${prefix} (${detail})` : prefix
  } finally {
    busy.value = false
  }
}

async function reset() {
  const id = props.accountId
  if (!id || props.locked || busy.value || !canReset.value) return
  busy.value = true
  emit('resetting', true)
  error.value = success.value = ''
  failedLoad.value = false
  try {
    const account = await resetBrowserIdentity(id)
    if (id !== props.accountId) return
    emit('reset', account.extra)
    success.value = zh.value ? '身份已重新生成。' : 'Identity reset.'
    await loadStatus()
  } catch (err) {
    if (id !== props.accountId) return
    error.value = message(err, zh.value ? '重新生成身份失败，请稍后重试。' : 'Unable to reset identity. Try again later.')
  } finally {
    busy.value = false
    emit('resetting', false)
  }
}
onMounted(loadStatus)
</script>
