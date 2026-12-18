import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import InflightUsagePanel from '../InflightUsagePanel.vue'

const { get, statsGet } = vi.hoisted(() => ({ get: vi.fn(), statsGet: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get: (url: string, ...args: unknown[]) => url === '/admin/usage/drain-stats' ? statsGet(url, ...args) : get(url, ...args) } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (k: string) => k, locale: { value: 'en' } }) }))
afterEach(() => { vi.useRealTimers(); vi.resetAllMocks(); vi.restoreAllMocks() })
describe('live usage disclosure', () => {
  it('uses the server snapshot clock, marks old heartbeats stale, then removes finished requests', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.setSystemTime(new Date('2026-12-18T02:00:00Z'))
    const item = { request_id: 'q', model: 'queued-model', stage: 'queue', started_at: '2026-12-18T00:00:00Z',
      stage_started_at: '2026-12-18T00:00:04Z', updated_at: '2026-12-18T00:00:07Z', snapshot_at: '2026-12-18T00:00:08Z' }
    get.mockResolvedValueOnce({ data: { items: [item], total: 1, pages: 1 } })
      .mockResolvedValueOnce({ data: { items: [{ ...item, snapshot_at: '2026-12-18T00:00:28Z' }], total: 1, pages: 1 } })
      .mockResolvedValueOnce({ data: { items: [], total: 0, pages: 0 } })
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await w.get('[data-testid="inflight-toggle"]').trigger('click')
      await flushPromises()
      expect(w.text()).toContain('Queued · 4.00 s')
      await vi.advanceTimersByTimeAsync(5000)
      expect(w.text()).toContain('Queued · 3.00 s · Stale snapshot')
      await vi.advanceTimersByTimeAsync(5000)
      expect(w.text()).not.toContain('queued-model')
      expect(w.find('[data-testid="inflight-empty"]').exists()).toBe(true)
    } finally { w.unmount() }
  })
  it('filters a single live snapshot, expands the window and cancels stale polling', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [{ request_id: 'live', model: 'm', started_at: new Date().toISOString() }], total: 23, pages: 3 } })
    const w = mount(InflightUsagePanel, { props: { filters: { model: 'm', account_id: 99, user_id: 8, has_retries: false } } })
    try {
      await w.get('[data-testid="inflight-toggle"]').trigger('click')
      await flushPromises()
      expect(get.mock.calls[0][1].params).toEqual({ page: 1, page_size: 10, model: 'm', sort_order: 'desc' })
      await w.get('[data-testid="inflight-more"]').trigger('click')
      await flushPromises()
      expect(get.mock.lastCall?.[1].params.page_size).toBe(20)
      await w.findAll('input')[0].setValue(true)
      await flushPromises()
      expect(get.mock.lastCall?.[1].params.sort_order).toBe('asc')
      await w.setProps({ filters: { api_key_id: 4 } })
      await flushPromises()
      expect(get.mock.lastCall?.[1].params).toEqual({ api_key_id: 4, page: 1, page_size: 10, sort_order: 'asc' })
      await w.findAll('input')[1].setValue(false)
      await vi.advanceTimersByTimeAsync(12000)
      expect(get).toHaveBeenCalledTimes(4)
    } finally { w.unmount() }
  })
  it('does not refetch forever when an empty response has zero pages', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValueOnce({ data: { items: [], total: 0, pages: 0 } })
    const w = mount(InflightUsagePanel)
    try {
      await w.get('[data-testid="inflight-toggle"]').trigger('click')
      await flushPromises()
      expect(get).toHaveBeenCalledTimes(1)
      expect(w.find('[data-testid="inflight-empty"]').exists()).toBe(true)
    } finally { w.unmount() }
  })
  it('keeps the expanded row with its user when two requests share an ID', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    const rows = [11, 12].map(user_id => ({ user_id, request_id: 'client-id', model: `model-${user_id}`, started_at: new Date().toISOString() }))
    get.mockResolvedValueOnce({ data: { items: rows, total: 2, pages: 1 } })
    get.mockResolvedValueOnce({ data: { items: [...rows].reverse(), total: 2, pages: 1 } })
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await w.get('[aria-expanded]').trigger('click')
      await flushPromises()
      w.findAll('details')[0].element.open = true
      await w.get('button[aria-label="common.refresh"]').trigger('click')
      await flushPromises()
      const reordered = w.findAll('details')
      expect(reordered[1].text()).toContain('model-11')
      expect(reordered.map(row => row.element.open)).toEqual([false, true])
    } finally { w.unmount() }
  })
  it.each([false, true])('loads only when open and visible, admin=%s', async admin => {
    vi.useFakeTimers()
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [{ request_id: 'id1', account_id: 817, started_at: new Date().toISOString() }], total: 1, pages: 1 } })
    const w = mount(InflightUsagePanel, { props: { admin } })
    try {
      expect(get).not.toHaveBeenCalled()
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(get).toHaveBeenCalledWith(admin ? '/admin/usage/inflight' : '/usage/inflight', expect.anything())
      expect(w.text()).toContain('id1')
      expect(w.text().includes('817')).toBe(admin)
      expect(w.text()).toContain('usage.inflight.unknown')
      hidden.mockReturnValue(true); document.dispatchEvent(new Event('visibilitychange'))
      await vi.advanceTimersByTimeAsync(12000)
      expect(get).toHaveBeenCalledTimes(1)
      hidden.mockReturnValue(false); document.dispatchEvent(new Event('visibilitychange')); await flushPromises()
      expect(get).toHaveBeenCalledTimes(2)
      await w.get('[aria-expanded]').trigger('click')
      await vi.advanceTimersByTimeAsync(12000)
      expect(get).toHaveBeenCalledTimes(2)
    } finally { w.unmount() }
  })
  it('reports an unavailable store separately from zero active requests', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockRejectedValueOnce(new Error('unavailable'))
    const w = mount(InflightUsagePanel)
    try {
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(w.get('[role=status]').text()).toBe('usage.inflight.failed')
    } finally { w.unmount() }
  })
  it('polls instance stats only for an open visible admin panel and marks disconnected rows', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-18T00:00:20Z'))
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [{ request_id: 'r', model: 'm', started_at: '2026-12-18T00:00:00Z', disconnected_at: '2026-12-18T00:00:10Z' }], total: 1, pages: 1 } })
    statsGet.mockResolvedValue({ data: { active: 1, completed: 2, unbilled: 3, timed_out: 4, rejected: 5, timeout_seconds: 30, max_concurrent: 0 } })
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      expect(statsGet).not.toHaveBeenCalled()
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(statsGet).toHaveBeenCalledTimes(1)
      expect(w.get('[data-testid="drain-stats"]').text()).toContain('Entered billing 2')
      expect(w.text()).toContain('Disconnected')
      expect(w.text()).toContain('10 s')
      await vi.advanceTimersByTimeAsync(5000); await flushPromises()
      expect(statsGet).toHaveBeenCalledTimes(2)
      await w.get('[aria-expanded]').trigger('click')
      await vi.advanceTimersByTimeAsync(6000)
      expect(statsGet).toHaveBeenCalledTimes(2)
    } finally { w.unmount() }
  })
  it('leaves the original panel functional when stats fail and never requests stats for a user', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [{ request_id: 'r', model: 'm', started_at: new Date().toISOString(), disconnected_at: new Date().toISOString() }], total: 1, pages: 1 } })
    statsGet.mockRejectedValue(new Error('disabled'))
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(w.text()).toContain('r')
      expect(w.find('[data-testid="drain-stats"]').exists()).toBe(false)
      await w.setProps({ admin: false }); await flushPromises()
      expect(w.text()).not.toContain('Disconnected')
      expect(statsGet).toHaveBeenCalledTimes(1)
    } finally { w.unmount() }
  })
  it('aborts a pending stats request when the panel closes after the rows have loaded', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [], total: 0, pages: 1 } })
    statsGet.mockImplementation((_url, { signal }) => new Promise((_resolve, reject) => signal.addEventListener('abort', () => reject(new Error('aborted')))))
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      const signal = statsGet.mock.lastCall?.[1].signal as AbortSignal
      expect(signal.aborted).toBe(false)
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(signal.aborted).toBe(true)
    } finally { w.unmount() }
  })
})
