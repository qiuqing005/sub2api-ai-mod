import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import PlatformTypeBadge from '../PlatformTypeBadge.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('Anthropic subscription in the existing platform badge', () => {
  it.each([['MAX_20X', 'Max 20x'], ['MAX_5X', 'Max 5x'], ['PRO', 'Pro']])('formats %s in the same paid-plan row', (tier, label) => {
    const wrapper = mount(PlatformTypeBadge, { props: {
      platform: 'anthropic', type: 'oauth', planType: tier, subscriptionExpiresAt: '2099-12-01T00:00:00Z'
    } })
    expect(wrapper.text()).toContain(label)
    expect(wrapper.text()).toContain('2099-12-01')
    expect(wrapper.findAll('.inline-flex.items-center.overflow-hidden.rounded-md')).toHaveLength(2)
    wrapper.unmount()
  })
})
