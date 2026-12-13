import { describe, expect, it } from 'vitest'
import { applyAccountTLSFingerprint, readAccountTLSFingerprint, supportsAccountTLSFingerprint } from '../accountTLS'

describe('account TLS configuration', () => {
  it('reads stored TLS settings when older API projections omit the flattened fields', () => {
    expect(readAccountTLSFingerprint({ extra: { enable_tls_fingerprint: true, tls_fingerprint_profile_id: 71 } }))
      .toEqual({ enabled: true, profileId: 71 })
    expect(readAccountTLSFingerprint({ enable_tls_fingerprint: false, extra: { enable_tls_fingerprint: true } }))
      .toEqual({ enabled: false, profileId: null })
    expect(readAccountTLSFingerprint({ extra: { enable_tls_fingerprint: 'true', tls_fingerprint_profile_id: 'bad' } }))
      .toEqual({ enabled: false, profileId: null })
  })

  it('supports OpenAI and Anthropic OAuth without enabling other platforms', () => {
    for (const type of ['oauth', 'apikey', 'setup-token']) {
      expect(supportsAccountTLSFingerprint('openai', type)).toBe(true)
    }
    expect(supportsAccountTLSFingerprint('anthropic', 'oauth')).toBe(true)
    expect(supportsAccountTLSFingerprint('anthropic', 'setup-token')).toBe(true)
    expect(supportsAccountTLSFingerprint('anthropic', 'apikey')).toBe(false)
    expect(supportsAccountTLSFingerprint('gemini', 'oauth')).toBe(false)
    expect(supportsAccountTLSFingerprint('antigravity', 'oauth')).toBe(true)
    expect(supportsAccountTLSFingerprint('antigravity', 'upstream')).toBe(false)
    expect(supportsAccountTLSFingerprint('antigravity', 'apikey')).toBe(false)
    expect(supportsAccountTLSFingerprint('grok', 'oauth')).toBe(false)
  })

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
