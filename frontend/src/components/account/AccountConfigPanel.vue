<template>
  <section ref="root" class="min-w-0 space-y-2" data-testid="account-config-panel">
    <details class="disclosure rounded-lg border border-gray-200 dark:border-dark-600" @toggle="onToggle">
      <summary class="flex cursor-pointer list-none items-center gap-2 px-3 py-2.5 text-sm font-medium">
        <Icon name="cube" size="md" class="shrink-0 text-primary-600 dark:text-primary-400" />
        {{ zh ? '账号配置模板' : 'Account templates' }}
        <span class="ml-auto text-xs font-normal text-gray-500 dark:text-gray-400">{{ zh ? '仅本机' : 'Local only' }}</span>
        <Icon name="chevronDown" size="sm" class="disclosure-arrow" />
      </summary>
      <div v-if="open" class="space-y-3 px-3 pb-3 text-xs">
        <div class="flex items-center gap-2">
          <select v-model="selected" class="input min-w-0 flex-1" data-testid="template-select" :aria-label="zh ? '选择模板' : 'Select template'">
            <option :value="-1">{{ zh ? '从当前配置新建' : 'New from current settings' }}</option>
            <option v-for="(item, index) in templates" :key="index" :value="index">
              #{{ index + 1 }} · {{ templateKeys.filter(k => item[k] !== undefined).map(k => labels[k]).join(' / ') }}
            </option>
          </select>
          <button v-if="saved" type="button" class="btn btn-secondary btn-sm" :title="zh ? '删除模板' : 'Delete template'"
            :aria-label="zh ? '删除模板' : 'Delete template'" @click="remove">
            <Icon name="trash" size="sm" />
          </button>
        </div>
        <p class="text-gray-500 dark:text-gray-400">
          {{ saved ? (zh ? '当前草稿 → 模板值' : 'Current draft → Template') :
            (zh ? '仅保存勾选项，代理只存编号。' : 'Only checked fields are saved. Proxies are stored by ID.') }}
          <template v-if="check.scope === 'bulk'">
            {{ zh ? '批量未选项保留各账号原值。' : 'Unselected bulk fields keep per-account values.' }}
          </template>
        </p>
        <div class="divide-y divide-gray-100 dark:divide-dark-700">
          <label v-for="row in rows" :key="row.key" class="flex items-start gap-2 py-2">
            <input v-model="checked" type="checkbox" :value="row.key" :disabled="!!row.reason"
              class="mt-0.5 rounded border-gray-300 text-primary-600" :data-testid="`template-${row.key}`" />
            <span class="grid min-w-0 flex-1 gap-1 sm:grid-cols-[8rem_minmax(0,1fr)]">
              <span class="font-medium">{{ labels[row.key] }}</span>
              <span class="min-w-0 break-all">
                <span v-if="saved" class="text-gray-500 dark:text-gray-400">{{ display(row.key, current[row.key]) }} → </span>
                {{ display(row.key, row.value) }}
                <span v-if="row.reason" class="block text-gray-500 dark:text-gray-400">{{ row.reason }}</span>
              </span>
            </span>
          </label>
        </div>
        <p v-if="!rows.length">{{ zh ? '当前没有可保存的字段。' : 'No eligible fields selected.' }}</p>
        <p v-if="check.models && supported.includes('models') && !current.models" class="text-amber-700 dark:text-amber-300">
          {{ zh ? '当前规则包含自定义、重复或不完整的模型标识。模板仅保存内置模型和预设映射，已排除整组。' : 'Current rules include custom, duplicate or incomplete IDs. Only catalog models and presets can be saved. Model rules excluded.' }}
        </p>
        <div class="flex flex-wrap items-center justify-end gap-2">
          <span role="status" class="mr-auto">{{ notice }}</span>
          <button type="button" class="btn btn-primary btn-sm" data-testid="template-confirm"
            :disabled="!chosen.length || !storageKey" @click="confirm">
            {{ saved ? (zh ? '应用到草稿' : 'Apply to draft') : (zh ? '保存模板' : 'Save template') }} ({{ chosen.length }})
          </button>
        </div>
      </div>
    </details>
    <div v-if="conflicts.length" ref="preview" tabindex="-1" role="status" class="rounded-md bg-amber-50 px-3 py-2 text-xs leading-5 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
      <div class="font-medium">{{ zh ? '配置冲突与生效条件' : 'Conflicts and conditions' }} · {{ conflicts.length }}</div>
      <div v-for="issue in conflicts" :key="issue.field" class="mt-1 flex items-start justify-between gap-2">
        <span>{{ issue.text }}</span>
        <button type="button" class="shrink-0 underline underline-offset-2" :data-testid="`locate-${issue.field}`" @click="locate(issue.selector)">
          {{ zh ? '定位' : 'Locate' }}
        </button>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { currentDialogDraftUserId } from '@/composables/useDialogDraft'
import { accountConfigConflicts, type AccountConfigCheck } from './accountConfigConflicts'
import { pickTemplate, readTemplates, templateKeys, type AccountTemplate, type TemplateKey } from './accountConfigTemplate'

const props = defineProps<{
  check: AccountConfigCheck
  current: AccountTemplate
  supported: TemplateKey[]
  proxyIds: number[]
}>()
const emit = defineEmits<{ apply: [AccountTemplate] }>()
const { locale } = useI18n()
const zh = computed(() => (locale?.value || 'zh').startsWith('zh'))
const root = ref<HTMLElement>()
const preview = ref<HTMLElement>()
const open = ref(false)
const conflicts = computed(() => accountConfigConflicts(props.check, zh.value))
defineExpose({
  warning: computed(() => conflicts.value.length ? `${zh.value ? '配置提示' : 'Checks'} (${conflicts.value.length})` : ''),
  showPreview() {
    preview.value?.scrollIntoView?.({ block: 'center' })
    preview.value?.focus({ preventScroll: true })
  }
})
async function locate(selector: string) {
  const field = root.value?.closest('form')?.querySelector<HTMLElement>(selector)
  if (!field) return
  const opening: HTMLDetailsElement[] = []
  for (let el = field.parentElement; el; el = el.parentElement) {
    if (el instanceof HTMLDetailsElement && !el.open) {
      el.open = true
      opening.push(el)
    }
  }
  // Chrome keeps ::details-content hidden at the start of the disclosure transition.
  if (opening.length && globalThis.CSS?.supports?.('selector(details::details-content)')) {
    const deadline = performance.now() + 500
    while (opening.some(el => getComputedStyle(el, '::details-content').contentVisibility === 'hidden')) {
      if (performance.now() > deadline) return
      await new Promise(resolve => requestAnimationFrame(resolve))
      if (opening.some(el => !el.open || !el.isConnected)) return
    }
  }
  field.scrollIntoView?.({ block: 'center' })
  field.focus({ preventScroll: true })
}

const labels = computed(() => zh.value
  ? { models: '模型白名单与映射', proxy_id: '代理引用', concurrency: '并发', load_factor: '负载系数', priority: '优先级', flatten: '工具命名空间摊平', video: '视频读取桥接' }
  : { models: 'Model rules', proxy_id: 'Proxy ID', concurrency: 'Concurrency', load_factor: 'Load factor', priority: 'Priority', flatten: 'Flatten namespaces', video: 'Video read bridge' })
const templates = ref<AccountTemplate[]>([])
const selected = ref(-1)
const checked = ref<TemplateKey[]>([])
const saved = computed(() => templates.value[selected.value])
const notice = ref('')
const storageKey = computed(() => {
  const user = currentDialogDraftUserId()
  return user == null ? '' : `sub2api:account-templates:v1:${user}`
})
function display(key: TemplateKey, value: AccountTemplate[TemplateKey]) {
  if (value === undefined) return zh.value ? '未选或不可用' : 'Unselected or unavailable'
  if (Array.isArray(value)) return value.map(row => row.from === row.to ? row.from : `${row.from} → ${row.to}`).join(', ') || (zh.value ? '不限模型' : 'All models')
  if (value === null) return key === 'proxy_id' ? (zh.value ? '无代理' : 'No proxy') : (zh.value ? '跟随并发' : 'Use concurrency')
  if (value === true || value === 'enabled') return zh.value ? '开启' : 'On'
  if (value === false || value === 'disabled') return zh.value ? '关闭' : 'Off'
  if (value === 'inherit') return zh.value ? '继承' : 'Inherit'
  return key === 'proxy_id' ? `#${value}` : String(value)
}
const rows = computed(() => templateKeys.flatMap(key => {
  const value = (saved.value ?? props.current)[key]
  if (value === undefined) return []
  let reason = ''
  if (!props.supported.includes(key)) reason = zh.value ? '当前账号或模式不支持' : 'Unavailable for this account or mode'
  else if (key === 'models' && props.check.models && !props.current.models) reason = zh.value ? '当前模型规则无法安全比较' : 'Current model rules cannot be compared safely'
  else if (key === 'proxy_id' && typeof value === 'number' && !props.proxyIds.includes(value)) reason = zh.value ? '代理引用不可用' : 'Proxy unavailable'
  else if (saved.value && JSON.stringify(value) === JSON.stringify(props.current[key])) reason = zh.value ? '相同' : 'Unchanged'
  return [{ key, value, reason }]
}))
const chosen = computed(() => rows.value.filter(row => !row.reason && checked.value.includes(row.key)).map(row => row.key))
watch(selected, () => {
  checked.value = []
  notice.value = ''
}, { flush: 'sync' })
watch(storageKey, () => { if (open.value) load() })
function onToggle(event: Event) {
  open.value = (event.target as HTMLDetailsElement).open
  if (open.value) load()
}
function load() {
  templates.value = []
  selected.value = -1
  checked.value = []
  notice.value = ''
  try {
    if (!storageKey.value) throw new Error()
    templates.value = readTemplates(localStorage.getItem(storageKey.value))
  } catch {
    notice.value = zh.value ? '无法读取本机模板。' : 'Local templates unavailable.'
  }
}
function persist(list: AccountTemplate[], index: number) {
  try {
    if (!storageKey.value) return
    const latest = readTemplates(localStorage.getItem(storageKey.value))
    if (JSON.stringify(latest) !== JSON.stringify(templates.value)) {
      load()
      notice.value = zh.value ? '模板已变更，请重新选择。' : 'Templates changed. Select again.'
      return
    }
    localStorage.setItem(storageKey.value, JSON.stringify(list))
    templates.value = list
    selected.value = index
    notice.value = index < 0 ? (zh.value ? '已删除' : 'Deleted') : (zh.value ? '已保存' : 'Saved')
  } catch {
    notice.value = zh.value ? '无法写入本机模板。' : 'Could not save local templates.'
  }
}
function remove() {
  if (window.confirm(zh.value ? '删除此本机模板？' : 'Delete this local template?')) {
    persist(templates.value.filter((_, i) => i !== selected.value), -1)
  }
}
function confirm() {
  if (!chosen.value.length || !storageKey.value) return
  const patch = pickTemplate(saved.value ?? props.current, chosen.value)
  if (saved.value) {
    emit('apply', patch)
    checked.value = []
    notice.value = zh.value ? '已应用到草稿，账号尚未保存。' : 'Applied to the draft. Account not saved yet.'
  } else {
    persist([...templates.value, patch], templates.value.length)
  }
}
</script>
