import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PerformanceRow } from '@/api/admin/accountPerformance'
import AccountPerformance from '../AccountPerformance.vue'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh-CN' }, t: (key: string) => key }) }))

function row(id: number, overrides: Partial<PerformanceRow> = {}): PerformanceRow {
  return {
    id, name: `account-${id}`, model: 'm', effective_model: 'v1', samples: 20, requests: 25,
    p50: 200, p95: 550, p99: 800, tps: 13, tps_samples: 24, cache: 55, cache_samples: 25,
    retries: 2, retry_rate: 8, streams: 20, interruptions: 1, interrupt_rate: 5, upstream_errors: 1,
    ...overrides
  }
}

function mountReport(inspection = false) {
  return mount(AccountPerformance, {
    props: { inspection },
    global: { stubs: {
      Icon: true,
      BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' }
    } }
  })
}

describe('AccountPerformance', () => {
  beforeEach(() => get.mockReset())

  it('uses 24h and limits comparisons to exact requested and effective models, per metric', async () => {
    const rows = [
      row(1), row(2, { p95: 4000, samples: 19, streams: 1, interrupt_rate: 100 }),
      row(3, { model: 'm-v2' }), row(4, { effective_model: 'v2' }), row(5, { effective_model: null })
    ]
    get.mockResolvedValue({ data: { rows } })
    const view = mountReport()
    await view.get('button').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledWith('/admin/usage/account-performance', expect.objectContaining({
      params: expect.objectContaining({ minutes: 1440, model: '' })
    }))
    const first = view.get('tbody tr')
    expect(first.text()).toContain('account-1')
    expect(first.text()).toContain('8.0%')
    expect(first.text()).toContain('1/20')
    expect(first.get('button').attributes('disabled')).toBeDefined()
    await first.findAll('button')[1].trigger('click')
    await flushPromises()
    expect(get.mock.lastCall?.[1].params.model).toBe('m')
    const compared = view.findAll('tbody tr')
    expect(compared).toHaveLength(2)
    expect(compared[1].text()).toContain('account-2')
    expect(compared[1].text()).toContain('样本不足')
    expect(compared[1].text()).not.toContain('4.00s')
    expect(compared[1].text()).not.toContain('100.0%')
    expect(compared[1].text()).toContain('55.0%')
    view.unmount()
  })

  it('distinguishes missing evidence from zero and retains the authorized slow sample drilldown', async () => {
    get.mockResolvedValueOnce({ data: { rows: [row(1, {
      streams: 0, interruptions: 0, interrupt_rate: null, retry_rate: 0, retries: 0
    })] } }).mockResolvedValueOnce({ data: { slow: [{ id: 777, created_at: '2026-12-01T00:00:00Z', first_ms: 500 }] } })
    const view = mountReport(true)
    await view.get('button').trigger('click')
    await flushPromises()
    const cells = view.findAll('tbody tr td')
    expect(cells[5].text()).toContain('0.0%')
    expect(cells[6].text()).not.toContain('%')
    await view.get('tbody button').trigger('click')
    await flushPromises()
    expect(get.mock.lastCall?.[1].params).toEqual({ minutes: 1440, model: 'm', account_id: 1 })
    expect(view.text()).toContain('#777')
    view.unmount()
  })

  it('rejects a late result after changing the window', async () => {
    let resolve!: (v: unknown) => void
    get.mockReturnValueOnce(new Promise(done => { resolve = done }))
      .mockResolvedValueOnce({ data: { rows: [row(2)] } })
    const view = mountReport()
    await view.get('button').trigger('click')
    await view.get('button[aria-pressed="false"]').trigger('click')
    await flushPromises()
    expect(get.mock.calls[0][1].signal.aborted).toBe(true)
    resolve({ data: { rows: [row(1)] } })
    await flushPromises()
    expect(view.text()).toContain('account-2')
    expect(view.text()).not.toContain('account-1')
    view.unmount()
  })
})
