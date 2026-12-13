import { describe, expect, it } from 'vitest'
import { estimateUsageTotalCost } from '../usageEstimate'

describe('official account-cost extrapolation shared by providers', () => {
  it.each([[40, 12, 30], [0.2, 24, 12000], [100, 500, 500]])('uses the same formula for %s%% and $%s', (percent, cost, total) => {
    expect(estimateUsageTotalCost(percent, { cost, requests: 1, tokens: 10 })).toBe(total)
  })
  it.each([0, -1, NaN, Infinity, undefined])('does not estimate invalid utilization %s', percent => {
    expect(estimateUsageTotalCost(percent, { cost: 20, requests: 1, tokens: 10 })).toBeNull()
  })
  it.each([0, -1, NaN, Infinity])('does not estimate invalid spend %s', cost => {
    expect(estimateUsageTotalCost(20, { cost, requests: 1, tokens: 10 })).toBeNull()
  })
  it('does not invent spend when a window is missing', () => {
    expect(estimateUsageTotalCost(20)).toBeNull()
  })
})
