import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import Settings from '../AccountTLSSettings.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('account-owned TLS settings', () => {
  it('shows the bound owner profile and never offers another account profile', async () => {
    const wrapper = mount(Settings, { props: { enabled: true, profileId: 12, profiles: [
      { id: 12, name: 'account-1-owned', owner_account_id: 1 },
      { id: 13, name: 'account-2-owned', owner_account_id: 2 }
    ] } })
    expect(wrapper.get('[data-testid="account-tls-profile"]').text()).toBe('account-1-owned')
    expect(wrapper.find('select').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('account-2-owned')
    await wrapper.get('[data-testid="account-tls-toggle"]').trigger('click')
    expect(wrapper.emitted('update:enabled')?.[0]).toEqual([false])
    expect(wrapper.emitted('update:profileId')).toBeUndefined()
    wrapper.unmount()
  })

  it('shows automatic creation for legacy shared assignments', () => {
    const wrapper = mount(Settings, { props: { enabled: true, profileId: 7, profiles: [{ id: 7, name: 'shared' }] } })
    expect(wrapper.get('[data-testid="account-tls-profile"]').text()).toContain('autoProfile')
    wrapper.unmount()
  })
})
