import { describe, expect, it, vi } from 'vitest'
import { adminAPI } from '@/api/admin'
import { supportsBrowserIdentity } from '@/utils/accountBrowserIdentity'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn()
  })
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    antigravity: {
      generateAuthUrl: vi.fn(),
      exchangeCode: vi.fn(),
      refreshAntigravityToken: vi.fn()
    }
  }
}))

import { useAntigravityOAuth } from '@/composables/useAntigravityOAuth'

describe('useAntigravityOAuth.buildCredentials', () => {
  it('falls back to the submitted refresh token when the response omits it', () => {
    const oauth = useAntigravityOAuth()

    const credentials = oauth.buildCredentials(
      {
        access_token: 'access-token',
        expires_at: 1_900_000_000
      },
      'submitted-refresh-token'
    )

    expect(credentials.refresh_token).toBe('submitted-refresh-token')
  })

  it('prefers a new refresh token returned by the response', () => {
    const oauth = useAntigravityOAuth()

    const credentials = oauth.buildCredentials(
      {
        access_token: 'access-token',
        refresh_token: 'rotated-refresh-token',
        expires_at: 1_900_000_000
      },
      'submitted-refresh-token'
    )

    expect(credentials.refresh_token).toBe('rotated-refresh-token')
  })
})

// This builder is shared by OAuth creation, refresh-token import and reauthorization.
describe('Antigravity subscription metadata', () => {
  it.each(['pro', 'ultra', 'free'])('preserves the upstream %s plan when saving credentials', (plan) => {
    const oauth = useAntigravityOAuth()
    const credentials = oauth.buildCredentials({ plan_type: plan })
    expect(credentials.plan_type).toBe(plan)
  })

  it('does not invent a plan when subscription discovery is unavailable', () => {
    const credentials = useAntigravityOAuth().buildCredentials({})
    expect(credentials).not.toHaveProperty('plan_type')
  })
})

describe('Antigravity browser authorization', () => {
  it('carries the browser handover through auth URL, exchange and refresh-token validation', async () => {
    vi.mocked(adminAPI.antigravity.generateAuthUrl).mockResolvedValue({ auth_url: 'https://example.invalid/auth', session_id: 'session', state: 'state' })
    vi.mocked(adminAPI.antigravity.exchangeCode).mockResolvedValue({ access_token: 'fixture' })
    vi.mocked(adminAPI.antigravity.refreshAntigravityToken).mockResolvedValue({ access_token: 'fixture' })
    const preauth = vi.fn().mockResolvedValue({ browser_preauth_id: 'identity-1' })
    const oauth = useAntigravityOAuth(preauth)
    expect(supportsBrowserIdentity('antigravity', 'oauth')).toBe(true)
    expect(supportsBrowserIdentity('antigravity', 'upstream')).toBe(false)
    await oauth.generateAuthUrl(4)
    expect(adminAPI.antigravity.generateAuthUrl).toHaveBeenCalledWith({ proxy_id: 4, browser_preauth_id: 'identity-1' })
    await oauth.exchangeAuthCode({ code: 'code', sessionId: 'session', state: 'state', proxyId: 4 })
    expect(adminAPI.antigravity.exchangeCode).toHaveBeenCalledWith(expect.objectContaining({ browser_preauth_id: 'identity-1' }))
    preauth.mockResolvedValue({ browser_preauth_id: 'identity-2' })
    await oauth.validateRefreshToken('refresh', 4)
    expect(adminAPI.antigravity.refreshAntigravityToken).toHaveBeenCalledWith('refresh', 4, { browser_preauth_id: 'identity-2' })
  })
})
