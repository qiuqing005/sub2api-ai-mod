import { defineComponent, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { adminExtensionsKey, extensionValues } from '@/composables/useAdminExtensions'
import ReAuthAccountModal from '../ReAuthAccountModal.vue'
import AccountReAuthModal from '@/components/account/ReAuthAccountModal.vue'
import type { Account } from '@/types'

const { post, prepare, apply } = vi.hoisted(() => ({
  post: vi.fn(), prepare: vi.fn(), apply: vi.fn()
}))
vi.mock('@/api/client', () => ({ apiClient: { post } }))
vi.mock('@/api/admin', async () => ({
  adminAPI: { gemini: await import('@/api/admin/gemini'), accounts: { applyOAuthCredentials: apply } }
}))
vi.mock('@/api/admin/browserIdentity', () => ({
  getBrowserIdentityStatus: vi.fn().mockResolvedValue({ enabled: true }),
  prepareBrowserIdentity: prepare
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key })
}))

const Flow = defineComponent({
  emits: ['generate-url'],
  data: () => ({ authCode: ' code ', oauthState: '', projectId: ' project ', inputMethod: 'manual' }),
  methods: { reset: vi.fn() },
  template: '<button class="generate" @click="$emit(\'generate-url\')">Generate</button>'
})

async function startExchange(modal: typeof ReAuthAccountModal | typeof AccountReAuthModal, type: string, enabled = true) {
  const account = {
    id: 71, platform: 'gemini', type: 'oauth', proxy_id: 9,
    credentials: { oauth_type: type, tier_id: 'tier' },
    extra: { browser_id_mode: 'custom', browser_id_template: 'existing', browser_id_lang: 'ja-JP' }
  } as Account
  apply.mockResolvedValue(account)
  const wrapper = mount(modal, {
    props: { show: true, account },
    global: {
      provide: { [adminExtensionsKey]: ref(extensionValues({ browser_identity_enabled: enabled })) },
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true, OAuthAuthorizationFlow: Flow
      }
    }
  })
  await wrapper.get('.generate').trigger('click')
  await flushPromises()
  await wrapper.get('.btn-primary').trigger('click')
  await flushPromises()
  return { wrapper, account }
}

async function reauthorize(modal: typeof ReAuthAccountModal | typeof AccountReAuthModal, type: string, enabled = true) {
  const { wrapper } = await startExchange(modal, type, enabled)
  expect(wrapper.emitted('reauthorized')).toHaveLength(1)
  wrapper.unmount()
}

describe('Gemini reauthorization', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    prepare.mockResolvedValue({ browser_preauth_id: 'new-id' })
    post.mockReset()
      .mockResolvedValueOnce({ data: { auth_url: 'https://example.invalid', session_id: 'session', state: 'state' } })
      .mockResolvedValueOnce({ data: { access_token: 'fixture', project_id: 'project' } })
  })

  it.each([
    ['code_assist', ReAuthAccountModal], ['google_one', ReAuthAccountModal],
    ['ai_studio', ReAuthAccountModal], ['ai_studio', AccountReAuthModal]
  ] as const)('uses one targeted identity for %s through URL, exchange and save (case %#)', async (type, modal) => {
    await reauthorize(modal, type)
    expect(prepare).toHaveBeenCalledTimes(1)
    expect(prepare).toHaveBeenCalledWith({
      platform: 'gemini', proxy_id: 9, target_account_id: 71,
      browser_id_mode: 'custom', browser_id_template: 'existing', browser_id_lang: 'ja-JP'
    })
    const params = { proxy_id: 9, oauth_type: type, tier_id: 'tier', browser_preauth_id: 'new-id' }
    const config = { headers: { 'X-Browser-Preauth': 'new-id' } }
    expect(post.mock.calls).toEqual([
      ['/admin/gemini/oauth/auth-url', { ...params, ...(type === 'code_assist' && { project_id: 'project' }) }, config],
      ['/admin/gemini/oauth/exchange-code', { ...params, session_id: 'session', state: 'state', code: 'code' }, config]
    ])
    expect(apply).toHaveBeenCalledWith(71, {
      type: 'oauth', browser_preauth_id: 'new-id',
      credentials: expect.objectContaining({ access_token: 'fixture', project_id: 'project' })
    })
  })

  it('omits preauth headers and IDs when the extension is disabled, even for a configured account', async () => {
    await reauthorize(ReAuthAccountModal, 'google_one', false)
    expect(prepare).not.toHaveBeenCalled()
    expect(post).toHaveBeenCalledTimes(2)
    for (const [, payload, config] of post.mock.calls) {
      expect(payload).not.toHaveProperty('browser_preauth_id')
      expect(config).toBeUndefined()
    }
    expect(apply.mock.calls[0][1]).not.toHaveProperty('browser_preauth_id')
  })

  it.each([ReAuthAccountModal, AccountReAuthModal])('drops a late code exchange after switching accounts (case %#)', async modal => {
    let finish!: (value: unknown) => void
    const pending = new Promise(resolve => { finish = resolve })
    post.mockReset()
      .mockResolvedValueOnce({ data: { auth_url: 'https://example.invalid', session_id: 'session', state: 'state' } })
      .mockReturnValueOnce(pending)
    const { wrapper, account } = await startExchange(modal, 'ai_studio')
    expect(post).toHaveBeenCalledTimes(2)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, account: { ...account, id: 72 } })
    finish({ data: { access_token: 'previous-account' } })
    await flushPromises()
    expect(apply).not.toHaveBeenCalled()
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
    wrapper.unmount()
  })
})
