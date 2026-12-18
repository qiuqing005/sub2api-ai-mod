import { describe, expect, it } from 'vitest'
import { applyAccountTLSFingerprint, readAccountTLSFingerprint, supportsAccountTLSFingerprint } from '../accountTLS'
import { supportsBrowserIdentity } from '../accountBrowserIdentity'

describe('account TLS configuration', () => {
  it('reads stored TLS settings when older API projections omit the flattened fields', () => {
    expect(readAccountTLSFingerprint({ extra: { enable_tls_fingerprint: true, tls_fingerprint_profile_id: 71 } }))
      .toEqual({ enabled: true, profileId: 71 })
    expect(readAccountTLSFingerprint({ enable_tls_fingerprint: false, extra: { enable_tls_fingerprint: true } }))
      .toEqual({ enabled: false, profileId: null })
    expect(readAccountTLSFingerprint({ extra: { enable_tls_fingerprint: 'true', tls_fingerprint_profile_id: 'bad' } }))
      .toEqual({ enabled: false, profileId: null })
  })

  it.each(['openai', 'anthropic', 'antigravity', 'gemini', 'grok', 'new-provider'])(
    'only allows OAuth credential owners to configure browser and TLS on %s', platform => {
      for (const supports of [supportsAccountTLSFingerprint, supportsBrowserIdentity]) {
        for (const type of ['oauth', 'setup-token']) {
          expect(supports(platform, type)).toBe(true)
          expect(supports(platform, type, 42)).toBe(false)
        }
        for (const type of ['apikey', 'upstream', 'cpr', 'service_account', 'bedrock', '']) {
          expect(supports(platform, type)).toBe(false)
        }
      }
    }
  )

  it('preserves stable assignment and clears only TLS fields', () => {
    const base = { custom: 42, enable_tls_fingerprint: true, tls_fingerprint_profile_id: 7 }
    expect(applyAccountTLSFingerprint(base, { enabled: true, profileId: -1 })).toEqual({
      custom: 42, enable_tls_fingerprint: true, tls_fingerprint_profile_id: -1
    })
    expect(applyAccountTLSFingerprint(base, { enabled: false, profileId: 7 })).toEqual({ custom: 42 })
    expect(applyAccountTLSFingerprint(base, { enabled: true, profileId: null })).toEqual({
      custom: 42, enable_tls_fingerprint: true
    })
    expect(base.tls_fingerprint_profile_id).toBe(7)
    expect(readAccountTLSFingerprint({ enable_tls_fingerprint: true, tls_fingerprint_profile_id: -1 }))
      .toEqual({ enabled: true, profileId: -1 })
    expect(readAccountTLSFingerprint({})).toEqual({ enabled: false, profileId: null })
  })
})
