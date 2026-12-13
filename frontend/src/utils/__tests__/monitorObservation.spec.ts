import { describe, it, expect } from 'vitest'
import type { MonitorTimelinePoint } from '@/api/channelMonitor'
import { monitorSlots } from '../monitorObservation'

const now = Date.parse('2026-11-18T12:00:00Z')
const p = (seconds: number): MonitorTimelinePoint => ({
  checked_at: new Date(now - seconds * 1000).toISOString(), status: 'operational', latency_ms: null, ping_latency_ms: null
})
describe('monitor timeline', () => {
  it('keeps interior and trailing gaps; a newer sample wins its slot', () => {
    const latest = p(65), oldest = p(180)
    expect(monitorSlots([p(82), oldest, p(240), latest, p(-1)], now, 60, 4))
      .toEqual([oldest, null, latest, null])
  })
  it('does not invent a cadence for older servers or display invalid timestamps', () => {
    const older = p(180), newer = p(120)
    expect(monitorSlots([older, { ...older, checked_at: '' }, newer], now, undefined, 3)).toEqual([null, older, newer])
  })
})
