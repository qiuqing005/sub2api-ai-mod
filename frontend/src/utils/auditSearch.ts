export const defaultAuditKeywords = ['逆向', '还原源码', '爬虫', '网络攻击']
export type AuditCategory = 'instructions' | 'user' | 'assistant' | 'tool_call' | 'tool_result' | 'other'
export const auditCategories: AuditCategory[] = ['instructions', 'user', 'assistant', 'tool_call', 'tool_result', 'other']
export interface AuditSearchMessage {
  text: string
  role: string
  type?: string
  name?: string
  callId?: string
}
export interface AuditSearchIndex { query: string; counts: number[]; total: number }
export interface AuditMatch { message: number; offset: number; length: number; field: 'text' | 'metadata' }

export function auditCategory(message: AuditSearchMessage): AuditCategory {
  if (/^(tool_call|tool_use|function_call|function)$/.test(message.type || '')) return 'tool_call'
  if (message.role === 'tool' || /(?:tool_result|_output)$/.test(message.type || '')) return 'tool_result'
  if (['instructions', 'system', 'developer'].includes(message.role)) return 'instructions'
  if (message.role === 'user' || message.role === 'assistant') return message.role
  return 'other'
}

export function literalPattern(query: string): RegExp {
  return new RegExp(query.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'giu')
}

function metadata(message: AuditSearchMessage): string {
  return [message.role, message.type, message.name, message.callId].filter(Boolean).join(' ')
}

export function buildAuditSearchIndex(messages: AuditSearchMessage[], query: string): AuditSearchIndex {
  const counts = messages.map(message => {
    if (!query) return 0
    let count = 0
    const pattern = literalPattern(query)
    for (const text of [message.text, metadata(message)]) {
      pattern.lastIndex = 0
      while (pattern.exec(text)) count++
    }
    return count
  })
  return { query, counts, total: counts.reduce((sum, count) => sum + count, 0) }
}

// Count indexes, rather than retaining every offset of a repeated one-letter query.
export function locateAuditMatch(messages: AuditSearchMessage[], index: AuditSearchIndex, ordinal: number): AuditMatch | null {
  if (ordinal < 0 || ordinal >= index.total || !index.query) return null
  let remaining = ordinal
  for (let i = 0; i < messages.length; i++) {
    const count = index.counts[i] || 0
    if (remaining >= count) { remaining -= count; continue }
    const pattern = literalPattern(index.query)
    for (const field of ['text', 'metadata'] as const) {
      pattern.lastIndex = 0
      const text = field === 'text' ? messages[i].text : metadata(messages[i])
      let match: RegExpExecArray | null
      while ((match = pattern.exec(text))) {
        if (remaining-- === 0) return { message: i, offset: match.index, length: match[0].length, field }
      }
    }
  }
  return null
}

export function normalizeAuditKeywords(value: unknown): string[] {
  if (!Array.isArray(value)) return [...defaultAuditKeywords]
  return [...new Set(value.filter((v): v is string => typeof v === 'string')
    .map(v => v.trim()).filter(v => v.length > 0 && v.length <= 200))].slice(0, 100)
}
