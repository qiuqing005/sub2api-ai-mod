import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import type { GatewayEnhancements } from '@/api/admin/gatewayEnhancements'
import GatewayEnhancementPanel from '../GatewayEnhancementPanel.vue'

const api = vi.hoisted(() => ({
  ruleHits: vi.fn(), previewRules: vi.fn(), listBindings: vi.fn(), detachBindings: vi.fn()
}))
vi.mock('@/api/admin/gatewayEnhancements', () => api)
vi.mock('@/composables/useStepUp', () => ({ useStepUp: () => ({ run: (fn: () => unknown) => fn() }), isStepUpCancelled: () => false }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<div />' } }))
const wrappers: ReturnType<typeof mount>[] = []
afterEach(() => wrappers.splice(0).forEach(w => w.unmount()))
beforeEach(() => {
  vi.resetAllMocks()
  api.ruleHits.mockResolvedValue({})
  api.previewRules.mockResolvedValue({ body: {}, hits: [] })
  api.listBindings.mockResolvedValue({ items: [{ session: '1234567890abcdef', group_id: 0, account_id: 3, kind: 'openai', ttl_seconds: 55 }], next: '' })
  api.detachBindings.mockResolvedValue({ detached: 1, next: '' })
})
function setup() {
  const model = reactive<GatewayEnhancements>({
    rebind_policy: 'legacy', subagent_affinity: 'legacy', model_rebind: {},
    claude_cache_prefix: false, rules_enabled: false, rules: []
  })
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { common: { confirm: '确认', cancel: '取消' } } } })
  const wrapper = mount(GatewayEnhancementPanel, {
    props: { modelValue: model },
    global: { plugins: [i18n], stubs: {
      BaseDialog: { props: ['show'], template: '<section v-if="show"><slot/><slot name="footer"/></section>' },
      Icon: true
    } }
  })
  wrappers.push(wrapper)
  const click = (label: string) => wrapper.findAll('button').find(btn => btn.text() === label)!.trigger('click')
  return { wrapper, model, click }
}

describe('gateway extensions', () => {
  it('keeps routing opt-in, adds a unique model exception and leaves rules unchanged', async () => {
    const { wrapper, model } = setup()
    expect(api.listBindings).not.toHaveBeenCalled()
    await wrapper.get('#claude-cache-prefix').trigger('click')
    await wrapper.get('[data-testid=session-expand]').trigger('click')
    await wrapper.get('[data-testid=rebind-policy]').setValue('hard')
    await wrapper.get('[data-testid=subagent-affinity]').setValue('parent')
    const pattern = wrapper.get('[placeholder="gpt-*"]')
    await pattern.setValue('gpt-**')
    expect(wrapper.get('[title=添加例外]').attributes('disabled')).toBeDefined()
    await pattern.setValue('gpt-*')
    await wrapper.get('[title=添加例外]').trigger('click')
    expect(model).toMatchObject({ claude_cache_prefix: true, rebind_policy: 'hard', subagent_affinity: 'parent', model_rebind: { 'gpt-*': 'hard' }, rules_enabled: false })
    await pattern.setValue('gpt-*')
    expect(wrapper.get('[title=添加例外]').attributes('disabled')).toBeDefined()
  })

  it('commits only a validated draft and previews without enabling live rules', async () => {
    const { wrapper, model, click } = setup()
    await wrapper.get('[data-testid=rules-expand]').trigger('click')
    await wrapper.get('[data-testid=new-gateway-rule]').trigger('click')
    await click('Grok 兼容搜索工具')
    api.previewRules.mockRejectedValueOnce(new Error('invalid parameter'))
    await wrapper.get('[data-testid=apply-rule]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role=alert]').text()).toBe('invalid parameter')
    expect(model.rules).toHaveLength(0)
    await wrapper.get('[data-testid=apply-rule]').trigger('click')
    await flushPromises()
    expect(model.rules[0]).toMatchObject({ action: 'delete', path: 'tools.*.external_web_access', value: '' })
    await wrapper.get('[data-testid=preview-gateway-rules]').trigger('click')
    await wrapper.get('[data-testid=preview-body]').setValue('{"number":9007199254740993}')
    await wrapper.get('[data-testid=run-preview]').trigger('click')
    expect(api.previewRules).toHaveBeenCalledTimes(2)
    await wrapper.get('[data-testid=preview-body]').setValue('{"model":"grok-a"}')
    await wrapper.get('[data-testid=run-preview]').trigger('click')
    await flushPromises()
    expect(api.previewRules.mock.lastCall?.[0].rules_enabled).toBe(true)
    expect(model.rules_enabled).toBe(false)
  })

  it('requires confirmation and preserves the displayed owner and group, including group zero', async () => {
    const { wrapper, click } = setup()
    await wrapper.get('[data-testid=manage-bindings]').trigger('click')
    await flushPromises()
    await click('解绑')
    expect(api.detachBindings).not.toHaveBeenCalled()
    await click('取消')
    expect(api.detachBindings).not.toHaveBeenCalled()
    await click('解绑')
    await click('确认')
    await flushPromises()
    expect(api.detachBindings).toHaveBeenCalledWith({ scope: 'session', session: '1234567890abcdef', account_id: 3, group_id: 0, cursor: '' })
    expect(api.listBindings).toHaveBeenCalledTimes(2)
  })
})
