import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import UsageInspectionDialog from '../UsageInspectionDialog.vue'

const { cacheDiagnosis, recentPeers, usageConnection } = vi.hoisted(() => ({
  cacheDiagnosis: vi.fn(), recentPeers: vi.fn(), usageConnection: vi.fn()
}))
vi.mock('@/api/admin/usage', () => ({ cacheDiagnosis, recentPeers, usageConnection }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } })
}))
afterEach(() => vi.resetAllMocks())

const mountDialog = () => mount(UsageInspectionDialog, {
  props: { row: { id: 123, model: 'test', request_id: 'request' } as never, initialTab: 'timing' },
  global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
})

const anchor = { id: 321, model: 'm', request_id: 'client:r', created_at: '2026-12-18T00:00:00Z',
  input_tokens: 1000, cache_creation_tokens: 0, cache_read_tokens: 9000, output_tokens: 10,
  first_token_ms: 42, duration_ms: 2000, retry_count: 0, actual_cost: 99 }
function report(order: string[], fields: string[]) {
  return mount(UsageInspectionDialog, {
    props: { row: anchor as never, initialTab: 'timing', embedded: true, display: { order, fields } },
    global: { stubs: { BaseDialog: { template: '<div role="dialog"><slot/></div>' } } }
  })
}

describe('embedded report', () => {
  it('uses only selected modules and fields, without fetching detail for row values', async () => {
    const w = report(['payment', 'cache', 'request', 'focus'], ['cost', 'cacheTokens', 'rate', 'outputTime'])
    try {
      await flushPromises()
      expect(w.find('[role="dialog"]').exists()).toBe(false)
      expect(w.findAll('section').map(s => s.attributes('data-module'))).toEqual(['payment', 'cache', 'focus'])
      expect(w.findAll('[data-field]').map(s => s.attributes('data-field'))).toEqual(['cost', 'cacheTokens', 'rate'])
      expect(w.text()).toContain('90.0%')
      expect(usageConnection).not.toHaveBeenCalled()
      expect(cacheDiagnosis).not.toHaveBeenCalled()
      expect(recentPeers).not.toHaveBeenCalled()
    } finally { w.unmount() }
  })

  it('cancels each data source independently and ignores late results even when the transport ignores abort', async () => {
    let resolveOld!: (value: unknown) => void
    usageConnection.mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
      .mockResolvedValueOnce({ connection: { first_visible_ms: 0 } })
    cacheDiagnosis.mockImplementation(() => new Promise(() => {}))
    const w = report(['cache', 'focus'], ['first', 'trend'])
    try {
      const firstSignal = usageConnection.mock.calls[0][1]
      const cacheSignal = cacheDiagnosis.mock.calls[0][1]
      await w.setProps({ display: { order: ['focus', 'cache'], fields: ['trend', 'first'] } })
      expect(usageConnection).toHaveBeenCalledTimes(1)
      expect(cacheDiagnosis).toHaveBeenCalledTimes(1)
      await w.setProps({ display: { order: ['focus', 'cache'], fields: ['first', 'cacheTokens'] } })
      expect(cacheSignal.aborted).toBe(true)
      expect(firstSignal.aborted).toBe(false)
      await w.setProps({ row: { ...anchor, id: 322 } as never })
      expect(firstSignal.aborted).toBe(true)
      resolveOld({ connection: { first_visible_ms: 999 } })
      await flushPromises()
      expect(w.get('[data-field=first] dd').text()).toBe('0ms')
      expect(w.text()).not.toContain('999ms')
    } finally { w.unmount() }
    expect(usageConnection.mock.lastCall?.[1].aborted).toBe(true)
  })

  it('positions overlapping phases from measured offsets and keeps hidden gaps on both scales', async () => {
    usageConnection.mockResolvedValue({
      started_at: anchor.created_at, finished_at: '2026-12-18T00:00:02Z',
      connection: { first_visible_ms: 1000, first_attempt_ms: 200, last_attempt_ms: 500, headers_ms: 850, attempts: 2,
        stages: [
          { kind: 'receive', start_ms: 0, end_ms: 200 },
          { kind: 'connect', start_ms: 500, end_ms: 700, attempt: 2 },
          { kind: 'tcp', start_ms: 550, end_ms: 600, attempt: 2 },
          { kind: 'tcp', start_ms: 570, end_ms: 660, attempt: 2 }
        ] }
    })
    const w = report(['timing'], ['connect', 'net', 'wait', 'outputTime', 'retryTime'])
    try {
      await flushPromises()
      expect(w.find('[data-track=upload]').exists()).toBe(false)
      const bar = () => w.get('[data-track=connect] [style]').attributes('style')
      expect(bar()).toMatch(/left: 50%; width: 20%/)
      expect(w.findAll('[data-track=net] [style]').map(b => (b.element as HTMLElement).style.left)).toEqual(['55%', '57%'])
      expect(w.text()).toContain('300ms')
      expect(w.text()).toContain('150ms')
      expect(w.find('[data-track=outputTime]').exists()).toBe(false)
      await w.get('[data-mode=full]').trigger('click')
      expect(bar()).toMatch(/left: 25%; width: 10%/)
      expect(w.get('[data-track=outputTime]').text()).toContain('1.00s')
      expect(usageConnection).toHaveBeenCalledTimes(1)
    } finally { w.unmount() }
  })

  it('keeps missing gateway TTFT distinct from a local token time and never infers reuse from zero', async () => {
    usageConnection.mockResolvedValue({ connection: { stages: [
      { kind: 'connect', attempt: 1, start_ms: 3, end_ms: 3 },
      { kind: 'connect', attempt: 2, start_ms: 50, end_ms: 55, reused: true }
    ] } })
    const w = report(['focus', 'timing'], ['first', 'connect', 'outputTime'])
    try {
      await flushPromises()
      expect(w.text()).not.toContain('42ms')
      expect(w.find('[data-mode=first]').exists()).toBe(false)
      const [first, last] = w.findAll('[data-track=connect]')
      expect(first.text()).toContain('0ms')
      expect(first.text()).not.toContain('Reused')
      expect(last.text()).toContain('Reused')
      expect(w.get('[data-track=outputTime]').text()).toContain('Not recorded')
      await w.setProps({ display: { order: ['timing'], fields: ['net'] } })
      expect(w.text()).toContain('Reused')
      expect(w.find('[data-track=connect]').exists()).toBe(false)
    } finally { w.unmount() }
  })

  it('matches account observations by attempt index without copying the last account into a gap', async () => {
    usageConnection.mockResolvedValue({ connection: {
      attempts: 3, attempt_accounts: { 1: 31, 3: 42 }, last_first_ms: 80,
      retry_attempts: [{ status: 429, elapsed_ms: 10 }, { status: 503, elapsed_ms: 12 }, { status: 200, elapsed_ms: 24 }]
    } })
    const w = report(['attempts'], ['attempts', 'route'])
    try {
      await flushPromises()
      const rows = w.findAll('li')
      expect(rows[0].text()).toContain('#31')
      expect(rows[1].text()).toContain('Account not recorded')
      expect(rows[2].text()).toContain('#42')
      expect(w.text()).not.toContain('Account switched')
      expect(w.text()).toContain('80ms')
    } finally { w.unmount() }
  })

  it('renders only measured identity enums on the last attempt and keeps actual zero savings', async () => {
    usageConnection.mockResolvedValueOnce({ connection: {
      identity: { transport: 'compact', profile: 'account_tls', session: 'missing_session', codex_mode: 'off', compression: 'none' },
      transport: { raw_bytes: 2000, wire_bytes: 2000, segmented: false }
    } }).mockResolvedValueOnce({ connection: {} })
    const w = report(['transport'], ['encoding', 'saved', 'seg'])
    try {
      await flushPromises()
      const identity = w.get('[data-testid=usage-identity]').text()
      for (const value of ['Observed on the last attempt', 'Compact', 'Account TLS', 'Missing session', 'Off']) expect(identity).toContain(value)
      expect(w.get('[data-field=encoding]').text()).toContain('None')
      expect(w.get('[data-field=saved]').text()).toContain('0.0%')
      expect(w.get('[data-field=seg]').text()).toContain('Not used')
      await w.setProps({ row: { ...anchor, id: 322 } as never })
      await flushPromises()
      expect(w.find('[data-testid=usage-identity]').exists()).toBe(false)
      expect(w.text()).not.toContain('0.0%')
    } finally { w.unmount() }
  })

  it.each([
    ['submitted', undefined, 'Submitted for billing', 'Pending verification'],
    ['rejected', undefined, 'Rejected', 'Pending verification'],
    ['timed_out', { status: 'partial', balance_usd: '0.00000001', subscription_usd: '0' }, 'Timed out', 'Partially charged'],
    ['submitted', { status: 'unbilled', balance_usd: '0', subscription_usd: '0' }, 'Submitted for billing', 'Unbilled'],
    ['submitted', { status: 'full', balance_usd: '0', subscription_usd: '1.00' }, 'Submitted for billing', 'Fully charged']
  ])('separates drain %s and receipt %j', async (drain, settlement, status, billed) => {
    usageConnection.mockResolvedValue({ connection: { drain }, settlement })
    const w = report(['payment'], ['drain', 'settled'])
    try {
      await flushPromises()
      expect(w.get('[data-field=drain]').text()).toContain(status)
      expect(w.get('[data-field=settled]').text()).toContain(billed)
      expect(w.text()).not.toContain('$99')
      if (settlement) expect(w.text()).toContain(`$${settlement.balance_usd}`)
      else expect(w.text()).not.toContain('$')
    } finally { w.unmount() }
  })

  it('keeps trend and change visibility separate and compares actual reads', async () => {
    cacheDiagnosis.mockResolvedValue({ status: 'compared', change: 'context_dilution', drop_pp: 45, signals: ['compaction'],
      trend: [{ created_at: anchor.created_at, read: 9000, total: 10000, miss: 1000, rate: 90 },
        { created_at: anchor.created_at, read: 9000, total: 20000, miss: 11000, rate: 45 }] })
    const w = report(['cache'], ['trend'])
    try {
      await flushPromises()
      expect(w.findAll('tbody tr')).toHaveLength(2)
      expect(w.text()).toContain('45%')
      expect(w.text()).not.toContain('diluting')
      await w.setProps({ display: { order: ['cache'], fields: ['delta'] } })
      expect(w.find('table').exists()).toBe(false)
      expect(w.text()).toContain('diluting')
      expect(w.text()).toContain('Context compaction')
      expect(cacheDiagnosis).toHaveBeenCalledTimes(1)
    } finally { w.unmount() }
  })
})

describe('cache diagnosis', () => {
  it('loads on demand, preserves zero values and labels signals as suspicious', async () => {
    usageConnection.mockResolvedValue({})
    cacheDiagnosis.mockResolvedValue({ status: 'compared', current_rate: 0, previous_rate: 80, drop_pp: 80, signals: ['account_changed', 'retried'], estimated_extra_cost: 0 })
    const w = mountDialog()
    try {
      await flushPromises()
      expect(cacheDiagnosis).not.toHaveBeenCalled()
      await w.findAll('nav button')[2].trigger('click'); await flushPromises()
      expect(cacheDiagnosis).toHaveBeenCalledWith(123, expect.any(AbortSignal))
      const text = w.get('[data-testid="cache-diagnosis"]').text()
      expect(text).toContain('Current hit rate0%')
      expect(text).toContain('Estimated extra cost$0')
      expect(text).toContain('not confirmed causes')
      expect(text).toContain('Account changed')
      expect(text).toContain('Request retried')
    } finally { w.unmount() }
  })
  it('shows the comparison window and rounds rates and signed differences to at most two decimals', async () => {
    usageConnection.mockResolvedValue({})
    cacheDiagnosis.mockResolvedValue({
      status: 'compared', current_rate: 64.56692913385827, previous_rate: 12.5, drop_pp: -52.06692913385827, signals: []
    })
    const w = mountDialog()
    try {
      await w.findAll('nav button')[2].trigger('click'); await flushPromises()
      const diagnosis = w.get('[data-testid="cache-diagnosis"]')
      expect(diagnosis.get('[role="status"]').text()).toMatch(/most recent comparable request.*same session.*preceding 24 hours/)
      expect(diagnosis.findAll('dd').map(dd => dd.text())).toEqual(['64.57%', '12.5%', '-52.07 pp'])
    } finally { w.unmount() }
  })
  it.each(['no_session', 'no_history', 'unavailable'])('shows %s without inventing values', async status => {
    usageConnection.mockResolvedValue({})
    cacheDiagnosis.mockResolvedValue({ status, signals: [] })
    const w = mountDialog()
    try {
      await w.findAll('nav button')[2].trigger('click'); await flushPromises()
      const text = w.get('[data-testid="cache-diagnosis"]').text()
      if (status === 'no_history') expect(text).toMatch(/No comparable request.*same session.*preceding 24 hours/)
      expect(text).not.toContain('Estimated extra cost')
      expect(text).not.toContain('hit rate')
      expect(text.length).toBeGreaterThan(0)
    } finally { w.unmount() }
  })
  it('retries failures and aborts a stale diagnostic on tab change', async () => {
    usageConnection.mockResolvedValue({})
    cacheDiagnosis.mockRejectedValueOnce(new Error('offline')).mockImplementationOnce((_id, signal) => new Promise((_resolve, reject) => signal.addEventListener('abort', () => reject(new Error('aborted')))))
    const w = mountDialog()
    try {
      await w.findAll('nav button')[2].trigger('click'); await flushPromises()
      expect(w.text()).toContain('Could not load details')
      await w.get('[role="status"] button').trigger('click'); await flushPromises()
      const signal = cacheDiagnosis.mock.lastCall?.[1] as AbortSignal
      await w.findAll('nav button')[0].trigger('click'); await flushPromises()
      expect(signal.aborted).toBe(true)
    } finally { w.unmount() }
  })
})
