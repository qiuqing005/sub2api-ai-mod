import type { MonitorTimelinePoint, UserMonitorView } from '@/api/channelMonitor'

// V1 supplies timestamped samples, not V2 aggregate buckets. A gap belongs
// at its actual time, including when the newest expected sample is missing.
export function monitorSlots(points: MonitorTimelinePoint[], at: number, interval: number | undefined, length: number) {
  const slots = Array<MonitorTimelinePoint | null>(length).fill(null)
  const dated = points.map(point => ({ point, ts: Date.parse(point.checked_at) }))
    .filter(({ ts }) => Number.isFinite(ts) && ts <= at)
    .sort((a, b) => b.ts - a.ts)
  if (!(interval && interval > 0)) {
    dated.slice(0, length).forEach(({ point }, i) => { slots[length - 1 - i] = point })
    return slots
  }
  for (const { point, ts } of dated) {
    const i = length - 1 - Math.floor((at - ts) / (interval * 1000))
    if (i < 0) break
    if (!slots[i]) slots[i] = point
  }
  return slots
}

export function observedStatus(item: UserMonitorView, at: number) {
  const status = item.primary_status
  if (!['operational', 'degraded', 'failed', 'error'].includes(status)) return ''
  const interval = item.interval_seconds
  if (!interval || interval <= 0) return status
  const fresh = item.timeline?.some(({checked_at}) => {
    const age = at - Date.parse(checked_at)
    return age >= 0 && age < interval * 2000
  })
  return fresh ? status : ''
}
