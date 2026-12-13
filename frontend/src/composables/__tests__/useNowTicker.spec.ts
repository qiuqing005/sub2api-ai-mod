import { defineComponent, h } from 'vue'
import { mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import { NOW_TICKER_INTERVAL_MS, useNowTicker } from '../useNowTicker'

it('shares one clock across visible account rows and releases it after the last row', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-12-01T00:00:00Z'))
  const Row = defineComponent({ setup() {
    const now = useNowTicker()
    return () => h('span', now.value)
  } })
  const rows = Array.from({ length: 100 }, () => mount(Row))
  try {
    expect(vi.getTimerCount()).toBe(1)
    const first = rows.pop()!
    first.unmount()
    expect(vi.getTimerCount()).toBe(1)
    await vi.advanceTimersByTimeAsync(NOW_TICKER_INTERVAL_MS)
    expect(rows[0].text()).toBe(String(Date.now()))
    expect(rows.at(-1)!.text()).toBe(String(Date.now()))
  } finally {
    for (const row of rows) row.unmount()
    try {
      expect(vi.getTimerCount()).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  }
})
