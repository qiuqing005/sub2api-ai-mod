import type { WindowStats } from '@/types'

// Shared with the official OpenAI 7d display: account cost / consumed fraction.
export function estimateUsageTotalCost(utilization: unknown, stats?: WindowStats | null): number | null {
  const currentCost = stats?.cost
  if (typeof utilization !== 'number' || typeof currentCost !== 'number' ||
      !Number.isFinite(utilization) || !Number.isFinite(currentCost) ||
      utilization <= 0 || currentCost <= 0) return null
  const estimate = (currentCost * 100) / utilization
  return Number.isFinite(estimate) && estimate > 0 ? estimate : null
}
