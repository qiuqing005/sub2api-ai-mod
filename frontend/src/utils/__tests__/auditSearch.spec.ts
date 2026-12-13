import { describe, expect, it } from 'vitest'
import { auditCategory, buildAuditSearchIndex, locateAuditMatch, normalizeAuditKeywords } from '../auditSearch'
import { parseAuditConversation } from '../auditConversation'

describe('audit search and complete snapshots', () => {
  it('finds literal, multilingual, end-of-text and metadata matches without a hit-array cap', () => {
    const messages = [
      { role: 'user', text: '逆向 [a.b] hello HELLO' },
      { role: 'tool', text: 'x'.repeat(70000) + '还原源码', name: 'inspect' },
    ]
    expect(buildAuditSearchIndex(messages, '[a.b]').total).toBe(1)
    expect(buildAuditSearchIndex(messages, 'hello').total).toBe(2)
    const index = buildAuditSearchIndex(messages, '还原源码')
    expect(locateAuditMatch(messages, index, 0)).toMatchObject({ message: 1, offset: 70000, field: 'text' })
    expect(locateAuditMatch(messages, buildAuditSearchIndex(messages, 'inspect'), 0)?.field).toBe('metadata')
    const repeated = [{ role: 'user', text: 'a'.repeat(100000) }]
    const hugeIndex = buildAuditSearchIndex(repeated, 'a')
    expect(hugeIndex.total).toBe(100000)
    expect(locateAuditMatch(repeated, hugeIndex, 99999)?.offset).toBe(99999)
  })
  it('classifies tools before assistant roles and never treats shortcut keywords as block rules', () => {
    expect(auditCategory({ role: 'assistant', type: 'tool_call', text: '' })).toBe('tool_call')
    expect(auditCategory({ role: 'system', text: '' })).toBe('instructions')
    expect(normalizeAuditKeywords([' 逆向 ', '逆向', '', '自定义'])).toEqual(['逆向', '自定义'])
    expect(normalizeAuditKeywords([])).toEqual([])
  })
  it('preserves more than 128 messages and more than 512KiB of snapshot text', () => {
    const text = '完整'.repeat(400000) + '末尾证据'
    const result = parseAuditConversation({
      conversationJSON: JSON.stringify({ version: 1, protocol: 'responses', truncated: false,
        messages: Array.from({ length: 140 }, (_, i) => ({ role: 'user', text: i === 139 ? text : String(i) })) }),
    })
    expect(result.status).toBe('ready')
    if (result.status !== 'ready') return
    expect(result.conversation.messages).toHaveLength(140)
    expect(result.conversation.messages[139].text).toBe(text)
    expect(result.warnings).not.toContain('text_limit')
  })
})
