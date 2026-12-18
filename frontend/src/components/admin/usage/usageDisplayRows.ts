import type { AdminUsageLog } from '@/types'
import type { OpsErrorLog } from '@/api/admin/ops'
import { formatUsageOutputRate } from '@/utils/latencyHealth'
import { duration, hitRate, latency } from './usageDisplay'

export type RecordRow = AdminUsageLog | OpsErrorLog
// Optional measurements only. A detail-only property must never trigger a per-row lookup.
type Measurements = Partial<AdminUsageLog> & {
  parse_ms?: number; queue_ms?: number; compression_ms?: number; connect_ms?: number; upstream_wait_ms?: number
  original_bytes?: number; compressed_bytes?: number; compression_encoding?: string
  segmented?: boolean; rust_hit?: boolean; drain_status?: string; settlement_status?: string
  platform?: string; status_code?: number; time_to_first_token_ms?: number
}

export const tokenFields = ['tokens', 'rate', 'uncached', 'output', 'cacheTokens', 'cacheWrite', 'inTokens']
export const costFields = ['cost', 'standardCost', 'accountCost']
const stacks = [
  ['at', 'ip'], ['user', 'username', 'keyName'], ['model', 'endpoint', 'effort'], ['account', 'group'],
  ['type', 'billing'], tokenFields, costFields, latency, ['retry', 'retryTime'], ['status', 'category'],
]
export function columnsFor(fields: string[], errors = false) {
  const result: string[][] = []
  for (const key of fields) {
    if (!errors && key === 'effort' && fields.includes('model')) continue
    const group = stacks.find(g => g.includes(key))
    const prev = result[result.length - 1]
    // Old saved layouts often appended the standard charge after the timing fields.
    const existing = group === tokenFields || group === costFields ? result.find(c => group.includes(c[0])) : prev
    const column = existing && group?.includes(existing[0]) ? existing : []
    if (!column.length) result.push(column)
    column.push(key)
    if (!errors && key === 'model' && fields.includes('effort')) column.push('effort')
  }
  return result
}

export function metric(row: RecordRow, key: string): number | undefined {
  const r = row as Measurements
  switch (key) {
    case 'upload': return r.body_read_ms ?? undefined
    case 'first': return r.first_token_ms ?? r.time_to_first_token_ms ?? undefined
    case 'total': return r.duration_ms ?? undefined
    case 'speed':
      if ('output_tokens' in row && row.duration_ms && formatUsageOutputRate(row).endsWith('tok/s')) {
        return row.output_tokens * 1000 / row.duration_ms
      }
      break
    case 'rate': return hitRate(r.cache_read_tokens, r.input_tokens, r.cache_creation_tokens) ?? undefined
    case 'tokens':
    case 'inTokens':
      if (r.input_tokens == null || r.cache_read_tokens == null || (key === 'tokens' && r.output_tokens == null)) return
      return r.input_tokens + r.cache_read_tokens + (r.cache_creation_tokens ?? 0) + (key === 'tokens' ? r.output_tokens! : 0)
    case 'uncached': return r.input_tokens
    case 'output': return r.output_tokens
    case 'cacheTokens': return r.cache_read_tokens
    case 'cacheWrite': return r.cache_creation_tokens
    case 'cost': return r.actual_cost
    case 'standardCost': return r.total_cost
    case 'accountCost': {
      const base = r.account_stats_cost ?? r.total_cost
      if (base != null && r.account_rate_multiplier != null) return base * r.account_rate_multiplier
      break
    }
    case 'retry': return row.retry_count ?? undefined
    case 'retryTime': return row.retry_duration_ms ?? undefined
    case 'parse': return r.parse_ms
    case 'compress': return r.compression_ms
    case 'connect': return r.connect_ms
    case 'wait': return r.upstream_wait_ms
    case 'queue': return r.queue_ms
    case 'raw': return r.original_bytes
    case 'wire': return r.compressed_bytes
    case 'saved':
      if (r.original_bytes && r.compressed_bytes != null) return 100 * (1 - r.compressed_bytes / r.original_bytes)
  }
}

export const timeKeys = ['upload', 'first', 'total', 'retryTime', 'parse', 'compress', 'connect', 'wait', 'queue']
export const numericKeys = [...timeKeys, 'speed', 'rate', 'tokens', 'inTokens', 'uncached', 'output',
  'cacheTokens', 'cacheWrite', 'cost', 'accountCost', 'standardCost', 'retry', 'raw', 'wire', 'saved']

export function cellValue(row: RecordRow, key: string) {
  const r = row as Measurements
  if (key === 'speed') return 'output_tokens' in row ? formatUsageOutputRate(row) : '-'
  if (key === 'id') return row.request_id || '-'
  if (key === 'gateway') return r.platform || '-'
  if (key === 'status') return r.status_code ?? '-'
  if (key === 'encoding') return r.compression_encoding ?? '-'
  if (key === 'drain') return r.drain_status ?? '-'
  if (key === 'settled') return r.settlement_status ?? '-'
  if (key === 'seg' || key === 'rust') return (key === 'seg' ? r.segmented : r.rust_hit) ?? '-'
  const n = metric(row, key)
  if (n == null || !Number.isFinite(n)) return '-'
  if (timeKeys.includes(key)) return duration(n)
  if (key === 'rate' || key === 'saved') return `${n.toFixed(1)}%`
  if (['cost', 'accountCost', 'standardCost'].includes(key)) return `$${n.toFixed(6)}`
  return n.toLocaleString('en-US')
}
