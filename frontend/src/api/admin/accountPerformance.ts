import { apiClient } from '../client'

export type Metric = 'p50' | 'p95' | 'p99' | 'samples' | 'requests' | 'retry_rate' |
  'interrupt_rate' | 'upstream_errors' | 'tps' | 'cache'

export interface PerformanceRow {
  id: number
  name: string
  model: string
  effective_model: string | null
  requests: number
  samples: number
  p50: number | null
  p95: number | null
  p99: number | null
  tps: number | null
  tps_samples: number
  cache: number | null
  cache_samples: number
  retries: number
  retry_rate: number | null
  streams: number
  interruptions: number
  interrupt_rate: number | null
  upstream_errors: number
}

export type Stage = 'body_ms' | 'queue_ms' | 'retry_ms' | 'headers_ms' | 'first_ms' | 'visible_ms'
export type SlowSample = { id: number; created_at: string } & Record<Stage, number | null>

export async function accountPerformance(
  params: { minutes: number; model: string; account_id?: number },
  signal: AbortSignal
) {
  return (await apiClient.get<{ rows: PerformanceRow[] | null; slow: SlowSample[] | null }>(
    '/admin/usage/account-performance', { params, signal }
  )).data
}
