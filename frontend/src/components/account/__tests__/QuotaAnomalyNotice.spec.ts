import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { NOW_TICKER_INTERVAL_MS } from '@/composables/useNowTicker'
import type { AccountUsageInfo } from '@/types'
import QuotaAnomalyNotice from '../QuotaAnomalyNotice.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh' } }) }))

const at = '2026-12-01T00:00:00Z'
const usage = {
  updated_at: at, seven_day: null, seven_day_sonnet: null,
  five_hour: { utilization: 60, resets_at: '2026-12-01T02:00:00Z', remaining_seconds: 7200 },
  quota_anomalies: [{
    window: '5h', sampled_at: at, valid_until: '2026-12-01T00:10:00Z', state: 'consumption',
    previous_at: '2026-11-30T23:58:00Z', used_change: 17, expected_use: 6, requests: 2, cost_change: 0.8
  }]
} as const

describe('QuotaAnomalyNotice', () => {
  afterEach(() => vi.useRealTimers())

  it('retires the warning at observation expiry and distinguishes scheduled reset', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(at))
    const wrapper = mount(QuotaAnomalyNotice, { props: { usage: { ...usage, quota_anomalies: [...usage.quota_anomalies] } } })
    expect(wrapper.text()).toContain('消耗异常')
    expect(wrapper.text()).toContain('余量-17.0')
    expect(wrapper.text()).toContain('预计消耗6.0')
    await vi.advanceTimersByTimeAsync(10 * 60_000 + NOW_TICKER_INTERVAL_MS)
    expect(wrapper.text()).toContain('采样已过时')
    expect(wrapper.text()).not.toContain('消耗异常')
    vi.setSystemTime(new Date('2026-12-01T02:01:00Z'))
    await vi.advanceTimersByTimeAsync(NOW_TICKER_INTERVAL_MS)
    expect(wrapper.text()).toContain('周期已重置')
    wrapper.unmount()
  })

  it('rejects failed, unknown, mismatched and incomplete observations', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(at))
    for (const change of [
      { error_code: 'quota_refresh_failed' },
      { five_hour: { ...usage.five_hour, utilization_unknown: true } },
      { updated_at: '2026-11-30T23:59:00Z' },
      { quota_anomalies: [{ ...usage.quota_anomalies[0], previous_at: undefined }] },
      { quota_anomalies: undefined }
    ]) {
      const wrapper = mount(QuotaAnomalyNotice, { props: { usage: { ...usage, ...change } as AccountUsageInfo } })
      expect(wrapper.text()).toBe('')
      wrapper.unmount()
    }
  })
})
