import { apiClient } from '../client'
import type { BrowserPreauthFields } from '@/utils/accountBrowserIdentity'

export interface BrowserTemplate { id: string; revision: number; family: string; status: string; user_agent: string; platform: string }
export interface BrowserIdentityStatus { enabled: boolean; templates: BrowserTemplate[]; stats: Record<string, number> }
const root = '/admin/accounts/browser-identity'
export async function getBrowserIdentityStatus(): Promise<BrowserIdentityStatus> { return (await apiClient.get(root + '/settings')).data }
export async function setBrowserIdentityEnabled(enabled: boolean): Promise<BrowserIdentityStatus> { return (await apiClient.put(root + '/settings', { enabled })).data }
export async function prepareBrowserIdentity(input: Record<string, unknown>): Promise<BrowserPreauthFields> {
  const { data } = await apiClient.post(root + '/preauth', input)
  return { browser_preauth_id: data.preauth_id }
}
export async function resetBrowserIdentity(id: number) { return (await apiClient.post(`/admin/accounts/${id}/reset-browser-identity`)).data }
