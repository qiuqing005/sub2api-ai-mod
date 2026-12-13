import type { ModelPlazaGroup } from '@/api/modelPlaza'
import { resolveIntervalPrices } from './pricing'
import { usageCSVLine } from './usageExport'

const tokenFields = ['input_price', 'output_price', 'cache_read_price', 'cache_write_price', 'cache_write_1h_price', 'cache_write_12h_price'] as const
export const priceFields = [...tokenFields, 'per_request_price'] as const
export type PriceField = typeof priceFields[number]
type Quote = {
  key: string; series: string; model: string; group: string; groupId: number; platform: string
  mode: string; tier: string; basis: string; rate: number | null; field: PriceField
  price: number | null; delta: number | null
}

export function buildComparison(groups: ModelPlazaGroup[], field: PriceField): Quote[] {
  const out: Quote[] = []
  for (const group of groups) for (const model of group.models) {
    const p = model.pricing
    if (!p) continue
    const mode = p.billing_mode || 'token', token = mode === 'token'
    if (token === (field === 'per_request_price')) continue
    const rate = model.comparison_rate
    const validRate = typeof rate === 'number' && Number.isFinite(rate) && rate >= 0 ? rate : null
    const intervals = p.intervals ?? []
    // A fixed price can coexist with labelled overrides as the default for other sizes.
    const tiers = token && intervals.length ? intervals : [null, ...intervals]
    for (const iv of tiers) {
      const tier = iv ? (token ? `${iv.min_tokens}..${iv.max_tokens ?? '∞'}` : iv.tier_label || `${iv.min_tokens}..${iv.max_tokens ?? '∞'}`) : ''
      const basis = token && intervals.length ? (model.long_context_basis ?? 'whole_request') : ''
      const base = !iv ? p[field] : token ? resolveIntervalPrices(iv, p)[field] : iv.per_request_price
      if (!token && !iv && base == null && intervals.length) continue
      const scaled = validRate != null && base != null && Number.isFinite(base) && base >= 0
        ? base * validRate * (token ? 1_000_000 : 1) : NaN
      const series = JSON.stringify([model.platform, model.name, mode, tier, basis, field])
      out.push({ key: JSON.stringify([series, group.id, out.length]), series, model: model.name, group: group.name,
        groupId: group.id, platform: model.platform, mode, tier, basis, rate: validRate, field,
        price: Number.isFinite(scaled) ? Number(scaled.toPrecision(12)) : null, delta: null })
    }
  }
  const best = new Map<string, { min: number; groups: Set<number> }>()
  for (const row of out) if (row.price != null) {
    const stat = best.get(row.series) ?? { min: row.price, groups: new Set<number>() }
    stat.groups.add(row.groupId)
    stat.min = Math.min(stat.min, row.price)
    best.set(row.series, stat)
  }
  for (const row of out) {
    const stat = best.get(row.series)
    if (row.price != null && stat && stat.groups.size > 1) row.delta = Number((row.price - stat.min).toPrecision(12))
  }
  return out.sort((a, b) => a.model.localeCompare(b.model) || a.series.localeCompare(b.series) ||
    (a.price ?? Infinity) - (b.price ?? Infinity) || a.group.localeCompare(b.group))
}

export function comparisonCSV(rows: Quote[], quotedAt: string): string {
  return '\uFEFF' + [
    ['quoted_at','platform','model','group_id','group','billing_mode','tier','tier_basis','metric','unit','rate','price_usd','difference_from_lowest_usd'],
    ...rows.map(r => [quotedAt,r.platform,r.model,r.groupId,r.group,r.mode,r.tier,r.basis,r.field,
      r.mode === 'token' ? 'per_1M_tokens' : r.mode,r.rate,r.price,r.delta])
  ].map(usageCSVLine).join('\r\n')
}
