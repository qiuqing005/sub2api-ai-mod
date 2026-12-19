import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'

const {
  updateAccountMock,
  getEligibilityMock,
  updateEligibilityMock,
  showErrorMock,
  authIsSimpleMode
} = vi.hoisted(() => ({
  updateAccountMock: vi.fn(),
  getEligibilityMock: vi.fn(),
  updateEligibilityMock: vi.fn(),
  showErrorMock: vi.fn(),
  authIsSimpleMode: { value: true }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: showErrorMock, showSuccess: vi.fn(), showInfo: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ get isSimpleMode() { return authIsSimpleMode.value } }) }))
vi.mock('@/api/admin/browserIdentity', () => ({
  getBrowserIdentityStatus: vi.fn().mockResolvedValue({ enabled: false, templates: [], stats: {} }),
  setBrowserIdentityEnabled: vi.fn(),
  prepareBrowserIdentity: vi.fn(),
  resetBrowserIdentity: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      getGrokMediaEligibility: getEligibilityMock,
      updateGrokMediaEligibility: updateEligibilityMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false })
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const account = (platform = 'grok', type = 'oauth', extra: Record<string, unknown> = {}) => ({
  id: 12, name: 'Grok', notes: '', platform, type,
  credentials: { expires_at: '2027-01-01T00:00:00Z', token_type: 'Bearer' },
  credentials_status: { has_access_token: true, has_refresh_token: true }, extra,
  proxy_id: null, concurrency: 1, priority: 1, rate_multiplier: 1, status: 'active',
  group_ids: [], expires_at: null, auto_pause_on_expired: false
})

function mountModal(value = account()) {
  return mount(EditAccountModal, {
    props: { show: true, account: value, proxies: [], groups: [] },
    global: { stubs: {
      BaseDialog: BaseDialogStub, Select: true, Icon: true, ProxySelector: true,
      GroupSelector: true, ModelWhitelistSelector: true
    } }
  })
}

async function waitForEligibility(wrapper: ReturnType<typeof mountModal>, id = 12) {
  await vi.waitFor(() => {
    expect(getEligibilityMock).toHaveBeenCalledWith(id)
    expect(wrapper.get('[data-testid="grok-media-eligibility-mode"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.find('[data-testid="grok-media-eligibility-status"]').exists()).toBe(true)
  })
}

describe('EditAccountModal Grok media eligibility', () => {
  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    getEligibilityMock.mockReset()
    updateEligibilityMock.mockReset()
    showErrorMock.mockReset()
    updateAccountMock.mockResolvedValue(account())
    getEligibilityMock.mockResolvedValue({ account_id: 12, mode: 'auto', eligible: false, reason: 'billing_inconclusive' })
    updateEligibilityMock.mockImplementation(async (_id: number, mode: string) => ({
      account_id: 12, mode, eligible: mode === 'enabled', reason: mode === 'enabled' ? 'override_enabled' : 'override_disabled'
    }))
  })

  it('finishes saving the submitted mode without changing or closing the next account', async () => {
    let finish!: (value: ReturnType<typeof account>) => void
    updateAccountMock.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = mountModal()
    await waitForEligibility(wrapper)
    const mode = () => wrapper.get<HTMLSelectElement>('[data-testid="grok-media-eligibility-mode"]')
    await mode().setValue('enabled')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, account: { ...account(), id: 13 } })
    await waitForEligibility(wrapper, 13)
    await mode().setValue('disabled')
    finish(account())
    await flushPromises()
    expect(updateEligibilityMock.mock.calls).toEqual([[12, 'enabled']])
    expect(wrapper.emitted('updated')).toEqual([[expect.objectContaining({
      id: 12, extra: expect.objectContaining({ grok_media_eligible: true })
    })]])
    expect(mode().element.value).toBe('disabled')
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
  })

  it('does not refresh an old eligibility failure into a second dialog or unlock its pending save', async () => {
    let fail!: (error: Error) => void
    updateEligibilityMock.mockReturnValueOnce(new Promise((_, reject) => { fail = reject }))
    const wrapper = mountModal()
    await waitForEligibility(wrapper)
    await wrapper.get('[data-testid="grok-media-eligibility-mode"]').setValue('enabled')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateEligibilityMock).toHaveBeenCalledWith(12, 'enabled')

    const next = { ...account(), id: 13 }
    await wrapper.setProps({ account: next })
    await waitForEligibility(wrapper, 13)
    let finish!: (value: typeof next) => void
    updateAccountMock.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get('form').trigger('submit')
    expect(updateAccountMock).toHaveBeenLastCalledWith(13, expect.anything())
    fail(new Error('old save failed'))
    await flushPromises()
    expect(getEligibilityMock.mock.calls).toEqual([[12], [13]])
    expect(showErrorMock).not.toHaveBeenCalled()
    expect(wrapper.get('[data-tour="account-form-submit"]').attributes('disabled')).toBeDefined()
    expect(wrapper.emitted('close')).toBeUndefined()
    finish(next)
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(updateEligibilityMock).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('shows only for Grok OAuth and fills the current decision', async () => {
    const wrapper = mountModal()
    await waitForEligibility(wrapper)
    expect(wrapper.find('[data-testid="grok-media-eligibility-card"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="grok-media-eligibility-mode"]').element.value).toBe('auto')
    expect(wrapper.get('[data-testid="grok-media-eligibility-status"]').text()).toContain('billing_inconclusive')
    expect(mountModal(account('grok', 'apikey')).find('[data-testid="grok-media-eligibility-card"]').exists()).toBe(false)
    expect(mountModal(account('openai', 'oauth')).find('[data-testid="grok-media-eligibility-card"]').exists()).toBe(false)
  })

  it('updates the dedicated endpoint only when the mode changes', async () => {
    const wrapper = mountModal()
    await waitForEligibility(wrapper)
    await wrapper.get('[data-testid="grok-media-eligibility-mode"]').setValue('enabled')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateEligibilityMock).toHaveBeenCalledWith(12, 'enabled'))
  })

  it('reports partial-save errors when the dedicated endpoint fails', async () => {
    updateEligibilityMock.mockRejectedValueOnce(new Error('eligibility failed'))
    const wrapper = mountModal()
    await waitForEligibility(wrapper)
    await wrapper.get('[data-testid="grok-media-eligibility-mode"]').setValue('disabled')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.grokMediaEligibility.partialSave'))
    expect(getEligibilityMock).toHaveBeenCalledTimes(2)
  })
})
