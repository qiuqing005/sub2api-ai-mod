import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AuditConversation from '../AuditConversation.vue'
import { parseAuditConversation } from '@/utils/auditConversation'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, string | number>) => (
      key.replace(/\{(\w+)\}/g, (_, token) => String(params?.[token] ?? '{' + token + '}'))
    ),
  }),
}))

describe('AuditConversation', () => {
  it('renders roles, tool metadata, and XSS-like text as inert preformatted text', () => {
    const unsafeText = '<img src=x onerror=alert(1)>'
    const result = parseAuditConversation({
      conversationJSON: JSON.stringify({
        version: 1,
        protocol: 'gateway_snapshot',
        messages: [
          { role: 'system', text: 'system instruction' },
          { role: 'developer', text: 'developer instruction' },
          { role: 'user', text: unsafeText },
          { role: 'assistant', type: 'tool_call', name: 'lookup', call_id: 'call_1', text: '{"q":"x"}' },
          { role: 'tool', type: 'tool_result', name: 'lookup', call_id: 'call_1', text: 'done' },
        ],
        truncated: false,
      }),
    })

    const wrapper = mount(AuditConversation, {
      props: { result },
    })

    expect(wrapper.get('[data-test="audit-conversation"]').text()).toContain('admin.riskControl.conversationRoles.system')
    expect(wrapper.get('[data-test="audit-conversation"]').text()).toContain('admin.riskControl.conversationRoles.developer')
    expect(wrapper.get('[data-test="audit-conversation"]').text()).toContain('admin.riskControl.conversationRoles.user')
    expect(wrapper.get('[data-test="audit-conversation"]').text()).toContain('admin.riskControl.conversationRoles.assistant')
    expect(wrapper.get('[data-test="audit-conversation"]').text()).toContain('admin.riskControl.conversationRoles.tool')
    expect(wrapper.text()).toContain('admin.riskControl.conversationToolName')
    expect(wrapper.text()).toContain('admin.riskControl.conversationCallId')
    expect(wrapper.findAll('[data-test="audit-conversation-message"]')
      .some((message) => message.text().includes(unsafeText))).toBe(true)
    expect(wrapper.find('img').exists()).toBe(false)
  })

  it('shows the historical-excerpt fallback and bounded parsing reason', () => {
    const result = parseAuditConversation({
      content: '{"messages":[',
      contentTruncated: true,
    })

    const wrapper = mount(AuditConversation, {
      props: { result },
    })

    expect(wrapper.get('[data-test="audit-conversation-unavailable"]').text())
      .toContain('admin.riskControl.conversationUnavailable')
    expect(wrapper.text()).toContain('admin.riskControl.conversationTruncatedJSON')
  })

  it('shows an explicit empty state for a truncated snapshot without messages', () => {
    const result = parseAuditConversation({
      conversationJSON: JSON.stringify({
        version: 1,
        protocol: 'gateway_snapshot',
        messages: [],
        truncated: true,
      }),
    })

    const wrapper = mount(AuditConversation, {
      props: { result },
    })

    expect(wrapper.get('[data-test="audit-conversation-empty"]').text())
      .toContain('admin.riskControl.conversationNoMessages')
    expect(wrapper.text()).toContain('admin.riskControl.conversationSourceTruncated')
  })
})
