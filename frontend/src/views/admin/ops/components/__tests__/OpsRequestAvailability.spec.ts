import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { OpsErrorLog } from '@/api/admin/ops'
import OpsErrorDetailModal from '../OpsErrorDetailModal.vue'
import OpsErrorLogTable from '../OpsErrorLogTable.vue'
import OpsRequestAvailability from '../OpsRequestAvailability.vue'

const mocks = vi.hoisted(() => ({
  getRequestErrorDetail: vi.fn(),
  locale: { value: 'zh' }
}))
vi.mock('@/api/admin/ops', () => ({ default: {}, opsAPI: { getRequestErrorDetail: mocks.getRequestErrorDetail } }))
vi.mock('@/stores', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, locale: mocks.locale })
}))

const row = { id: 9, status_code: 503, phase: 'routing', message: 'Service temporarily unavailable', created_at: '2026-12-18T01:02:00Z' } as OpsErrorLog
const snapshot = {
  observed_at: row.created_at, configured: 5, model_supported: 4, rate_limited: 2, overloaded: 2,
  earliest_recovery_at: '2026-12-18T03:02:00Z'
}
const selector = '[data-testid=request-availability]'
const response = {
  ...row,
  account_availability: {
    snapshot,
    selection: { pool: 2, filtered: [{ reason: 'quota_auto_pause_7d', count: 1 }, { reason: 'runtime_blocked', count: 1 }] }
  }
}

describe('single request availability', () => {
  beforeEach(() => {
    mocks.getRequestErrorDetail.mockReset()
    mocks.locale.value = 'zh'
  })

  it('loads only the selected routing 503, with separate scheduling and configured counts', async () => {
    mocks.getRequestErrorDetail.mockResolvedValue(response)
    const wrapper = mount(OpsErrorLogTable, {
      props: { rows: [row, { ...row, id: 10, status_code: 429 }, { ...row, id: 11, phase: 'upstream' }],
        total: 3, loading: false, page: 1, pageSize: 20, display: ['status', 'reason'] },
      global: { stubs: { Pagination: true, IpGeoBatchToolbar: true } }
    })
    expect(mocks.getRequestErrorDetail).not.toHaveBeenCalled()
    await wrapper.get('[data-row]').trigger('click')
    await flushPromises()
    const report = wrapper.get(`.usage-drawer ${selector}`)
    expect(report.text()).toContain('候选账号2')
    expect(report.text()).toContain('7 天额度暂停1')
    expect(report.text()).toContain('运行时阻止1')
    expect(report.text()).toContain('已启用账号5')
    expect(report.text()).toContain('不支持该模型1')
    expect(report.text()).toContain('过载2')
    expect(report.get('time').attributes('datetime')).toBe(snapshot.earliest_recovery_at)
    for (let index = 1; index < 3; index++) {
      await wrapper.get('.usage-drawer button[aria-label="下一条"]').trigger('click')
      expect(wrapper.find(selector).exists()).toBe(false)
    }
    expect(mocks.getRequestErrorDetail).toHaveBeenCalledTimes(1)
    expect(mocks.getRequestErrorDetail).toHaveBeenCalledWith(9)
    wrapper.unmount()
  })

  it('uses the detail response once and ignores stale data when moving between errors', async () => {
    mocks.locale.value = 'en'
    let resolveOld!: (value: unknown) => void
    mocks.getRequestErrorDetail.mockReturnValueOnce(new Promise(resolve => { resolveOld = resolve }))
      .mockResolvedValueOnce({ ...row, id: 10, account_availability: {
        snapshot: { ...snapshot, unknown: 2, overloaded: 0 },
        selection: { pool: 0, stage: 'grok_model_quota_block' }
      } })
    const wrapper = mount(OpsErrorDetailModal, {
      props: { show: true, errorId: 9 },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } }
    })
    await wrapper.setProps({ errorId: 10 })
    await flushPromises()
    resolveOld(response)
    await flushPromises()
    const report = wrapper.get(selector)
    expect(report.text()).toContain('Candidates0')
    expect(report.text()).toContain('Grok model quota block')
    expect(report.text()).toContain('Unknown')
    expect(report.find('time').exists()).toBe(false)
    expect(mocks.getRequestErrorDetail).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('leaves legacy records alone, retries a failed load and hides unrecognized reason keys', async () => {
    mocks.getRequestErrorDetail.mockResolvedValueOnce(row).mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce({ id: 10, account_availability: {
        selection: { pool: 1, filtered: [{ reason: 'private-name', count: 1 }] }
      } })
    const wrapper = mount(OpsRequestAvailability, { props: { errorId: 9 } })
    await flushPromises()
    expect(wrapper.text()).toBe('')
    await wrapper.setProps({ errorId: 10 })
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('未知')
    expect(wrapper.text()).not.toContain('private-name')
    wrapper.unmount()
  })
})
