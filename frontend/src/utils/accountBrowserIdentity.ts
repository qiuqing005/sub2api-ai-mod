export interface BrowserIdentityOptions {
  mode: 'off' | 'auto' | 'custom'
  template: string
  language: string
}
export interface BrowserPreauthFields { browser_preauth_id?: string }
export type BrowserPreauthSource = () => Promise<BrowserPreauthFields>

export const defaultBrowserIdentity = (): BrowserIdentityOptions => ({ mode: 'off', template: 'ff120-macos', language: 'en-US' })
// Credential ownership and type determine eligibility, not the provider or OAuth variant.
export function supportsBrowserIdentity(platform: string, type: string, parentAccountId?: number | null): boolean {
  return !!platform && parentAccountId == null && (type === 'oauth' || type === 'setup-token')
}

export function readBrowserIdentity(extra?: Record<string, unknown> | null): BrowserIdentityOptions {
  return {
    mode: extra?.browser_id_mode === 'auto' || extra?.browser_id_mode === 'custom' ? extra.browser_id_mode : 'off',
    template: typeof extra?.browser_id_template === 'string' ? extra.browser_id_template : 'ff120-macos',
    language: typeof extra?.browser_id_lang === 'string' ? extra.browser_id_lang : 'en-US'
  }
}
export function applyBrowserIdentity(extra: Record<string, unknown> | undefined, value: BrowserIdentityOptions): Record<string, unknown> {
  if (value.mode === 'off' && !extra?.browser_id_mode) return { ...extra }
  return { ...extra, browser_id_mode: value.mode, browser_id_template: value.template, browser_id_lang: value.language }
}
export function browserPreauthHeaders(fields: BrowserPreauthFields) {
  return fields.browser_preauth_id ? { headers: { 'X-Browser-Preauth': fields.browser_preauth_id } } : undefined
}
