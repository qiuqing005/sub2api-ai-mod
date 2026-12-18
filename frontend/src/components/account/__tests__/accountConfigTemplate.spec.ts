import { describe, expect, it } from 'vitest'
import { pickTemplate, readTemplates } from '../accountConfigTemplate'
import { accountConfigConflicts } from '../accountConfigConflicts'

describe('account template boundary', () => {
  it('projects nested models and rejects identity, secrets and non-template properties at both boundaries', () => {
    const dirty = {
      name: 'private name', notes: 'private notes', credentials: { api_key: 'private' },
      extra: { browser_id_template: 'private', session: 'private' }, proxy: { password: 'private' },
      browser_id_gen: 5, tls_fingerprint_profile_id: 9, private_key: 'private', codex_user_agent: 'private',
      models: [{ from: 'gpt-5*', to: 'gpt-5.2', token: 'private' }],
      concurrency: 12, priority: 4, load_factor: null, proxy_id: 17, flatten: false, video: 'enabled'
    }
    const expected = { models: [{ from: 'gpt-5*', to: 'gpt-5.2' }], concurrency: 12, priority: 4,
      load_factor: null, proxy_id: 17, flatten: false, video: 'enabled' }
    expect(pickTemplate(dirty)).toEqual(expected)
    expect(readTemplates(JSON.stringify([dirty, null, { password: 'private' }]))).toEqual([expected])
    expect(pickTemplate(dirty, ['load_factor', 'flatten'])).toEqual({ load_factor: null, flatten: false })
  })
  it.each(['sk-fixture', 'https://example.invalid', 'session_id', 'api_key', 'uid@example.invalid',
    '-----BEGIN PRIVATE KEY-----', 'eyJfixture.fixture.fixture', '__proto__', 'browser_id_seed', 'Bearer fixture',
    '3712e1b1-052e-4b35-93bd-0a62d2b14f91', 'ghp_fixture', 'secret', 'gpt-*', 'internal-alias'])('drops unsafe model group %s without clearing models', to => {
    expect(pickTemplate({ models: [{ from: 'gpt-5.2', to: 'gpt-5.2' }, { from: 'gpt-6', to }], priority: 3 })).toEqual({ priority: 3 })
  })
  it('rejects wrong types and duplicate sources without interpreting them as clear commands', () => {
    expect(pickTemplate({
      models: [{ from: 'gpt-5.2', to: 'gpt-5.2' }, { from: 'gpt-5.2', to: 'gpt-6' }],
      proxy_id: '42', priority: 0, load_factor: -1, concurrency: 1.5, flatten: 'false', video: 'custom'
    })).toEqual({})
  })
})

describe('account configuration previews', () => {
  it('distinguishes a known conflict from an unknown bulk target', () => {
    const draft = { scope: 'bulk' as const, openai: true, models: true, mapping: true, passthrough: true }
    const fields = (extra: object) => accountConfigConflicts({ ...draft, ...extra }, true).map(i => i.field)
    expect(fields({})).toEqual(['conditional'])
    expect(fields({ filter: false })).toEqual(['filter'])
    expect(fields({ filter: true })).toEqual(['mapping'])
    expect(fields({ passthrough: false, compactOff: true, compactMapping: true, textDisabled: true })).toEqual(['compact', 'responses'])
  })
  it('keeps explicit compression opt-out separate from full mode', () => {
    const draft = { scope: 'edit' as const, openai: true, models: false, mapping: false, experimental: true }
    expect(accountConfigConflicts({ ...draft, codexMode: 'device' }, false)).toEqual([])
    expect(accountConfigConflicts({ ...draft, codexMode: 'device', compression: false }, false)[0].field).toBe('compression')
    expect(accountConfigConflicts({ ...draft, codexMode: 'full' }, true)[0].text).toContain('不包含 device')
  })
})
