import { apiClient } from './client'

export type SecurityKind = 'requests' | 'account'
export interface UserSecurityItem {
  type: 'request_blocked' | 'observed' | 'account_restriction'
  reason: 'site_policy' | 'upstream_policy' | 'account_status_change'
  occurred_at: string | null
  released_at: string | null
  account_disabled_at_event?: boolean
}
export interface UserSecurityPage {
  account_status: string
  items: UserSecurityItem[]
  next_cursor?: string
}
export async function getUserSecurity(kind: SecurityKind, before: string, signal: AbortSignal) {
  const { data } = await apiClient.get<UserSecurityPage>('/user/security-history', {
    params: { kind, before: before || undefined }, signal
  })
  return data
}
