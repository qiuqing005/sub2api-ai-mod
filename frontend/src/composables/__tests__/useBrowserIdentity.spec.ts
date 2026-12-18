import { effectScope, reactive } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useBrowserIdentity } from '../useBrowserIdentity'
import { getBrowserIdentityStatus, prepareBrowserIdentity } from '@/api/admin/browserIdentity'

vi.mock('@/api/admin/browserIdentity', () => ({
  getBrowserIdentityStatus: vi.fn(), prepareBrowserIdentity: vi.fn()
}))

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(getBrowserIdentityStatus).mockResolvedValue({ enabled: true, templates: [], stats: {} })
  vi.mocked(prepareBrowserIdentity).mockResolvedValue({ browser_preauth_id: 'pa-local' })
})

describe('browser authorization identity', () => {
  it('skips off mode, hidden key settings, shadow accounts and disabled extensions', async () => {
    const scope = effectScope()
    const account = reactive({ platform: 'gemini', type: 'oauth', parent_account_id: null as number | null, enabled: true })
    const identity = scope.run(() => useBrowserIdentity(() => account))!
    expect(await identity.authorize()).toEqual({})
    identity.options.value.mode = 'auto'
    for (const type of ['apikey', 'upstream', 'cpr', 'service_account', 'bedrock']) {
      account.type = type
      expect(await identity.authorize()).toEqual({})
    }
    account.type = 'oauth'
    account.parent_account_id = 42
    expect(await identity.authorize()).toEqual({})
    account.parent_account_id = null
    account.enabled = false
    expect(await identity.authorize()).toEqual({})
    expect(getBrowserIdentityStatus).not.toHaveBeenCalled()
    expect(prepareBrowserIdentity).not.toHaveBeenCalled()
    scope.stop()
  })

  it('invalidates a prepared identity on a change to API key and on return to OAuth', async () => {
    const scope = effectScope()
    const account = reactive({ platform: 'grok', type: 'oauth' })
    const identity = scope.run(() => useBrowserIdentity(() => account))!
    identity.options.value.mode = 'auto'
    await identity.authorize()
    account.type = 'apikey'
    expect(identity.preauth.value).toEqual({})
    expect(await identity.authorize()).toEqual({})
    account.type = 'oauth'
    await identity.authorize()
    expect(prepareBrowserIdentity).toHaveBeenCalledTimes(2)
    scope.stop()
  })

  it('prepares an Antigravity OAuth browser identity when enabled', async () => {
    const scope = effectScope()
    const identity = scope.run(() => useBrowserIdentity(() => ({ platform: 'antigravity', type: 'oauth', target_account_id: 54 })))!
    identity.options.value.mode = 'auto'
    expect(await identity.authorize()).toEqual({ browser_preauth_id: 'pa-local' })
    expect(prepareBrowserIdentity).toHaveBeenCalledWith(expect.objectContaining({ platform: 'antigravity', target_account_id: 54, browser_id_mode: 'auto' }))
    scope.stop()
  })

  it('respects the global switch even when an account is configured', async () => {
    vi.mocked(getBrowserIdentityStatus).mockResolvedValue({ enabled: false, templates: [], stats: {} })
    const scope = effectScope()
    const identity = scope.run(() => useBrowserIdentity(() => ({ platform: 'openai', type: 'oauth' })))!
    identity.options.value.mode = 'auto'
    expect(await identity.authorize()).toEqual({})
    expect(prepareBrowserIdentity).not.toHaveBeenCalled()
    scope.stop()
  })

  it('deduplicates authorization, keeps retries stable and targets the existing account', async () => {
    const scope = effectScope()
    const account = reactive({ platform: 'openai', type: 'oauth', proxy_id: 3, target_account_id: 18 })
    const identity = scope.run(() => useBrowserIdentity(() => account))!
    identity.options.value.mode = 'auto'
    const results = await Promise.all([identity.authorize(), identity.authorize()])
    expect(results).toEqual([{ browser_preauth_id: 'pa-local' }, { browser_preauth_id: 'pa-local' }])
    expect(prepareBrowserIdentity).toHaveBeenCalledTimes(1)
    expect(prepareBrowserIdentity).toHaveBeenCalledWith(expect.objectContaining({ target_account_id: 18, proxy_id: 3, browser_id_mode: 'auto' }))
    await identity.authorize()
    expect(prepareBrowserIdentity).toHaveBeenCalledTimes(1)
    account.proxy_id = 4
    expect(identity.preauth.value).toEqual({})
    await identity.authorize()
    expect(prepareBrowserIdentity).toHaveBeenCalledTimes(2)
    scope.stop()
  })

  it('rejects an authorization response after its account or options changed', async () => {
    let finish!: (value: { browser_preauth_id: string }) => void
    vi.mocked(prepareBrowserIdentity).mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const scope = effectScope()
    const identity = scope.run(() => useBrowserIdentity(() => ({ platform: 'openai', type: 'oauth' })))!
    identity.options.value.mode = 'auto'
    const request = identity.authorize()
    await Promise.resolve()
    identity.options.value.language = 'ja-JP'
    finish({ browser_preauth_id: 'stale' })
    await expect(request).rejects.toThrow('授权配置已变更')
    expect(identity.preauth.value).toEqual({})
    scope.stop()
  })
})
