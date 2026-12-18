<template>
  <div class="py-3 text-sm text-gray-800 dark:text-gray-100" data-testid="gateway-rules">
    <div class="flex items-center justify-between gap-3">
      <button type="button" class="flex items-center gap-2 text-left" data-testid="rules-expand" :aria-expanded="expanded"
        aria-controls="gateway-rules-list" @click="togglePanel">
        <Icon name="chevronRight" size="sm" class="transition-transform" :class="{ 'rotate-90': expanded }" />
        <span>
          <span class="block font-medium">{{ tr('请求参数规则', 'Request parameter rules') }}</span>
          <span class="text-xs text-gray-500 dark:text-gray-400">{{ model.rules.filter(r => r.enabled).length }} / {{ model.rules.length }} {{ tr('已启用', 'enabled') }}</span>
        </span>
      </button>
      <Toggle v-model="model.rules_enabled" data-testid="rules-switch" :aria-label="tr('启用请求参数规则', 'Enable request rules')" />
    </div>
    <ExpandablePanel id="gateway-rules-list" :open="expanded">
      <div class="flex flex-wrap items-center gap-2 pt-4">
        <button type="button" class="btn btn-primary btn-sm" :disabled="model.rules.length >= 64" data-testid="new-gateway-rule" @click="edit()">
          <Icon name="plus" size="sm" />{{ tr('新增规则', 'Add rule') }}
        </button>
        <button type="button" class="btn btn-secondary btn-sm" data-testid="preview-gateway-rules" @click="openPreview">
          <Icon name="eye" size="sm" />{{ tr('预览改写', 'Preview changes') }}
        </button>
        <span class="ml-auto text-xs text-gray-500">{{ tr('按优先级降序 · 本实例命中次数', 'Highest priority first · Instance hits') }}</span>
        <button type="button" class="btn btn-ghost btn-sm" :title="tr('刷新统计', 'Refresh counters')" @click="loadHits">
          <Icon name="refresh" size="sm" />
        </button>
      </div>
      <p v-if="!rules.length" class="py-4 text-center text-xs text-gray-500">{{ tr('暂无参数规则', 'No rules configured') }}</p>
      <div v-for="rule in rules" :key="rule.id" class="mt-2 flex flex-wrap items-center gap-2 border-t border-gray-100 pt-2 dark:border-dark-700">
        <div class="min-w-0 flex-1 basis-44">
          <div class="flex min-w-0 items-center gap-2">
            <span class="font-mono text-xs text-primary-600 dark:text-primary-400">{{ rule.priority }}</span>
            <span class="truncate font-medium" :title="rule.name">{{ rule.name }}</span>
          </div>
          <p class="mt-1 break-all text-xs text-gray-500 dark:text-gray-400">{{ rule.model }} · {{ protocolLabel(rule.protocol) }} · {{ actions[rule.action] }} {{ rule.path }}</p>
        </div>
        <div class="ml-auto flex items-center gap-2">
          <span class="mr-1 font-mono text-xs tabular-nums">{{ hits ? (hits[rule.id] ?? 0) : '—' }}</span>
          <Toggle v-model="rule.enabled" :aria-label="rule.name" />
          <button type="button" class="btn btn-ghost btn-sm" :title="tr('编辑', 'Edit')" @click="edit(rule)"><Icon name="edit" size="sm" /></button>
          <button type="button" class="btn btn-ghost btn-sm" :title="tr('删除', 'Delete')" @click="remove = rule"><Icon name="trash" size="sm" /></button>
        </div>
      </div>
    </ExpandablePanel>

    <BaseDialog :show="!!draft" width="wide" :title="tr('参数规则', 'Parameter rule')" @close="draft = null">
      <div v-if="draft" class="space-y-4 text-sm text-gray-700 dark:text-gray-200" @keydown.enter.prevent>
        <div v-if="!existing" class="flex flex-wrap gap-2">
          <button v-for="preset in presets" :key="preset.name" type="button" class="btn btn-secondary btn-sm"
            @click="draft = { ...freshRule(), ...preset }">{{ preset.name }}</button>
        </div>
        <div class="grid gap-3 sm:grid-cols-[1fr_8rem]">
          <label>{{ tr('规则名称', 'Name') }}<input v-model.trim="draft.name" class="input mt-1" maxlength="50" data-testid="rule-name" /></label>
          <label>{{ tr('优先级', 'Priority') }}<input v-model.number="draft.priority" type="number" min="0" max="9999" class="input mt-1" /></label>
        </div>
        <fieldset class="grid min-w-0 gap-3 sm:grid-cols-2">
          <legend class="mb-2 text-xs text-primary-600 dark:text-primary-400">{{ tr('匹配条件 · 同时满足', 'Match all conditions') }}</legend>
          <label>{{ tr('请求模型', 'Request model') }}<input v-model.trim="draft.model" class="input mt-1" placeholder="gpt-*" maxlength="160" /></label>
          <label>{{ tr('请求协议', 'Protocol') }}<select v-model="draft.protocol" class="input mt-1">
            <option v-for="p in protocols" :key="p" :value="p">{{ protocolLabel(p) }}</option>
          </select></label>
          <label>{{ tr('账号平台', 'Platform') }}<select v-model="draft.platform" class="input mt-1">
            <option value="">{{ tr('不限', 'Any') }}</option>
            <option v-for="p in platforms" :key="p" :value="p">{{ platformDisplayName(p) }}</option>
          </select></label>
          <label>{{ tr('渠道 ID（0 不限）', 'Channel ID (0 for any)') }}<input v-model.number="draft.channel_id" type="number" min="0" class="input mt-1" /></label>
          <label>{{ tr('请求头', 'Header') }}<select v-model="draft.header" class="input mt-1" @change="draft.header_value = ''">
            <option value="">{{ tr('不限', 'Any') }}</option><option v-for="h in headerNames" :key="h">{{ h }}</option>
          </select></label>
          <label>{{ tr('请求头值', 'Header value') }}<input v-model="draft.header_value" :disabled="!draft.header" class="input mt-1" maxlength="256" :placeholder="tr('留空匹配存在', 'Empty matches presence')" /></label>
          <label>{{ tr('JSON 字段', 'JSON field') }}<input v-model.trim="draft.when_path" class="input mt-1" placeholder="stream" maxlength="128" /></label>
          <label>{{ tr('等于（JSON）', 'Equals (JSON)') }}<input v-model.trim="draft.when_value" class="input mt-1" :disabled="!draft.when_path" :placeholder="tr('留空匹配存在', 'Empty matches presence')" /></label>
        </fieldset>
        <fieldset class="grid min-w-0 gap-3 sm:grid-cols-2">
          <legend class="mb-2 text-xs text-primary-600 dark:text-primary-400">{{ tr('参数改写', 'Parameter change') }}</legend>
          <label>{{ tr('操作', 'Action') }}<select v-model="draft.action" class="input mt-1">
            <option v-for="(label, key) in actions" :key="key" :value="key">{{ label }}</option>
          </select></label>
          <label>{{ tr('目标字段', 'Target field') }}<input v-model.trim="draft.path" class="input mt-1" data-testid="rule-path" list="gateway-fields" placeholder="reasoning.effort" />
            <datalist id="gateway-fields"><option v-for="field in fields" :key="field" :value="field" /></datalist>
          </label>
          <label v-if="draft.action === 'replace'">{{ tr('原值（JSON）', 'Original (JSON)') }}<input v-model.trim="draft.from" class="input mt-1" placeholder="false" /></label>
          <label v-if="draft.action !== 'delete'">{{ tr('新值（JSON）', 'New value (JSON)') }}<input v-model.trim="draft.value" class="input mt-1" placeholder="&quot;high&quot;" data-testid="rule-value" /></label>
        </fieldset>
        <p v-if="error" role="alert" class="text-red-600">{{ error }}</p>
      </div>
      <template #footer>
        <button type="button" class="btn btn-secondary" @click="draft = null">{{ tr('取消', 'Cancel') }}</button>
        <button type="button" class="btn btn-primary" :disabled="busy" data-testid="apply-rule" @click="apply">{{ tr('加入设置草稿', 'Apply to draft') }}</button>
      </template>
    </BaseDialog>
    <BaseDialog :show="previewing" :title="tr('参数预览 · 不发送上游', 'Rule preview · No upstream call')" width="wide" @close="previewing = false">
      <div class="space-y-3 text-sm text-gray-700 dark:text-gray-200">
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
          <label>{{ tr('请求协议', 'Protocol') }}<select v-model="sample.protocol" class="input mt-1">
            <option v-for="p in protocols.slice(1)" :key="p" :value="p">{{ protocolLabel(p) }}</option>
          </select></label>
          <label>{{ tr('账号平台', 'Platform') }}<select v-model="sample.platform" class="input mt-1">
            <option v-for="p in platforms" :key="p" :value="p">{{ platformDisplayName(p) }}</option>
          </select></label>
          <label>{{ tr('渠道 ID', 'Channel ID') }}<input v-model.number="sample.channel_id" type="number" min="0" class="input mt-1" /></label>
        </div>
        <label class="block">{{ tr('样例请求头（JSON）', 'Sample headers (JSON)') }}<input v-model="sample.headers" class="input mt-1 font-mono text-xs" /></label>
        <div class="grid gap-3 sm:grid-cols-2">
          <label class="min-w-0">{{ tr('原始样例（JSON）', 'Original (JSON)') }}<textarea v-model="sample.body" data-testid="preview-body" class="input mt-1 h-60 w-full resize-y font-mono text-xs" spellcheck="false" /></label>
          <label class="min-w-0">{{ tr('模拟开启后的结果', 'With rules enabled') }}<textarea readonly data-testid="preview-output" class="input mt-1 h-60 w-full resize-y font-mono text-xs" :value="preview ? JSON.stringify(preview.body, null, 2) : ''" /></label>
        </div>
        <p v-if="error" role="alert" class="text-red-600">{{ error }}</p>
        <p v-if="preview" role="status" class="break-words text-xs text-primary-700 dark:text-primary-300">
          {{ tr('命中', 'Applied') }}: {{ preview.hits.map(id => model.rules.find(r => r.id === id)?.name).join(' · ') || tr('无', 'None') }}
        </p>
      </div>
      <template #footer>
        <button type="button" class="btn btn-secondary" @click="previewing = false">{{ tr('关闭', 'Close') }}</button>
        <button type="button" class="btn btn-primary" :disabled="busy" data-testid="run-preview" @click="simulate">{{ tr('运行预览', 'Run preview') }}</button>
      </template>
    </BaseDialog>
    <ConfirmDialog :show="!!remove" :title="tr('删除规则', 'Delete rule')" :message="remove?.name ?? ''" danger @confirm="removeRule" @cancel="remove = null" />
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import { listPlatformIds, platformDisplayName } from '@/constants/platformCatalog'
import { previewRules, ruleHits, type GatewayEnhancements, type GatewayRule, type Preview, type RuleProtocol } from '@/api/admin/gatewayEnhancements'

const model = defineModel<GatewayEnhancements>({ required: true })
const { locale } = useI18n()
const tr = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const expanded = ref(false)
const busy = ref(false)
const error = ref('')
const hits = ref<Record<string, number>>()
const draft = ref<GatewayRule | null>(null)
const remove = ref<GatewayRule | null>(null)
const previewing = ref(false)
const preview = ref<Preview>()
const sample = reactive({ protocol: 'responses' as RuleProtocol, platform: 'openai', channel_id: 0, headers: '{}', body: '{}' })
const existing = computed(() => model.value.rules.some(r => r.id === draft.value?.id))
const rules = computed(() => [...model.value.rules].sort((a,b) => b.priority - a.priority))
const platforms = computed(() => [...new Set([...listPlatformIds(), 'openai', 'anthropic', 'gemini', 'antigravity', 'grok'])])
const protocols: RuleProtocol[] = ['', 'responses', 'messages', 'chat', 'gemini']
const protocolLabel = (p: RuleProtocol) => ({'': tr('不限', 'Any'), responses: 'Responses', messages: 'Messages', chat: 'Chat Completions', gemini: 'Gemini'}[p])
const actions = computed(() => ({ default: tr('缺失时补充', 'Default'), set: tr('覆盖', 'Set'), replace: tr('精确替换', 'Replace'), delete: tr('删除', 'Delete') }))
const fields = ['reasoning.effort','reasoning_effort','output_config.effort','max_tokens','max_output_tokens','max_completion_tokens','temperature','top_p','top_k','reasoning.summary','text.verbosity','frequency_penalty','presence_penalty','seed','parallel_tool_calls','external_web_access','tools.*.external_web_access','tools.*.strict','tools.*.function.strict','tools.*.defer_loading','tools.*.search_context_size','generationConfig.temperature','generationConfig.topP','generationConfig.topK','generationConfig.maxOutputTokens','generationConfig.thinkingConfig.thinkingLevel']
const headerNames = ['User-Agent','Content-Type','Anthropic-Version','Anthropic-Beta','OpenAI-Beta','Originator','X-Client-Name','X-Client-Version','X-Stainless-Lang','X-Stainless-OS','X-Stainless-Package-Version','X-App-Name','X-Source']
const presets = computed(() => [
  { name: tr('Grok 兼容搜索工具', 'Grok search compatibility'), model:'grok-*', platform:'grok', path:'tools.*.external_web_access', action:'delete' as const, value:'' },
  { name: tr('Claude 默认输出上限', 'Claude token limit'), model:'claude-*', protocol:'messages' as const, path:'max_tokens', value:'8192' },
  { name: tr('GPT 默认思考等级', 'GPT reasoning effort'), model:'gpt-*', protocol:'responses' as const }
])
function freshRule(): GatewayRule {
  return {
    id: Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-'), name: '', enabled: true, priority: 100,
    model: '*', protocol: '', platform: '', channel_id: 0, header: '', header_value: '', when_path: '', when_value: '',
    path: 'reasoning.effort', action: 'default', from: '', value: '"high"'
  }
}
function edit(rule?: GatewayRule) {
  error.value = ''
  draft.value = rule ? { ...rule } : freshRule()
}
async function loadHits() {
  try { hits.value = await ruleHits() } catch { hits.value = undefined }
}
function togglePanel() {
  expanded.value = !expanded.value
  if (expanded.value) void loadHits()
}
function removeRule() {
  model.value.rules = model.value.rules.filter(rule => rule.id !== remove.value?.id)
  remove.value = null
}
function errorText(e: unknown) {
  return (e as {message?: string})?.message || tr('校验失败，请检查参数', 'Check the parameter values')
}
async function apply() {
  if (!draft.value || busy.value) return
  const current = draft.value
  const rule = { ...current }
  if (rule.action !== 'replace') rule.from = ''
  if (rule.action === 'delete') rule.value = ''
  if (!rule.when_path) rule.when_value = ''
  if (!rule.name || !rule.model || !rule.path) {
    error.value = tr('请填写规则名称、模型和目标字段', 'Name, model and target are required')
    return
  }
  if (!Number.isSafeInteger(rule.priority) || rule.priority < 0 || rule.priority > 9999 ||
      !Number.isSafeInteger(rule.channel_id) || rule.channel_id < 0) {
    error.value = tr('优先级须为 0 至 9999 的整数，渠道 ID 须为非负整数', 'Enter priority 0–9999 and a nonnegative channel ID')
    return
  }
  const next = existing.value ? model.value.rules.map(r => r.id === rule.id ? rule : r) : [...model.value.rules, rule]
  busy.value = true
  error.value = ''
  try {
    await previewRules({ ...model.value, rules:next, rules_enabled:false }, {model:'', platform:'', protocol:'', channel_id:0, headers:{}, body:{}})
    if (draft.value !== current) return
    model.value.rules = next
    draft.value = null
  } catch (e) { error.value = errorText(e) } finally { busy.value = false }
}
function openPreview() {
  const first = rules.value.find(r => r.enabled)
  const modelName = first?.model.replace(/\*$/, 'example') || 'gpt-example'
  sample.protocol = first?.protocol || 'responses'
  sample.platform = first?.platform || (sample.protocol === 'messages' ? 'anthropic' : sample.protocol === 'gemini' ? 'gemini' : 'openai')
  sample.channel_id = first?.channel_id || 0
  sample.headers = JSON.stringify(first?.header ? { [first.header]: first.header_value || 'sample' } : {})
  sample.body = JSON.stringify({model:modelName, stream:true, tools:[{ type:'web_search', external_web_access:true }]}, null, 2)
  error.value = ''
  preview.value = undefined
  previewing.value = true
}
let sampleRevision = 0
watch(sample, () => { sampleRevision++; preview.value = undefined; error.value = '' }, {flush: 'sync'})
async function simulate() {
  error.value = ''
  busy.value = true
  const revision = sampleRevision
  try {
    const body = JSON.parse(sample.body, (_, value) => {
      if (typeof value === 'number' && (!Number.isFinite(value) || (Number.isInteger(value) && !Number.isSafeInteger(value)))) {
        throw new Error(tr('样例数字超出浏览器精确表示范围', 'Sample contains an unsafe number'))
      }
      return value
    })
    if (!body || typeof body !== 'object' || Array.isArray(body) || (body.model !== undefined && typeof body.model !== 'string')) {
      throw new Error(tr('样例应为 JSON 对象，模型名应为字符串', 'Expected an object and a string model name'))
    }
    const headers = JSON.parse(sample.headers)
    if (!headers || typeof headers !== 'object' || Array.isArray(headers) ||
      Object.keys(headers).some(k => typeof headers[k] !== 'string' || !headerNames.some(h => h.toLowerCase() === k.toLowerCase()))) {
      throw new Error(tr('仅支持规则中的非敏感请求头', 'Only non-sensitive rule headers are accepted'))
    }
    const result = await previewRules({ ...model.value, rules_enabled:true }, { ...sample, model:body.model ?? '', headers, body })
    if (sampleRevision === revision) preview.value = result
  } catch (e) { error.value = errorText(e) } finally { busy.value = false }
}
</script>
