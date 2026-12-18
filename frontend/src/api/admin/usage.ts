/**
 * Admin Usage API endpoints
 * Handles admin-level usage logs and statistics retrieval
 */

import { apiClient } from '../client'
import type { AdminUsageLog, UsageQueryParams, PaginatedResponse, UsageRequestType, UsageRetryInfo } from '@/types'
import type { EndpointStat } from '@/types'
import type { TrafficConnection } from '../traffic'

export interface UsagePeer {
  id: number
  created_at: string
  first_token_ms: number | null
  retry_count: number
  retry_duration_ms: number
}

export async function recentPeers(id: number, signal: AbortSignal): Promise<UsagePeer[]> {
  return (await apiClient.get<UsagePeer[]>(`/admin/usage/${id}/peers`, { signal })).data
}

export interface UsageStage {
  kind: 'receive' | 'parse' | 'queue' | 'backoff' | 'compress' | 'connect' | 'dns' | 'tcp' | 'tls' | 'wait'
  attempt?: number
  start_ms: number
  end_ms: number
  reused?: boolean
}

export type InspectionAttempt = NonNullable<UsageRetryInfo['retry_attempts']>[number] & {
  account_id?: number
  account_name?: string
  failure_stage?: string
  switch_reason?: string
}

export interface UsageInspectionConnection extends Partial<Omit<TrafficConnection, 'connection'>> {
  connection?: TrafficConnection['connection'] & {
    stages?: UsageStage[]
    last_attempt_ms?: number
    last_first_ms?: number
    retry_duration_ms?: number
    retry_attempts?: InspectionAttempt[]
    single_attempt?: InspectionAttempt
    attempt_accounts?: Record<number, number>
    drain?: 'submitted' | 'unbilled' | 'timed_out' | 'rejected' | 'pending' | 'not_triggered'
    identity?: {
      transport?: 'http' | 'ws' | 'compact'
      profile?: 'browser' | 'account_tls' | 'standard'
      session?: 'reused' | 'new' | 'missing_key' | 'missing_session' | 'disabled'
      codex_mode?: 'off' | 'device' | 'session' | 'full'
      experimental?: boolean
      compression?: 'zstd' | 'gzip' | 'none'
    }
    transport?: {
      raw_bytes?: number
      wire_bytes?: number
      encoding?: string
      segmented?: boolean
      rust?: boolean
    }
  }
  settlement?: {
    balance_usd: string
    subscription_usd: string
    status: 'full' | 'partial' | 'pending' | 'unbilled'
  }
}

export async function usageConnection(id: number, signal: AbortSignal): Promise<UsageInspectionConnection> {
  return (await apiClient.get<UsageInspectionConnection>(`/admin/usage/${id}/connection`, { signal })).data
}

export interface CacheDiagnosis {
  status: 'compared' | 'no_session' | 'no_history' | 'unavailable'
  current_rate?: number
  previous_rate?: number
  previous_at?: string
  drop_pp?: number
  signals: string[]
  trend?: { created_at: string; total: number; read: number; miss: number; rate: number }[]
  change?: 'context_dilution' | 'read_decreased'
  estimated_extra_cost?: number
}

export async function cacheDiagnosis(id: number, signal: AbortSignal): Promise<CacheDiagnosis> {
  return (await apiClient.get<CacheDiagnosis>(`/admin/usage/${id}/cache-diagnosis`, { signal })).data
}

// ==================== Types ====================

export interface AdminUsageStatsResponse {
  total_requests: number
  total_retries?: number
  first_token_p50_ms?: number | null
  total_input_tokens: number
  total_output_tokens: number
  total_cache_tokens: number
  total_cache_creation_tokens: number
  total_cache_read_tokens: number
  total_tokens: number
  total_cost: number
  total_actual_cost: number
  total_account_cost: number
  average_duration_ms: number
  endpoints?: EndpointStat[]
  upstream_endpoints?: EndpointStat[]
  endpoint_paths?: EndpointStat[]
}

export interface SimpleUser {
  id: number
  email: string
  deleted: boolean
}

export interface SimpleApiKey {
  id: number
  name: string
  user_id: number
}

export interface UsageCleanupFilters {
  start_time: string
  end_time: string
  user_id?: number
  api_key_id?: number
  account_id?: number
  group_id?: number
  model?: string | null
  request_type?: UsageRequestType | null
  stream?: boolean | null
  billing_type?: number | null
}

export interface UsageCleanupTask {
  id: number
  status: string
  filters: UsageCleanupFilters
  created_by: number
  deleted_rows: number
  error_message?: string | null
  canceled_by?: number | null
  canceled_at?: string | null
  started_at?: string | null
  finished_at?: string | null
  created_at: string
  updated_at: string
}

export interface CreateUsageCleanupTaskRequest {
  start_date: string
  end_date: string
  user_id?: number
  api_key_id?: number
  account_id?: number
  group_id?: number
  model?: string | null
  request_type?: UsageRequestType | null
  stream?: boolean | null
  billing_type?: number | null
  timezone?: string
}

export interface AdminUsageQueryParams extends UsageQueryParams {
  request_id?: string
  user_id?: number
  exact_total?: boolean
  billing_mode?: string
  upstream_model_mismatch?: boolean
  sort_by?: string
  sort_order?: 'asc' | 'desc'
  // 错误请求 tab 专属筛选(仅传给错误列表接口;共用同一 filters 对象)
  error_phase?: string | null
  error_category?: string | null
  status_code?: number | null
}

// ==================== API Functions ====================

/**
 * List all usage logs with optional filters (admin only)
 * @param params - Query parameters for filtering and pagination
 * @returns Paginated list of usage logs
 */
export async function list(
  params: AdminUsageQueryParams,
  options?: { signal?: AbortSignal }
): Promise<PaginatedResponse<AdminUsageLog>> {
  const { data } = await apiClient.get<PaginatedResponse<AdminUsageLog>>('/admin/usage', {
    params,
    signal: options?.signal
  })
  return data
}

/**
 * Get usage statistics with optional filters (admin only)
 * @param params - Query parameters for filtering
 * @returns Usage statistics
 */
export async function getStats(params: {
  user_id?: number
  api_key_id?: number
  account_id?: number
  group_id?: number
  model?: string
  request_type?: UsageRequestType
  stream?: boolean
  native_compaction_v2?: boolean | null
  has_retries?: boolean | null
  upstream_model_mismatch?: boolean
  period?: string
  start_date?: string
  end_date?: string
  timezone?: string
  nocache?: number
}): Promise<AdminUsageStatsResponse> {
  const { data } = await apiClient.get<AdminUsageStatsResponse>('/admin/usage/stats', {
    params
  })
  return data
}

/**
 * Search users by email keyword (admin only)
 * @param keyword - Email keyword to search
 * @returns List of matching users (max 30)
 */
export async function searchUsers(keyword: string): Promise<SimpleUser[]> {
  const { data } = await apiClient.get<SimpleUser[]>('/admin/usage/search-users', {
    params: { q: keyword }
  })
  return data
}

/**
 * Search API keys by user ID and/or keyword (admin only)
 * @param userId - Optional user ID to filter by
 * @param keyword - Optional keyword to search in key name
 * @returns List of matching API keys (max 30)
 */
export async function searchApiKeys(userId?: number, keyword?: string): Promise<SimpleApiKey[]> {
  const params: Record<string, unknown> = {}
  if (userId !== undefined) {
    params.user_id = userId
  }
  if (keyword) {
    params.q = keyword
  }
  const { data } = await apiClient.get<SimpleApiKey[]>('/admin/usage/search-api-keys', {
    params
  })
  return data
}

/**
 * List usage cleanup tasks (admin only)
 * @param params - Query parameters for pagination
 * @returns Paginated list of cleanup tasks
 */
export async function listCleanupTasks(
  params: { page?: number; page_size?: number },
  options?: { signal?: AbortSignal }
): Promise<PaginatedResponse<UsageCleanupTask>> {
  const { data } = await apiClient.get<PaginatedResponse<UsageCleanupTask>>('/admin/usage/cleanup-tasks', {
    params,
    signal: options?.signal
  })
  return data
}

/**
 * Create a usage cleanup task (admin only)
 * @param payload - Cleanup task parameters
 * @returns Created cleanup task
 */
export async function createCleanupTask(payload: CreateUsageCleanupTaskRequest): Promise<UsageCleanupTask> {
  const { data } = await apiClient.post<UsageCleanupTask>('/admin/usage/cleanup-tasks', payload)
  return data
}

/**
 * Cancel a usage cleanup task (admin only)
 * @param taskId - Task ID to cancel
 */
export async function cancelCleanupTask(taskId: number): Promise<{ id: number; status: string }> {
  const { data } = await apiClient.post<{ id: number; status: string }>(
    `/admin/usage/cleanup-tasks/${taskId}/cancel`
  )
  return data
}

export const adminUsageAPI = {
  list,
  getStats,
  searchUsers,
  searchApiKeys,
  listCleanupTasks,
  createCleanupTask,
  cancelCleanupTask
}

export default adminUsageAPI
