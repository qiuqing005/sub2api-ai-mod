import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue'
import InflightUsagePanel from '../InflightUsagePanel.vue'

const { get, statsGet, countGet, locale } = vi.hoisted(() => ({
  get: vi.fn(), statsGet: vi.fn(), countGet: vi.fn(), locale: { value: 'en' }
}))
vi.mock('@/api/client', () => ({ apiClient: {
  get: (url: string, options: { params?: { count_only?: boolean } }) => {
    if (url === '/admin/usage/drain-stats') return statsGet(url, options)
    return options.params?.count_only ? countGet(url, options) : get(url, options)
  }
} }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (k: string) => k, locale }) }))
const count = '[data-testid="inflight-count"]'
const toggle = '[data-testid="inflight-toggle"]'
function pending() {
  let resolve!: (data: unknown) => void
  const promise = new Promise(done => { resolve = data => done({ data }) })
  return { promise, resolve }
}
beforeEach(() => {
  locale.value = 'en'
  countGet.mockResolvedValue({ data: { total: 1 } })
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
})
afterEach(() => { vi.useRealTimers(); vi.resetAllMocks(); vi.restoreAllMocks() })
describe('live usage disclosure', () => {
  it('polls only the filtered total while collapsed and uses the page total while expanded', async () => {
    vi.useFakeTimers()
    locale.value = 'zh-CN'
    const filters = { user_id: 8, account_id: 2, api_key_id: 4, group_id: 5, model: 'm', request_type: 'stream' as const, request_id: 'id' }
    countGet.mockResolvedValueOnce({ data: { total: 0 } }).mockResolvedValueOnce({ data: { total: 15 } })
    get.mockResolvedValue({ data: { total: 23, items: [{ request_id: 'id', model: 'm' }], pages: 3 } })
    const w = mount(InflightUsagePanel, { props: { admin: true, filters } })
    try {
      await nextTick()
      expect(w.get(count).text()).toBe('[common.loading]')
      await flushPromises()
      expect(w.get(count).text()).toBe('[无请求]')
      expect(countGet).toHaveBeenCalledWith('/admin/usage/inflight', expect.objectContaining({
        params: { ...filters, page: 1, page_size: 1, count_only: true }
      }))
      await vi.advanceTimersByTimeAsync(1000)
      expect(w.get(count).text()).toBe('[15条请求]')
      expect(get).not.toHaveBeenCalled()
      expect(statsGet).not.toHaveBeenCalled()
      await w.get(toggle).trigger('click')
      await flushPromises()
      expect(w.get(count).text()).toBe('[23条请求]')
      expect(get.mock.lastCall?.[1].params).toEqual({ ...filters, page: 1, page_size: 10, sort_order: 'desc' })
      await vi.advanceTimersByTimeAsync(5000)
      expect(countGet).toHaveBeenCalledTimes(2)
      expect(get).toHaveBeenCalledTimes(2)
      expect(statsGet).toHaveBeenCalledTimes(2)
      await w.get(toggle).trigger('click')
      await flushPromises()
      expect(w.get(count).text()).toBe('[1条请求]')
      expect(countGet).toHaveBeenCalledTimes(3)
      expect(w.find('table').exists()).toBe(false)
    } finally { w.unmount() }
  })
  it('distinguishes unknown, unavailable and malformed totals from a confirmed zero and backs off', async () => {
    vi.useFakeTimers()
    locale.value = 'zh'
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    countGet.mockResolvedValueOnce({ data: { total: 0 } }).mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce({ data: {} }).mockResolvedValueOnce({ data: { total: -1 } })
    const w = mount(InflightUsagePanel)
    try {
      expect(w.get(count).text()).toBe('[未获取]')
      expect(countGet).not.toHaveBeenCalled()
      hidden.mockReturnValue(false)
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(w.get(count).text()).toBe('[无请求]')
      await vi.advanceTimersByTimeAsync(1000)
      expect(w.get(count).text()).toBe('[读取失败]')
      await vi.advanceTimersByTimeAsync(14999)
      expect(countGet).toHaveBeenCalledTimes(2)
      await vi.advanceTimersByTimeAsync(1)
      expect(w.get(count).text()).toBe('[读取失败]')
      await vi.advanceTimersByTimeAsync(15000)
      expect(w.get(count).text()).toBe('[读取失败]')
      await vi.advanceTimersByTimeAsync(15000)
      expect(w.get(count).text()).toBe('[1条请求]')
    } finally { w.unmount() }
  })
  it('never overlaps slow polls and ignores canceled responses across disclosure changes', async () => {
    vi.useFakeTimers()
    const first = pending(), detail = pending(), stats = pending(), latest = pending()
    countGet.mockReturnValueOnce(first.promise).mockReturnValueOnce(latest.promise)
    get.mockReturnValueOnce(detail.promise)
    statsGet.mockReturnValueOnce(stats.promise)
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await vi.advanceTimersByTimeAsync(30000)
      expect(countGet).toHaveBeenCalledTimes(1)
      await w.get(toggle).trigger('click')
      expect(countGet.mock.calls[0][1].signal.aborted).toBe(true)
      await vi.advanceTimersByTimeAsync(30000)
      expect(get).toHaveBeenCalledTimes(1)
      expect(statsGet).toHaveBeenCalledTimes(1)
      await w.get(toggle).trigger('click')
      expect(get.mock.calls[0][1].signal.aborted).toBe(true)
      expect(statsGet.mock.calls[0][1].signal.aborted).toBe(true)
      latest.resolve({ total: 7 })
      await flushPromises()
      first.resolve({ total: 0 })
      detail.resolve({ total: 99, pages: 10, items: [{ request_id: 'old' }] })
      stats.resolve({ active: 99 })
      await flushPromises()
      expect(w.get(count).text()).toBe('[7 requests]')
      await vi.advanceTimersByTimeAsync(1000)
      expect(countGet).toHaveBeenCalledTimes(3)
      expect(get).toHaveBeenCalledTimes(1)
      expect(statsGet).toHaveBeenCalledTimes(1)
    } finally { w.unmount() }
  })
  it('invalidates pending counts once per change of filters or privilege, even if abort is ignored', async () => {
    const admin = pending(), previous = pending(), user = pending()
    countGet.mockReturnValueOnce(admin.promise).mockReturnValueOnce(previous.promise).mockReturnValueOnce(user.promise)
    const w = mount(InflightUsagePanel, { props: { admin: true, filters: { user_id: 8, account_id: 5 } } })
    try {
      await w.setProps({ admin: false, filters: { user_id: 8, account_id: 5, model: 'm' } })
      expect(countGet.mock.calls[0][1].signal.aborted).toBe(true)
      expect(countGet.mock.calls[1][0]).toBe('/usage/inflight')
      expect(countGet.mock.calls[1][1].params).toEqual({ model: 'm', count_only: true, page: 1, page_size: 1 })
      await w.setProps({ filters: { model: 'n' } })
      expect(countGet.mock.calls[1][1].signal.aborted).toBe(true)
      expect(countGet).toHaveBeenCalledTimes(3)
      admin.resolve({ total: 73 })
      previous.resolve({ total: 0 })
      await flushPromises()
      expect(w.get(count).text()).toBe('[common.loading]')
      user.resolve({ total: 1 })
      await flushPromises()
      expect(w.get(count).text()).toBe('[1 request]')
      expect(statsGet).not.toHaveBeenCalled()
    } finally { w.unmount() }
  })
  it('stops on hidden, deactivation and unmount, with one refresh per resumption', async () => {
    vi.useFakeTimers()
    const hidden = vi.spyOn(document, 'hidden', 'get')
    const show = ref(true)
    countGet.mockImplementation(() => pending().promise)
    const w = mount(defineComponent({
      setup: () => () => h(KeepAlive, () => show.value ? h(InflightUsagePanel) : null)
    }))
    try {
      expect(countGet).toHaveBeenCalledTimes(1)
      hidden.mockReturnValue(true)
      document.dispatchEvent(new Event('visibilitychange'))
      expect(countGet.mock.lastCall?.[1].signal.aborted).toBe(true)
      await vi.advanceTimersByTimeAsync(12000)
      hidden.mockReturnValue(false)
      document.dispatchEvent(new Event('visibilitychange'))
      expect(countGet).toHaveBeenCalledTimes(2)
      show.value = false
      await nextTick()
      expect(countGet.mock.lastCall?.[1].signal.aborted).toBe(true)
      document.dispatchEvent(new Event('visibilitychange'))
      await vi.advanceTimersByTimeAsync(12000)
      expect(countGet).toHaveBeenCalledTimes(2)
      show.value = true
      await nextTick()
      expect(countGet).toHaveBeenCalledTimes(3)
    } finally { w.unmount() }
    expect(countGet.mock.lastCall?.[1].signal.aborted).toBe(true)
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(12000)
    expect(countGet).toHaveBeenCalledTimes(3)
  })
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
      await w.get(toggle).trigger('click')
      await vi.advanceTimersByTimeAsync(12000)
      expect(get).toHaveBeenCalledTimes(4)
      expect(countGet).toHaveBeenCalledTimes(1)
      expect(w.get(count).text()).toBe('[23 requests]')
      await w.get(toggle).trigger('click')
      await flushPromises()
      expect(get).toHaveBeenCalledTimes(5)
      await w.findAll('input')[1].setValue(true)
      await vi.advanceTimersByTimeAsync(5000)
      expect(get).toHaveBeenCalledTimes(7)
    } finally { w.unmount() }
  })
  it('recovers a vanished page without a parallel count or duplicate timer', async () => {
    vi.useFakeTimers()
    const item = { request_id: 'live', started_at: new Date().toISOString() }
    get.mockResolvedValue({ data: { total: 120, pages: 2, items: [item] } })
    const w = mount(InflightUsagePanel)
    try {
      await w.get(toggle).trigger('click')
      await flushPromises()
      for (let size = 20; size <= 100; size += 10) {
        await w.get('[data-testid="inflight-more"]').trigger('click')
        await flushPromises()
        expect(get.mock.lastCall?.[1].params.page_size).toBe(size)
      }
      const second = pending()
      get.mockReturnValueOnce(second.promise).mockResolvedValue({ data: { total: 1, pages: 1, items: [item] } })
      await w.get('button[aria-label="common.next"]').trigger('click')
      expect(get.mock.lastCall?.[1].params.page).toBe(2)
      const calls = get.mock.calls.length
      await vi.advanceTimersByTimeAsync(10000)
      expect(get).toHaveBeenCalledTimes(calls)
      second.resolve({ total: 1, pages: 1, items: [] })
      await flushPromises()
      expect(get).toHaveBeenCalledTimes(calls + 1)
      expect(get.mock.lastCall?.[1].params.page).toBe(1)
      expect(w.get(count).text()).toBe('[1 request]')
      expect(w.find('[data-testid="inflight-empty"]').exists()).toBe(false)
      await vi.advanceTimersByTimeAsync(5000)
      expect(get).toHaveBeenCalledTimes(calls + 2)
      expect(countGet).toHaveBeenCalledTimes(1)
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
  it.each([false, true])('loads details only when open and visible, admin=%s', async admin => {
    vi.useFakeTimers()
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [{ request_id: 'id1', account_id: 817, started_at: new Date().toISOString() }], total: 1, pages: 1 } })
    const w = mount(InflightUsagePanel, { props: { admin } })
    try {
      expect(get).not.toHaveBeenCalled()
      expect(countGet).toHaveBeenCalledTimes(1)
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
      expect(countGet).toHaveBeenCalledTimes(14) // Initial, collapse, then one count per second.
    } finally { w.unmount() }
  })
  it('reports an unavailable store separately from zero active requests', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockRejectedValueOnce(new Error('unavailable'))
    const w = mount(InflightUsagePanel)
    try {
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(w.get('[role=status]').text()).toBe('usage.inflight.failed')
      expect(w.get(count).text()).toBe('[Unavailable]')
      expect(w.find('[data-testid="inflight-empty"]').exists()).toBe(false)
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
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    get.mockResolvedValue({ data: { items: [], total: 0, pages: 1 } })
    statsGet.mockImplementation((_url, { signal }) => new Promise((_resolve, reject) => signal.addEventListener('abort', () => reject(new Error('aborted')))))
    const w = mount(InflightUsagePanel, { props: { admin: true } })
    try {
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      const signal = statsGet.mock.lastCall?.[1].signal as AbortSignal
      await vi.advanceTimersByTimeAsync(10000)
      expect(get).toHaveBeenCalledTimes(3)
      expect(statsGet).toHaveBeenCalledTimes(1)
      expect(signal.aborted).toBe(false)
      await w.get('[aria-expanded]').trigger('click'); await flushPromises()
      expect(signal.aborted).toBe(true)
    } finally { w.unmount() }
  })
})
