import { describe, expect, it } from 'vitest'
import { antigravityIdentityKeys, applyAntigravityIdentity, readAntigravityIdentity } from '../antigravityIdentity'

describe('Antigravity account identity configuration', () => {
  it('defaults off and requires explicit booleans', () => {
    const state = readAntigravityIdentity({ antigravity_session_id_reuse: 'true' })
    expect(Object.values(state)).toEqual([false, false, false, false])
  })

  it('round trips independent switches without losing other account settings', () => {
    const base = { custom: 7, mixed_scheduling: true, enable_tls_fingerprint: true }
    for (const key of antigravityIdentityKeys) {
      const state = readAntigravityIdentity({ [key]: true })
      const saved = applyAntigravityIdentity(base, state)
      expect(saved).toEqual({ ...base, [key]: true })
      expect(readAntigravityIdentity(saved)).toEqual(state)
      expect(applyAntigravityIdentity(saved, readAntigravityIdentity())).toEqual(base)
    }
    expect(base).toEqual({ custom: 7, mixed_scheduling: true, enable_tls_fingerprint: true })
  })
})
