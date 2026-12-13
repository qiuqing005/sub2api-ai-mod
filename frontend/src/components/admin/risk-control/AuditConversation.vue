<template>
  <section data-test="audit-conversation" class="space-y-3" :aria-label="t('admin.riskControl.conversation')">
    <template v-if="result.status === 'ready'">
      <div class="flex flex-wrap items-center gap-2 text-xs text-gray-500 dark:text-gray-400">
        <span class="inline-flex items-center gap-1">
          <Icon name="chat" size="xs" />
          {{ sourceLabel }}
        </span>
        <span class="max-w-full break-all font-mono">{{ t('admin.riskControl.conversationProtocol', { protocol: result.conversation.protocol }) }}</span>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <input v-model="query" type="search" maxlength="200" class="input min-w-0 flex-1" data-test="audit-search"
          :aria-label="t('admin.riskControl.parser.search')" :placeholder="t('admin.riskControl.parser.search')" @keydown.enter.prevent="jump($event.shiftKey ? -1 : 1)" />
        <span class="text-xs tabular-nums" aria-live="polite" data-test="audit-match-count">{{ busy ? t('common.loading') : `${total ? ordinal + 1 : 0} / ${total}` }}</span>
        <button type="button" class="btn btn-secondary p-2" :disabled="!total || busy" :title="t('admin.riskControl.parser.previous')" :aria-label="t('admin.riskControl.parser.previous')" data-test="audit-previous" @click="jump(-1)"><Icon name="chevronUp" size="sm" /></button>
        <button type="button" class="btn btn-secondary p-2" :disabled="!total || busy" :title="t('admin.riskControl.parser.next')" :aria-label="t('admin.riskControl.parser.next')" data-test="audit-next" @click="jump(1)"><Icon name="chevronDown" size="sm" /></button>
      </div>
      <div class="flex flex-wrap items-center gap-x-4 gap-y-2 text-xs">
        <label v-for="category in auditCategories" :key="category" class="flex items-center gap-1.5">
          <input v-model="visibleCategories" type="checkbox" :value="category" :data-test="'audit-category-' + category" />
          {{ t('admin.riskControl.parser.categories.' + category) }}
        </label>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button v-for="keyword in keywords" :key="keyword" type="button" class="text-sm text-primary-600 hover:underline" data-test="audit-shortcut" @click="query = keyword">{{ keyword }}</button>
        <details class="disclosure w-full text-xs">
          <summary class="w-fit cursor-pointer text-gray-500">{{ t('admin.riskControl.parser.editKeywords') }}</summary>
          <div>
            <textarea v-model="keywordDraft" class="input mt-2 min-h-20" data-test="audit-keywords" :aria-label="t('admin.riskControl.parser.editKeywords')" />
            <button type="button" class="btn btn-secondary mt-2" data-test="audit-keywords-save" @click="saveKeywords">{{ t('common.save') }}</button>
          </div>
        </details>
      </div>

      <div v-if="result.conversation.messages.length" ref="messageScroll" class="max-h-[420px] overflow-y-auto pr-1">
        <div :style="largeList ? { height: listVirtualizer.getTotalSize() + 'px', position: 'relative' } : {}" :class="largeList ? '' : 'space-y-3'">
        <article
          v-for="{ message, index, row } in renderedMessages"
          :key="index + '-' + message.role + '-' + (message.callId || message.name || '')"
          :ref="measureRow" :data-index="row?.index" :data-message-index="index"
          :style="row ? { position: 'absolute', top: 0, left: 0, width: '100%', transform: `translateY(${row.start}px)` } : {}"
          class="rounded-lg border border-gray-100 bg-gray-50 p-3 dark:border-dark-700 dark:bg-dark-900/30"
        >
          <div class="flex min-w-0 flex-wrap items-center gap-2">
            <span class="text-xs tabular-nums text-gray-400">#{{ index + 1 }}</span>
            <span class="inline-flex items-center gap-1 text-sm font-semibold" :class="roleClass(message.role)">
              <Icon :name="roleIcon(message.role)" size="xs" />
              {{ roleLabel(message.role) }}
            </span>
            <span
              v-if="message.type"
              class="inline-flex max-w-full items-center break-all rounded-md bg-white px-2 py-0.5 font-mono text-xs text-gray-600 dark:bg-dark-800 dark:text-gray-300"
            >
              {{ typeLabel(message.type) }}
            </span>
            <span
              v-if="message.name"
              class="max-w-full truncate font-mono text-xs text-gray-500 dark:text-gray-400"
              :title="message.name"
            >
              {{ t('admin.riskControl.conversationToolName', { name: message.name }) }}
            </span>
            <span
              v-if="message.callId"
              class="max-w-full truncate font-mono text-xs text-gray-500 dark:text-gray-400"
              :title="message.callId"
            >
              {{ t('admin.riskControl.conversationCallId', { id: message.callId }) }}
            </span>
          </div>
          <p v-if="active?.message === index && active.field === 'metadata'" class="mt-2 break-all font-mono text-xs" data-test="audit-metadata-match">
            <template v-for="part in highlightMetadata([message.role, message.type, message.name, message.callId].filter(Boolean).join(' '), index)" :key="part.key">
              <mark v-if="part.hit" class="bg-orange-400 text-black">{{ part.text }}</mark><template v-else>{{ part.text }}</template>
            </template>
          </p>

          <AuditText
            v-if="message.text"
            class="mt-3"
            :text="message.text" :query="committedQuery" :initial-limit="textLimit"
            :active-offset="active?.message === index && active.field === 'text' ? active.offset : -1"
            :active-length="active?.message === index ? active.length : 0"
          />
          <p
            v-else
            data-test="audit-conversation-non-text"
            class="mt-3 flex flex-wrap items-center gap-2 text-xs text-gray-500 dark:text-gray-400"
          >
            <Icon name="infoCircle" size="xs" class="flex-shrink-0" />
            <span>{{ t('admin.riskControl.conversationNonTextContent') }}</span>
            <span v-if="message.nonTextTypes.length" class="max-w-full break-all font-mono">{{ message.nonTextTypes.join(', ') }}</span>
          </p>
          <p v-if="message.truncated" class="mt-2 text-xs text-amber-600 dark:text-amber-300">
            {{ t('admin.riskControl.conversationMessageTruncated') }}
          </p>
        </article>
        </div>
        <p v-if="!filteredMessages.length" class="py-6 text-sm text-gray-500">{{ t('admin.riskControl.parser.noneVisible') }}</p>
      </div>
      <p v-else data-test="audit-conversation-empty" class="rounded-lg border border-dashed border-gray-200 px-4 py-5 text-sm text-gray-500 dark:border-dark-700 dark:text-gray-400">
        {{ t('admin.riskControl.conversationNoMessages') }}
      </p>

      <div v-if="result.warnings.length" class="space-y-1" aria-live="polite">
        <p
          v-for="warning in result.warnings"
          :key="warning"
          class="flex items-start gap-2 text-xs text-amber-600 dark:text-amber-300"
        >
          <Icon name="exclamationTriangle" size="xs" class="mt-0.5 flex-shrink-0" />
          <span>{{ warningLabel(warning) }}</span>
        </p>
      </div>
    </template>

    <div
      v-else
      data-test="audit-conversation-unavailable"
      class="flex items-start gap-3 rounded-lg border border-dashed border-gray-200 px-4 py-5 text-sm dark:border-dark-700"
      aria-live="polite"
    >
      <Icon name="document" size="sm" class="mt-0.5 flex-shrink-0 text-gray-400" />
      <div>
        <p class="font-medium text-gray-800 dark:text-gray-100">{{ t('admin.riskControl.conversationUnavailable') }}</p>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ unavailableHint }}</p>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import type { ComponentPublicInstance } from 'vue'
import { useVirtualizer } from '@tanstack/vue-virtual'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import AuditText from './AuditText.vue'
import { auditCategories, auditCategory, defaultAuditKeywords, normalizeAuditKeywords, buildAuditSearchIndex, locateAuditMatch } from '@/utils/auditSearch'
import type { AuditCategory, AuditMatch, AuditSearchMessage } from '@/utils/auditSearch'
import { auditConversationLimits } from '@/utils/auditConversation'
import type {
  AuditConversationParseResult,
  AuditConversationRole,
  AuditConversationWarning,
} from '@/utils/auditConversation'

const props = withDefaults(defineProps<{
  result: AuditConversationParseResult
  textLimit?: number
  storageKey?: string
}>(), { textLimit: 0, storageKey: 'audit-parser-preferences' })

const { t } = useI18n()
const query = ref('')
const committedQuery = ref('')
const total = ref(0)
const ordinal = ref(0)
const busy = ref(false)
const active = ref<AuditMatch | null>(null)
const visibleCategories = ref<AuditCategory[]>([...auditCategories])
const keywords = ref([...defaultAuditKeywords])
const keywordDraft = ref(keywords.value.join('\n'))
const messageScroll = ref<HTMLElement | null>(null)
const messages = computed(() => props.result.status === 'ready' ? props.result.conversation.messages : [])
const filteredMessages = computed(() => messages.value.map((message, index) => ({ message, index }))
  .filter(({ message, index }) => visibleCategories.value.includes(auditCategory(message)) || index === active.value?.message))
const largeList = computed(() => filteredMessages.value.length > 50)
const listVirtualizer = useVirtualizer(computed(() => ({
  count: largeList.value ? filteredMessages.value.length : 0, getScrollElement: () => messageScroll.value,
  estimateSize: () => 220, overscan: 3,
})))
const renderedMessages = computed(() => largeList.value
  ? listVirtualizer.value.getVirtualItems().map(row => ({ ...filteredMessages.value[row.index]!, row }))
  : filteredMessages.value.map(entry => ({ ...entry, row: undefined })))
function measureRow(element: Element | ComponentPublicInstance | null) {
  if (largeList.value && element instanceof HTMLElement) listVirtualizer.value.measureElement(element)
}
let worker: Worker | null = null
let generation = 0
let timer: ReturnType<typeof setTimeout> | undefined
let searchMessages: AuditSearchMessage[] = []
let searchIndex = buildAuditSearchIndex([], '')
function savePreferences() {
  try { localStorage.setItem(props.storageKey, JSON.stringify({ categories: visibleCategories.value, keywords: keywords.value })) } catch { /* Storage may be disabled. */ }
}
function saveKeywords() {
  keywords.value = normalizeAuditKeywords(keywordDraft.value.split(/\r?\n/))
  keywordDraft.value = keywords.value.join('\n')
  savePreferences()
}
watch(visibleCategories, savePreferences, { deep: true })
async function acceptSearch(data: { id: number; total: number; match: AuditMatch | null }) {
  if (data.id !== generation) return
  busy.value = false
  total.value = data.total
  active.value = data.match
  committedQuery.value = query.value
  await nextTick()
  if (!active.value) return
  const visibleIndex = filteredMessages.value.findIndex(entry => entry.index === active.value!.message)
  if (largeList.value) {
    listVirtualizer.value.scrollToIndex(visibleIndex, { align: 'start' })
    await nextTick()
  }
  const node = messageScroll.value?.querySelector<HTMLElement>(`[data-message-index="${active.value.message}"]`)
  if (node && messageScroll.value) messageScroll.value.scrollTop += node.getBoundingClientRect().top - messageScroll.value.getBoundingClientRect().top
}
function runSearch(reindex = true) {
  const id = ++generation
  busy.value = true
  if (worker) {
    worker.postMessage({ id, ...(reindex ? { messages: searchMessages, query: query.value } : {}), ordinal: ordinal.value })
  } else {
    if (reindex) searchIndex = buildAuditSearchIndex(searchMessages, query.value)
    void acceptSearch({ id, total: searchIndex.total, match: locateAuditMatch(searchMessages, searchIndex, ordinal.value) })
  }
}
function jump(direction: number) {
  if (!total.value || busy.value) return
  ordinal.value = (ordinal.value + direction + total.value) % total.value
  runSearch(false)
}
watch([query, messages], () => {
  generation++
  clearTimeout(timer)
  busy.value = true
  active.value = null
  ordinal.value = 0
  searchMessages = messages.value.map(({ text, role, type, name, callId }) => ({ text, role, type, name, callId }))
  timer = setTimeout(() => runSearch(), 150)
}, { immediate: true })
onMounted(() => {
  try {
    const saved = JSON.parse(localStorage.getItem(props.storageKey) || 'null')
    if (saved) {
      if (Array.isArray(saved.categories)) visibleCategories.value = saved.categories.filter((v: AuditCategory) => auditCategories.includes(v))
      keywords.value = normalizeAuditKeywords(saved.keywords)
      keywordDraft.value = keywords.value.join('\n')
    }
  } catch { /* Ignore invalid presentation preferences. */ }
  if (typeof Worker !== 'undefined') {
    worker = new Worker(new URL('../../../utils/auditSearch.worker.ts', import.meta.url), { type: 'module' })
    worker.onmessage = event => { void acceptSearch(event.data) }
    worker.onerror = () => { worker?.terminate(); worker = null; runSearch() }
  }
})
onUnmounted(() => { generation++; clearTimeout(timer); worker?.terminate() })

const sourceLabel = computed(() => (
  props.result.status === 'ready' && props.result.source === 'snapshot'
    ? t('admin.riskControl.conversationSnapshot')
    : t('admin.riskControl.conversationLegacy')
))

const unavailableHint = computed(() => {
  if (props.result.status === 'ready') return ''
  const hints = {
    no_structured_conversation: 'admin.riskControl.conversationUnavailableHint',
    invalid_json: 'admin.riskControl.conversationInvalidJSON',
    truncated_json: 'admin.riskControl.conversationTruncatedJSON',
    snapshot_invalid: 'admin.riskControl.conversationSnapshotInvalid',
    input_too_large: 'admin.riskControl.conversationTooLarge',
    nesting_too_deep: 'admin.riskControl.conversationTooDeep',
  } as const
  return t(hints[props.result.reason])
})

function roleLabel(role: AuditConversationRole): string {
  return t('admin.riskControl.conversationRoles.' + role)
}

function roleIcon(role: AuditConversationRole): 'shield' | 'cog' | 'user' | 'chat' | 'terminal' | 'document' {
  if (role === 'system') return 'shield'
  if (role === 'developer' || role === 'instructions') return 'cog'
  if (role === 'user') return 'user'
  if (role === 'assistant') return 'chat'
  if (role === 'tool') return 'terminal'
  return 'document'
}

function roleClass(role: AuditConversationRole): string {
  if (role === 'system' || role === 'developer' || role === 'instructions') return 'text-violet-700 dark:text-violet-300'
  if (role === 'user') return 'text-sky-700 dark:text-sky-300'
  if (role === 'assistant') return 'text-emerald-700 dark:text-emerald-300'
  if (role === 'tool') return 'text-amber-700 dark:text-amber-300'
  return 'text-gray-700 dark:text-gray-300'
}

function typeLabel(type: string): string {
  if (type === 'tool_use' || type === 'tool_call' || type === 'function_call' || type === 'function') {
    return t('admin.riskControl.conversationToolCall')
  }
  if (type === 'tool_result' || type === 'function_call_output') {
    return t('admin.riskControl.conversationToolResult')
  }
  return type
}

function highlightMetadata(text: string, messageIndex: number) {
  if (!committedQuery.value || active.value?.message !== messageIndex || active.value.field !== 'metadata') {
    return [{ key: 'plain', text, hit: false, active: false }]
  }
  const start = Math.max(0, active.value.offset)
  const end = Math.min(text.length, start + active.value.length)
  if (start >= text.length || end <= start) return [{ key: 'plain', text, hit: false, active: false }]
  return [
    { key: 'before', text: text.slice(0, start), hit: false, active: false },
    { key: 'match', text: text.slice(start, end), hit: true, active: true },
    { key: 'after', text: text.slice(end), hit: false, active: false },
  ]
}

function warningLabel(warning: AuditConversationWarning): string {
  const labels: Record<AuditConversationWarning, string> = {
    source_truncated: 'admin.riskControl.conversationSourceTruncated',
    message_limit: 'admin.riskControl.conversationMessageLimit',
    text_limit: 'admin.riskControl.conversationTextLimit',
    non_text_content: 'admin.riskControl.conversationNonTextNotice',
  }
  return t(labels[warning], { count: auditConversationLimits.maxMessages })
}
</script>
