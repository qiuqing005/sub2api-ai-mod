import { apiClient } from '@/api/client'

export interface BrowserIdentityVersion {
  generation: number
  mode: string
  template: string
  revision: number
  language: string
  saved_at: string
  restorable: boolean
}

export interface AccountIdentityHealth {
  account_id: number
  browser: Omit<BrowserIdentityVersion, 'saved_at' | 'restorable'> & { state: string }
  tls: { profile_id: number; state: string }
  codex: { mode: string; experimental: boolean; compression: string }
  session: {
    enabled: boolean
    attempts: number
    reused: number
    missing_session: number
    missing_key: number
    new_sessions: number
  }
  history: BrowserIdentityVersion[]
  issues: string[]
}

export async function getAccountIdentityHealth(id: number, signal?: AbortSignal) {
  const { data } = await apiClient.get<AccountIdentityHealth>(`/admin/accounts/${id}/identity-health`, { signal })
  return data
}

export async function restoreBrowserIdentityVersion(id: number, generation: number, expectedGeneration: number) {
  const { data } = await apiClient.post<AccountIdentityHealth>(`/admin/accounts/${id}/restore-browser-identity`, {
    generation,
    expected_generation: expectedGeneration
  })
  return data
}
