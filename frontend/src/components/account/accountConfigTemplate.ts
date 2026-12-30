import { computed, nextTick, type Ref } from 'vue'
import { allModels, getModelsByPlatform, getPresetMappingsByPlatform } from '@/composables/useModelWhitelist'
import type { NumericInputValue } from '@/utils/numberInput'

type Mapping = { from: string; to: string }
type Bridge = 'inherit' | 'enabled' | 'disabled'
export interface TemplateValues {
  models: Mapping[]
  proxy_id: number | null
  concurrency: number
  load_factor: number | null
  priority: number
  flatten: boolean
  video: Bridge
}
export type TemplateKey = keyof TemplateValues
export type AccountTemplate = Partial<TemplateValues>
export const templateKeys = ['models', 'proxy_id', 'concurrency', 'load_factor', 'priority', 'flatten', 'video'] as const

function positive(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0
}

// Free-text aliases can contain private data. Only persist IDs from the application's public catalog.
const publicModels = new Set([
  ...allModels.map(model => model.value),
  ...['opencode_go', 'typesafe', 'ollama_cloud'].flatMap(getModelsByPlatform),
  ...['openai', 'anthropic', 'gemini', 'grok', 'antigravity', 'bedrock'].flatMap(platform =>
    getPresetMappingsByPlatform(platform).flatMap(row => [row.from, row.to]))
])

function modelId(value: unknown, source: boolean): value is string {
  if (typeof value !== 'string' || !value || value.length > 128) return false
  if (!value.includes('*')) return publicModels.has(value)
  if (!source || !value.endsWith('*')) return false
  const prefix = value.slice(0, -1)
  return Array.from(publicModels).some(model => model.startsWith(prefix))
}

// Reconstruct each pair even for localStorage input. A bad row must never become an empty allowlist.
function readModels(value: unknown): Mapping[] | undefined {
  if (!Array.isArray(value) || value.length > 1000) return
  const seen = new Set<string>()
  const result: Mapping[] = []
  for (const item of value) {
    if (!item || !modelId(item.from, true) || !modelId(item.to, false) || seen.has(item.from)) return
    seen.add(item.from)
    result.push({ from: item.from, to: item.to })
  }
  return result
}

export function pickTemplate(input: unknown, keys: readonly TemplateKey[] = templateKeys): AccountTemplate {
  if (!input || typeof input !== 'object') return {}
  const raw = input as Record<string, unknown>
  const result: AccountTemplate = {}
  for (const key of keys) {
    if (!Object.prototype.hasOwnProperty.call(raw, key)) continue
    const value = raw[key]
    switch (key) {
      case 'models': {
        const rows = readModels(value)
        if (rows) result.models = rows
        break
      }
      case 'proxy_id':
      case 'load_factor':
        if (value === null || positive(value)) result[key] = value
        break
      case 'concurrency':
      case 'priority':
        if (positive(value)) result[key] = value
        break
      case 'flatten':
        if (typeof value === 'boolean') result.flatten = value
        break
      case 'video':
        if (value === 'enabled' || value === 'disabled' || value === 'inherit') result.video = value
        break
    }
  }
  return result
}

export function readTemplates(raw: string | null): AccountTemplate[] {
  const list: unknown = JSON.parse(raw ?? '[]')
  if (!Array.isArray(list)) return []
  return list.map(item => pickTemplate(item)).filter(item => Object.keys(item).length > 0)
}

interface TemplateEditor {
  scope: 'create' | 'edit' | 'bulk'
  platform: () => string | undefined
  type: () => string | undefined
  shadow?: () => boolean
  modelDisabled: () => boolean
  mode: Ref<'whitelist' | 'mapping'>
  allowed: Ref<string[]>
  mappings: Ref<Mapping[]>
  antigravity?: Ref<Mapping[]>
  proxy_id: Ref<number | null>
  concurrency: Ref<NumericInputValue>
  load_factor: Ref<NumericInputValue>
  priority: Ref<NumericInputValue>
  flatten: Ref<boolean>
  video: Ref<Bridge>
  enabled?: Record<TemplateKey, Ref<boolean>>
}

export function useAccountTemplate(editor: TemplateEditor) {
  const combined = editor.scope === 'edit'
  let settingModels = false
  const rows = computed(() => {
    if (editor.platform() === 'antigravity' && editor.antigravity) return editor.antigravity.value
    const allowed = combined || editor.mode.value === 'whitelist' ? editor.allowed.value : []
    const mappings = combined || editor.mode.value === 'mapping' ? editor.mappings.value : []
    return [...allowed.map(from => ({ from, to: from })), ...mappings]
  })
  const supported = computed(() => {
    const platform = editor.platform()
    const type = editor.type()
    const keys: TemplateKey[] = ['concurrency', 'load_factor', 'priority']
    if (!editor.shadow?.()) keys.push('proxy_id')
    const hasModels = platform === 'antigravity' || type === 'apikey' || type === 'bedrock' ||
      (type === 'oauth' && (platform === 'openai' || platform === 'grok')) ||
      (combined && (type === 'service_account' || (platform === 'openai' && type === 'cpr'))) ||
      editor.scope === 'bulk'
    if (hasModels && !editor.modelDisabled()) keys.push('models')
    if (platform === 'openai' && type === 'oauth' && !editor.shadow?.()) keys.push('flatten', 'video')
    return keys
  })
  const values = computed(() => {
    const current: Record<string, unknown> = {}
    for (const key of supported.value) {
      if (editor.enabled && !editor.enabled[key].value) continue
      current[key] = key === 'models' ? rows.value : editor[key].value
    }
    return pickTemplate(current)
  })
  function apply(input: AccountTemplate) {
    const fields = pickTemplate(input, supported.value)
    if (fields.models) {
      if (editor.platform() === 'antigravity' && editor.antigravity) {
        editor.antigravity.value = fields.models
      } else {
        const mapped = fields.models.some(row => row.from !== row.to)
        settingModels = true
        editor.mode.value = mapped ? 'mapping' : 'whitelist'
        editor.allowed.value = fields.models.filter(row => row.from === row.to && (combined || !mapped)).map(row => row.from)
        editor.mappings.value = fields.models.filter(row => combined ? row.from !== row.to : mapped)
        void nextTick(() => { settingModels = false })
      }
    }
    if (fields.proxy_id !== undefined) editor.proxy_id.value = fields.proxy_id
    if (fields.concurrency !== undefined) editor.concurrency.value = fields.concurrency
    if (fields.load_factor !== undefined) editor.load_factor.value = fields.load_factor
    if (fields.priority !== undefined) editor.priority.value = fields.priority
    if (fields.flatten !== undefined) editor.flatten.value = fields.flatten
    if (fields.video !== undefined) editor.video.value = fields.video
    if (editor.enabled) {
      for (const key of templateKeys) if (fields[key] !== undefined) editor.enabled[key].value = true
    }
  }
  return { values, supported, rows, apply, applyingModels: () => settingModels }
}
