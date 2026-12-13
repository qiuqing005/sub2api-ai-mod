import { describe, expect, it } from 'vitest'
import { cprOutboundProxy } from '../cprAccount'

describe('cprOutboundProxy', () => {
  it.each([null, undefined, {}, { extra: {} }, { extra: { cpr_outbound_proxy: 123 } }])(
    'returns no proxy for missing or invalid values',
    account => expect(cprOutboundProxy(account)).toBe('')
  )

  it.each([
    [' socks5://alice:p%40ss@host.test:1080 ', 'socks5://host.test:1080'],
    ['https://user:pass@[::1]:8443', 'https://[::1]:8443'],
    ['http://host.test:3128', 'http://host.test:3128'],
  ])('never exposes credentials for %s', (raw, expected) => {
    expect(cprOutboundProxy({ extra: { cpr_outbound_proxy: raw } })).toBe(expected)
  })
})
