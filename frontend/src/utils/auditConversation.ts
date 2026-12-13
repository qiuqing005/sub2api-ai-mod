export const auditConversationLimits = {
  maxJSONBytes: 512 * 1024,
  maxJSONDepth: 12,
  maxMessages: 128,
  maxTextCharactersPerMessage: 16 * 1024,
  maxTotalTextCharacters: 32 * 1024,
  maxContentParts: 100,
  maxMetadataCharacters: 512,
} as const

export type AuditConversationRole = 'system' | 'developer' | 'instructions' | 'user' | 'assistant' | 'tool' | 'unknown'
export type AuditConversationSource = 'snapshot' | 'legacy'
export type AuditConversationWarning =
  | 'source_truncated'
  | 'message_limit'
  | 'text_limit'
  | 'non_text_content'
export type AuditConversationUnavailableReason =
  | 'no_structured_conversation'
  | 'invalid_json'
  | 'truncated_json'
  | 'snapshot_invalid'
  | 'input_too_large'
  | 'nesting_too_deep'

export interface AuditConversationMessage {
  role: AuditConversationRole
  type?: string
  name?: string
  callId?: string
  text: string
  truncated: boolean
  nonTextTypes: string[]
}

export interface AuditConversation {
  version: 1
  protocol: string
  messages: AuditConversationMessage[]
  truncated: boolean
}

export type AuditConversationParseResult =
  | {
      status: 'ready'
      source: AuditConversationSource
      conversation: AuditConversation
      warnings: AuditConversationWarning[]
    }
  | {
      status: 'unavailable'
      source: AuditConversationSource
      reason: AuditConversationUnavailableReason
      warnings: AuditConversationWarning[]
    }

export interface ParseAuditConversationOptions {
  conversationJSON?: string | null
  content?: string | null
  contentTruncated?: boolean
}

type RecordValue = Record<string, unknown>
type ParseState = {
  messages: AuditConversationMessage[]
  warnings: Set<AuditConversationWarning>
  totalTextCharacters: number
}
type ContentDetails = {
  text: string
  nonTextTypes: string[]
  truncated: boolean
}
type DecodedJSON =
  | { ok: true; value: unknown }
  | { ok: false; reason: Exclude<AuditConversationUnavailableReason, 'no_structured_conversation' | 'snapshot_invalid' | 'truncated_json'> }

const knownRoles = new Set(['system', 'developer', 'instructions', 'user', 'assistant', 'tool', 'function', 'unknown'])
const nonTextTypePattern = /^(?:(?:input|output)_)?(?:image(?:_url)?|audio(?:_url)?|video(?:_url)?|file(?:_data|_url)?|binary|document)$/i

export function parseAuditConversation(options: ParseAuditConversationOptions): AuditConversationParseResult {
  const snapshot = options.conversationJSON?.trim()
  if (snapshot) {
    return parseSnapshot(snapshot, Boolean(options.contentTruncated))
  }
  return parseLegacyContent(options.content ?? '', Boolean(options.contentTruncated))
}

function parseSnapshot(snapshot: string, inputTruncated: boolean): AuditConversationParseResult {
  const decoded = decodeJSON(snapshot, true)
  if (!decoded.ok) {
    return unavailable('snapshot', decoded.reason === 'invalid_json' ? 'snapshot_invalid' : decoded.reason, inputTruncated)
  }
  if (!isRecord(decoded.value)
    || decoded.value.version !== 1
    || typeof decoded.value.protocol !== 'string'
    || !decoded.value.protocol.trim()
    || !Array.isArray(decoded.value.messages)
    || typeof decoded.value.truncated !== 'boolean') {
    return unavailable('snapshot', 'snapshot_invalid', inputTruncated)
  }

  const state = createParseState(inputTruncated || decoded.value.truncated)
  for (const item of decoded.value.messages) {
    if (!isRecord(item) || typeof item.role !== 'string' || typeof item.text !== 'string') {
      return unavailable('snapshot', 'snapshot_invalid', inputTruncated)
    }
    const type = readMetadata(item.type)
    const nonTextTypes = isNonTextType(type) ? [type] : []
    if (nonTextTypes.length > 0) {
      state.warnings.add('non_text_content')
    }
    appendMessage(state, {
      role: normalizeRole(item.role),
      type,
      name: readMetadata(item.name),
      callId: readMetadata(item.call_id),
      text: nonTextTypes.length > 0 ? '' : item.text,
      truncated: Boolean(item.truncated),
      nonTextTypes,
    }, true)
  }

  return ready('snapshot', {
    version: 1,
    protocol: clipMetadata(decoded.value.protocol),
    messages: state.messages,
    truncated: inputTruncated || decoded.value.truncated || state.warnings.has('message_limit') || state.warnings.has('text_limit'),
  }, state)
}

function parseLegacyContent(content: string, inputTruncated: boolean): AuditConversationParseResult {
  const trimmedContent = content.trim()
  if (!trimmedContent || (trimmedContent[0] !== '{' && trimmedContent[0] !== '[' && trimmedContent[0] !== '"')) {
    return unavailable('legacy', 'no_structured_conversation', inputTruncated)
  }
  const decoded = decodeJSON(content)
  if (!decoded.ok) {
    const reason = inputTruncated && decoded.reason === 'invalid_json' ? 'truncated_json' : decoded.reason
    return unavailable('legacy', reason, inputTruncated)
  }

  const state = createParseState(inputTruncated)
  let protocol = ''
  if (Array.isArray(decoded.value)) {
    protocol = parseLegacyMessageArray(decoded.value, state)
  } else if (isRecord(decoded.value)) {
    const system = readTextContent(decoded.value.system)
    if (system.text || system.nonTextTypes.length > 0) {
      appendMessage(state, {
        role: 'system',
        type: 'system',
        text: system.text,
        truncated: system.truncated,
        nonTextTypes: system.nonTextTypes,
      })
    }
    const instructions = readTextContent(decoded.value.instructions)
    if (instructions.text || instructions.nonTextTypes.length > 0) {
      appendMessage(state, {
        role: 'instructions',
        type: 'instructions',
        text: instructions.text,
        truncated: instructions.truncated,
        nonTextTypes: instructions.nonTextTypes,
      })
    }
    if (Array.isArray(decoded.value.messages)) {
      protocol = parseChatMessages(decoded.value.messages, state)
    } else if (Array.isArray(decoded.value.input)) {
      protocol = parseLegacyMessageArray(decoded.value.input, state)
    } else if (typeof decoded.value.input === 'string') {
      protocol = 'responses'
      appendMessage(state, {
        role: 'user',
        text: decoded.value.input,
        truncated: false,
        nonTextTypes: [],
      })
    }
  }

  if (!protocol || state.messages.length === 0) {
    return unavailable('legacy', 'no_structured_conversation', inputTruncated)
  }

  return ready('legacy', {
    version: 1,
    protocol,
    messages: state.messages,
    truncated: inputTruncated || state.warnings.has('message_limit') || state.warnings.has('text_limit'),
  }, state)
}

function parseLegacyMessageArray(items: unknown[], state: ParseState): string {
  if (items.length === 0) return ''
  if (items.every(isStandardChatMessage)) {
    return parseChatMessages(items, state)
  }
  if (items.every(isStandardResponseInputItem)) {
    return parseResponsesInput(items, state)
  }
  return ''
}

function parseChatMessages(items: unknown[], state: ParseState): string {
  if (!items.length || !items.every(isStandardChatMessage)) return ''
  for (const item of items) {
    appendChatMessage(item as RecordValue, state)
  }
  return 'chat_completions'
}

function parseResponsesInput(items: unknown[], state: ParseState): string {
  if (!items.length || !items.every(isStandardResponseInputItem)) return ''
  for (const item of items) {
    const entry = item as RecordValue
    const type = readMetadata(entry.type)
    if (type === 'message') {
      appendChatMessage(entry, state)
      continue
    }
    if (type === 'function_call' || type === 'tool_call') {
      appendToolCall(entry, state, 'assistant', type)
      continue
    }
    if (type === 'function_call_output' || type === 'tool_result') {
      appendToolResult(entry, state, type)
      continue
    }
    if (type === 'input_text') {
      appendMessage(state, {
        role: 'user',
        type,
        text: readTextContent(entry.text ?? entry.content).text,
        truncated: false,
        nonTextTypes: [],
      })
      continue
    }
    if (type === 'output_text') {
      appendMessage(state, {
        role: 'assistant',
        type,
        text: readTextContent(entry.text ?? entry.content).text,
        truncated: false,
        nonTextTypes: [],
      })
      continue
    }
    if (type && (type.startsWith('input_') || type.startsWith('output_'))) {
      const content = readTextContent(entry)
      appendMessage(state, {
        role: type.startsWith('input_') ? 'user' : 'assistant',
        type,
        text: content.text,
        truncated: content.truncated,
        nonTextTypes: content.nonTextTypes,
      })
      continue
    }
    appendMessage(state, {
      role: 'unknown',
      type,
      text: '',
      truncated: false,
      nonTextTypes: type ? [type] : [],
    })
    state.warnings.add('non_text_content')
  }
  return 'responses'
}

function appendChatMessage(entry: RecordValue, state: ParseState): void {
  const role = normalizeRole(entry.role)
  const content = readTextContent(entry.content ?? entry.text)
  const messageType = readMetadata(entry.type)
  const hasToolCalls = Array.isArray(entry.tool_calls) || isRecord(entry.function_call)
  const hasStructuredToolContent = Array.isArray(entry.content) && entry.content.some((part) => (
    isRecord(part)
    && ['tool_use', 'function_call', 'tool_call', 'tool_result', 'function_call_output'].includes(readMetadata(part.type) ?? '')
  ))
  if (content.text || content.nonTextTypes.length > 0 || (!hasToolCalls && !hasStructuredToolContent)) {
    appendMessage(state, {
      role,
      type: messageType,
      name: readMetadata(entry.name),
      callId: readMetadata(entry.tool_call_id ?? entry.call_id),
      text: content.text,
      truncated: content.truncated,
      nonTextTypes: content.nonTextTypes,
    })
  }

  if (Array.isArray(entry.content)) {
    for (const part of entry.content.slice(0, auditConversationLimits.maxContentParts)) {
      if (!isRecord(part)) continue
      const type = readMetadata(part.type)
      if (type === 'tool_use' || type === 'function_call' || type === 'tool_call') {
        appendToolCall(part, state, 'assistant', type)
      } else if (type === 'tool_result' || type === 'function_call_output') {
        appendToolResult(part, state, type)
      }
    }
  }

  if (Array.isArray(entry.tool_calls)) {
    for (const call of entry.tool_calls.slice(0, auditConversationLimits.maxContentParts)) {
      if (isRecord(call)) appendToolCall(call, state, 'assistant', readMetadata(call.type) || 'tool_call')
    }
  }
  if (isRecord(entry.function_call)) {
    appendToolCall(entry.function_call, state, 'assistant', 'function_call')
  }
}

function appendToolCall(entry: RecordValue, state: ParseState, role: AuditConversationRole, type: string): void {
  const functionValue = isRecord(entry.function) ? entry.function : undefined
  appendMessage(state, {
    role,
    type,
    name: readMetadata(entry.name ?? functionValue?.name),
    callId: readMetadata(entry.id ?? entry.call_id ?? entry.tool_call_id),
    text: serializeToolPayload(entry.input ?? entry.arguments ?? functionValue?.arguments),
    truncated: false,
    nonTextTypes: [],
  })
}

function appendToolResult(entry: RecordValue, state: ParseState, type: string): void {
  const value = entry.output ?? entry.content ?? entry.text
  const content = readTextContent(value)
  if (!content.text && !content.nonTextTypes.length && !content.truncated) {
    content.text = serializeToolPayload(value)
  }
  appendMessage(state, {
    role: 'tool',
    type,
    name: readMetadata(entry.name),
    callId: readMetadata(entry.tool_use_id ?? entry.call_id ?? entry.tool_call_id ?? entry.id),
    text: content.text,
    truncated: content.truncated,
    nonTextTypes: content.nonTextTypes,
  })
}

function readTextContent(
  value: unknown,
  depth = 0,
  remainingParts: number = auditConversationLimits.maxContentParts
): ContentDetails {
  if (depth > auditConversationLimits.maxJSONDepth || remainingParts <= 0) {
    return { text: '', nonTextTypes: [], truncated: true }
  }
  if (typeof value === 'string') {
    return { text: value, nonTextTypes: [], truncated: false }
  }
  if (Array.isArray(value)) {
    const values = value.slice(0, remainingParts).map((item) => readTextContent(item, depth + 1, remainingParts - 1))
    return {
      text: values.map((item) => item.text).filter(Boolean).join('\n'),
      nonTextTypes: values.flatMap((item) => item.nonTextTypes),
      truncated: value.length > remainingParts || values.some((item) => item.truncated),
    }
  }
  if (!isRecord(value)) {
    return { text: '', nonTextTypes: [], truncated: false }
  }

  const type = readMetadata(value.type)
  if (isNonTextType(type)) {
    return { text: '', nonTextTypes: [type], truncated: false }
  }
  if (value.text !== undefined) return readTextContent(value.text, depth + 1, remainingParts - 1)
  if (value.content !== undefined) return readTextContent(value.content, depth + 1, remainingParts - 1)
  if (value.output !== undefined) return readTextContent(value.output, depth + 1, remainingParts - 1)
  if (value.value !== undefined) return readTextContent(value.value, depth + 1, remainingParts - 1)
  return { text: '', nonTextTypes: [], truncated: false }
}

function appendMessage(state: ParseState, message: Omit<AuditConversationMessage, 'truncated'> & { truncated: boolean }, complete = false): void {
  if (!complete && state.messages.length >= auditConversationLimits.maxMessages) {
    state.warnings.add('message_limit')
    return
  }
  const text = complete ? { value: message.text, truncated: false } : limitText(message.text, state)
  if (message.nonTextTypes.length > 0) state.warnings.add('non_text_content')
  state.messages.push({
    ...message,
    text: text.value,
    truncated: message.truncated || text.truncated,
    nonTextTypes: unique(message.nonTextTypes).slice(0, auditConversationLimits.maxContentParts),
  })
}

function limitText(value: string, state: ParseState): { value: string; truncated: boolean } {
  const available = Math.max(0, auditConversationLimits.maxTotalTextCharacters - state.totalTextCharacters)
  const limit = Math.min(auditConversationLimits.maxTextCharactersPerMessage, available)
  if (value.length <= limit) {
    state.totalTextCharacters += value.length
    return { value, truncated: false }
  }
  state.totalTextCharacters += limit
  state.warnings.add('text_limit')
  return { value: value.slice(0, limit), truncated: true }
}

function serializeToolPayload(value: unknown): string {
  if (typeof value === 'string') return value
  if (value === undefined || value === null) return ''
  try {
    return JSON.stringify(value)
  } catch {
    return ''
  }
}

function decodeJSON(source: string, complete = false): DecodedJSON {
  const value = source.trim()
  if (!complete && utf8ByteLength(value) > auditConversationLimits.maxJSONBytes) {
    return { ok: false, reason: 'input_too_large' }
  }
  if (!isJSONDepthWithinLimit(value)) {
    return { ok: false, reason: 'nesting_too_deep' }
  }
  try {
    return { ok: true, value: JSON.parse(value) }
  } catch {
    return { ok: false, reason: 'invalid_json' }
  }
}

function isJSONDepthWithinLimit(value: string): boolean {
  let depth = 0
  let inString = false
  let escaped = false
  for (const char of value) {
    if (inString) {
      if (escaped) {
        escaped = false
      } else if (char === '\\') {
        escaped = true
      } else if (char === '"') {
        inString = false
      }
      continue
    }
    if (char === '"') {
      inString = true
    } else if (char === '{' || char === '[') {
      depth += 1
      if (depth > auditConversationLimits.maxJSONDepth) return false
    } else if (char === '}' || char === ']') {
      depth -= 1
    }
  }
  return true
}

function utf8ByteLength(value: string): number {
  let length = 0
  for (let index = 0; index < value.length; index += 1) {
    const code = value.charCodeAt(index)
    if (code <= 0x7f) {
      length += 1
    } else if (code <= 0x7ff) {
      length += 2
    } else if (code >= 0xd800 && code <= 0xdbff && index + 1 < value.length) {
      const next = value.charCodeAt(index + 1)
      if (next >= 0xdc00 && next <= 0xdfff) {
        length += 4
        index += 1
      } else {
        length += 3
      }
    } else {
      length += 3
    }
    if (length > auditConversationLimits.maxJSONBytes) return length
  }
  return length
}

function ready(source: AuditConversationSource, conversation: AuditConversation, state: ParseState): AuditConversationParseResult {
  return {
    status: 'ready',
    source,
    conversation,
    warnings: [...state.warnings],
  }
}

function unavailable(
  source: AuditConversationSource,
  reason: AuditConversationUnavailableReason,
  inputTruncated: boolean
): AuditConversationParseResult {
  return {
    status: 'unavailable',
    source,
    reason,
    warnings: inputTruncated ? ['source_truncated'] : [],
  }
}

function createParseState(inputTruncated: boolean): ParseState {
  return {
    messages: [],
    warnings: inputTruncated ? new Set<AuditConversationWarning>(['source_truncated']) : new Set<AuditConversationWarning>(),
    totalTextCharacters: 0,
  }
}

function isStandardChatMessage(value: unknown): value is RecordValue {
  return isRecord(value) && typeof value.role === 'string' && knownRoles.has(value.role.toLowerCase())
}

function isStandardResponseInputItem(value: unknown): value is RecordValue {
  if (!isRecord(value) || typeof value.type !== 'string') return false
  return [
    'message',
    'function_call',
    'tool_call',
    'function_call_output',
    'tool_result',
    'input_text',
    'output_text',
    'reasoning',
  ].includes(value.type) || value.type.startsWith('input_') || value.type.startsWith('output_')
}

function normalizeRole(value: unknown): AuditConversationRole {
  if (typeof value !== 'string') return 'unknown'
  const role = value.toLowerCase()
  if (role === 'function') return 'tool'
  if (role === 'system' || role === 'developer' || role === 'instructions' || role === 'user' || role === 'assistant' || role === 'tool') {
    return role
  }
  return 'unknown'
}

function readMetadata(value: unknown): string | undefined {
  if (typeof value !== 'string' || !value) return undefined
  return clipMetadata(value)
}

function clipMetadata(value: string): string {
  return value.slice(0, auditConversationLimits.maxMetadataCharacters)
}

function isNonTextType(type: string | undefined): type is string {
  return Boolean(type && nonTextTypePattern.test(type))
}

function unique(values: string[]): string[] {
  return [...new Set(values)]
}

function isRecord(value: unknown): value is RecordValue {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value)
}
