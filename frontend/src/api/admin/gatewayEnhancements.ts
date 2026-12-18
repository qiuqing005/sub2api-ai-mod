import { apiClient } from '../client'

export type RebindPolicy = 'legacy' | 'always' | 'hard' | 'fixed'
export type RuleProtocol = '' | 'responses' | 'messages' | 'chat' | 'gemini'
export interface GatewayRule {
  id: string
  name: string
  enabled: boolean
  priority: number
  model: string
  protocol: RuleProtocol
  platform: string
  channel_id: number
  header: string
  header_value: string
  when_path: string
  when_value: string
  action: 'set' | 'default' | 'delete' | 'replace'
  path: string
  from: string
  value: string
}

export interface GatewayEnhancements {
  claude_cache_prefix: boolean
  rebind_policy: RebindPolicy
  model_rebind: Record<string, RebindPolicy>
  subagent_affinity: 'legacy' | 'parent' | 'independent'
  rules_enabled: boolean
  rules: GatewayRule[]
}

export interface RulePreviewInput {
  protocol: RuleProtocol
  model: string
  platform: string
  channel_id: number
  headers: Record<string, string>
  body: Record<string, unknown>
}

export interface StickyBinding {
  group_id: number
  account_id: number
  session: string
  kind: string
  ttl_seconds: number
}
export interface BindingFilter { group_id?: number; account_id?: number; cursor?: string }
export interface DetachFilter extends BindingFilter {
  scope: 'account' | 'session'
  account_id: number
  session?: string
}
interface Page { items: StickyBinding[]; next: string; detached: number }
export interface Preview { body: Record<string, unknown>; hits: string[] }

const root = '/admin/settings'
export async function ruleHits() {
  return (await apiClient.get<Record<string, number>>(`${root}/gateway-rules/hits`)).data
}
export async function previewRules(config: GatewayEnhancements, input: RulePreviewInput) {
  return (await apiClient.post<Preview>(`${root}/gateway-rules/preview`, { config, input })).data
}
export async function listBindings(params: BindingFilter) {
  return (await apiClient.get<Page>(`${root}/session-bindings`, { params })).data
}
export async function detachBindings(filter: DetachFilter) {
  return (await apiClient.post<Page>(`${root}/session-bindings/detach`, filter)).data
}
