import { describe, expect, it } from 'vitest'
import {
  auditConversationLimits,
  parseAuditConversation,
} from '../auditConversation'

describe('parseAuditConversation', () => {
  it('preserves textual file-search snapshots and legacy system/object tool output', () => {
    const snapshot = parseAuditConversation({
      conversationJSON: JSON.stringify({
        version: 1, protocol: 'responses', truncated: false,
        messages: [{ role: 'tool', type: 'file_search_output', text: '{"matches":["report"]}' }],
      }),
    })
    expect(snapshot.status).toBe('ready')
    if (snapshot.status === 'ready') {
      expect(snapshot.conversation.messages[0].text).toBe('{"matches":["report"]}')
    }
    const legacy = parseAuditConversation({
      content: JSON.stringify({
        system: [{ type: 'text', text: 'preserve this policy' }],
        messages: [{
          role: 'user', content: [{
            type: 'tool_result', tool_use_id: 'c1', content: { status: 'ok', matches: ['report'] },
          }],
        }],
      }),
    })
    expect(legacy.status).toBe('ready')
    if (legacy.status === 'ready') {
      expect(legacy.conversation.messages[0]).toMatchObject({ role: 'system', text: 'preserve this policy' })
      expect(legacy.conversation.messages[1]).toMatchObject({
        role: 'tool', callId: 'c1', text: '{"status":"ok","matches":["report"]}',
      })
    }
  })

  it('uses the structured snapshot and preserves standard roles and tool metadata', () => {
    const result = parseAuditConversation({
      conversationJSON: JSON.stringify({
        version: 1,
        protocol: 'gateway_snapshot',
        messages: [
          { role: 'system', text: 'system rule' },
          { role: 'developer', text: 'developer rule' },
          { role: 'user', text: 'look this up' },
          { role: 'assistant', type: 'tool_call', name: 'lookup', call_id: 'call_1', text: '{"q":"test"}' },
          { role: 'tool', type: 'tool_result', name: 'lookup', call_id: 'call_1', text: '{"result":"ok"}' },
        ],
        truncated: false,
      }),
      content: 'legacy excerpt must remain untouched',
    })

    expect(result.status).toBe('ready')
    if (result.status !== 'ready') return

    expect(result.source).toBe('snapshot')
    expect(result.conversation.protocol).toBe('gateway_snapshot')
    expect(result.conversation.messages.map((message) => message.role)).toEqual([
      'system',
      'developer',
      'user',
      'assistant',
      'tool',
    ])
    expect(result.conversation.messages[3]).toMatchObject({
      type: 'tool_call',
      name: 'lookup',
      callId: 'call_1',
      text: '{"q":"test"}',
    })
  })

  it('recovers nested OpenAI messages, function calls, and safe non-text metadata', () => {
    const result = parseAuditConversation({
      content: JSON.stringify({
        messages: [
          {
            role: 'developer',
            content: [{ type: 'text', text: { value: 'apply policy' } }],
          },
          {
            role: 'user',
            content: [
              { type: 'text', text: { value: 'hello' } },
              { type: 'image_url', image_url: { url: 'https://example.test/never-load.png' } },
            ],
          },
          {
            role: 'assistant',
            tool_calls: [{
              id: 'call_abc',
              type: 'function',
              function: { name: 'lookup_order', arguments: '{"order":"A-1"}' },
            }],
          },
          {
            role: 'tool',
            tool_call_id: 'call_abc',
            name: 'lookup_order',
            content: 'order found',
          },
        ],
      }),
    })

    expect(result.status).toBe('ready')
    if (result.status !== 'ready') return

    expect(result.source).toBe('legacy')
    expect(result.conversation.messages).toEqual(expect.arrayContaining([
      expect.objectContaining({ role: 'developer', text: 'apply policy' }),
      expect.objectContaining({ role: 'user', text: 'hello', nonTextTypes: ['image_url'] }),
      expect.objectContaining({
        role: 'assistant',
        type: 'function',
        name: 'lookup_order',
        callId: 'call_abc',
        text: '{"order":"A-1"}',
      }),
      expect.objectContaining({
        role: 'tool',
        name: 'lookup_order',
        callId: 'call_abc',
        text: 'order found',
      }),
    ]))
    expect(result.warnings).toContain('non_text_content')
    expect(JSON.stringify(result.conversation)).not.toContain('never-load.png')
  })

  it('recovers Anthropic tool use and tool results', () => {
    const result = parseAuditConversation({
      content: JSON.stringify({
        messages: [
          { role: 'user', content: 'find the account' },
          {
            role: 'assistant',
            content: [
              { type: 'text', text: 'I will check.' },
              { type: 'tool_use', id: 'toolu_1', name: 'find_account', input: { email: 'a@example.test' } },
            ],
          },
          {
            role: 'user',
            content: [{ type: 'tool_result', tool_use_id: 'toolu_1', content: 'account found' }],
          },
        ],
      }),
    })

    expect(result.status).toBe('ready')
    if (result.status !== 'ready') return

    expect(result.conversation.messages).toEqual(expect.arrayContaining([
      expect.objectContaining({ role: 'assistant', text: 'I will check.' }),
      expect.objectContaining({
        role: 'assistant',
        type: 'tool_use',
        name: 'find_account',
        callId: 'toolu_1',
        text: '{"email":"a@example.test"}',
      }),
      expect.objectContaining({
        role: 'tool',
        type: 'tool_result',
        callId: 'toolu_1',
        text: 'account found',
      }),
    ]))
  })

  it('keeps Responses instructions distinct from user input and preserves media as metadata', () => {
    const result = parseAuditConversation({
      content: JSON.stringify({
        instructions: 'Use the internal support policy.',
        input: [
          { type: 'input_text', text: 'Find account A-1.' },
          { type: 'input_image', image_url: 'https://example.test/never-load.png' },
          { type: 'function_call', name: 'find_account', call_id: 'call_1', arguments: '{"id":"A-1"}' },
          { type: 'function_call_output', call_id: 'call_1', output: 'account found' },
        ],
      }),
    })

    expect(result.status).toBe('ready')
    if (result.status !== 'ready') return

    expect(result.conversation.messages[0]).toMatchObject({
      role: 'instructions',
      type: 'instructions',
      text: 'Use the internal support policy.',
    })
    expect(result.conversation.messages).toEqual(expect.arrayContaining([
      expect.objectContaining({ role: 'user', type: 'input_text', text: 'Find account A-1.' }),
      expect.objectContaining({ role: 'user', type: 'input_image', text: '', nonTextTypes: ['input_image'] }),
      expect.objectContaining({ role: 'assistant', type: 'function_call', name: 'find_account', callId: 'call_1' }),
      expect.objectContaining({ role: 'tool', type: 'function_call_output', callId: 'call_1', text: 'account found' }),
    ]))
    expect(JSON.stringify(result.conversation)).not.toContain('never-load.png')
  })

  it('does not infer roles from ordinary excerpts and distinguishes invalid truncated JSON', () => {
    const excerpt = parseAuditConversation({ content: 'A normal saved excerpt, not an API request.' })
    const truncated = parseAuditConversation({ content: '{"messages":[', contentTruncated: true })

    expect(excerpt).toMatchObject({
      status: 'unavailable',
      reason: 'no_structured_conversation',
    })
    expect(truncated).toMatchObject({
      status: 'unavailable',
      reason: 'truncated_json',
      warnings: ['source_truncated'],
    })
  })

  it('keeps XSS-like text inert and enforces text, message, size, and depth limits', () => {
    const xss = '<img src=x onerror=alert(1)>'
    const xssResult = parseAuditConversation({
      content: JSON.stringify({ messages: [{ role: 'user', content: xss }] }),
    })
    const manyMessages = parseAuditConversation({
      content: JSON.stringify({
        messages: Array.from({ length: auditConversationLimits.maxMessages + 1 }, (_, index) => ({
          role: 'user',
          content: 'message ' + index,
        })),
      }),
    })
    const tooLarge = parseAuditConversation({
      content: '{"messages":"' + 'x'.repeat(auditConversationLimits.maxJSONBytes) + '"}',
    })
    const deeplyNested = parseAuditConversation({
      content: '['.repeat(auditConversationLimits.maxJSONDepth + 1) + ']'.repeat(auditConversationLimits.maxJSONDepth + 1),
    })
    const totalTextLimited = parseAuditConversation({
      content: JSON.stringify({
        messages: [
          { role: 'user', content: 'a'.repeat(auditConversationLimits.maxTextCharactersPerMessage + 1) },
          { role: 'assistant', content: 'b'.repeat(auditConversationLimits.maxTextCharactersPerMessage + 1) },
        ],
      }),
    })

    expect(xssResult.status).toBe('ready')
    if (xssResult.status === 'ready') {
      expect(xssResult.conversation.messages[0].text).toBe(xss)
    }
    expect(manyMessages.status).toBe('ready')
    if (manyMessages.status === 'ready') {
      expect(manyMessages.conversation.messages).toHaveLength(auditConversationLimits.maxMessages)
      expect(manyMessages.warnings).toContain('message_limit')
    }
    expect(tooLarge).toMatchObject({ status: 'unavailable', reason: 'input_too_large' })
    expect(deeplyNested).toMatchObject({ status: 'unavailable', reason: 'nesting_too_deep' })
    expect(totalTextLimited.status).toBe('ready')
    if (totalTextLimited.status === 'ready') {
      expect(totalTextLimited.conversation.messages[0].text).toHaveLength(auditConversationLimits.maxTextCharactersPerMessage)
      expect(totalTextLimited.conversation.messages[1].text).toHaveLength(
        auditConversationLimits.maxTotalTextCharacters - auditConversationLimits.maxTextCharactersPerMessage
      )
      expect(totalTextLimited.warnings).toContain('text_limit')
    }
  })

  it('renders a truncated empty snapshot as an explicit bounded result', () => {
    const result = parseAuditConversation({
      conversationJSON: JSON.stringify({
        version: 1,
        protocol: 'gateway_snapshot',
        messages: [],
        truncated: true,
      }),
    })

    expect(result).toMatchObject({
      status: 'ready',
      source: 'snapshot',
      conversation: {
        messages: [],
        truncated: true,
      },
      warnings: ['source_truncated'],
    })
  })
})
