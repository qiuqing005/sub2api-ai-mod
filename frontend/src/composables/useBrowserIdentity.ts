import { onScopeDispose, ref, watch } from 'vue'
import { getBrowserIdentityStatus, prepareBrowserIdentity } from '@/api/admin/browserIdentity'
import { applyBrowserIdentity, defaultBrowserIdentity, readBrowserIdentity, supportsBrowserIdentity, type BrowserPreauthFields } from '@/utils/accountBrowserIdentity'
import type { Account } from '@/types'
import { useAdminExtensions } from './useAdminExtensions'

interface BrowserIdentityContext {
  platform: string
  type: string
  proxy_id?: number | null
  target_account_id?: number
  parent_account_id?: number | null
  enabled?: boolean
}

export function useBrowserIdentity(getAccount: () => BrowserIdentityContext) {
  const options = ref(defaultBrowserIdentity())
  const preauth = ref<BrowserPreauthFields>({})
  let inFlight: Promise<BrowserPreauthFields> | undefined
  let generation = 0
  const clear = () => { generation++; preauth.value = {}; inFlight = undefined }
  const capture = () => {
    const started = generation
    return () => started === generation
  }
  watch(() => JSON.stringify([getAccount(), options.value]), clear, { flush: 'sync' })
  const authorize = async (): Promise<BrowserPreauthFields> => {
    const account = getAccount()
    if (account.enabled === false || options.value.mode === 'off' ||
        !supportsBrowserIdentity(account.platform, account.type, account.parent_account_id)) return {}
    if (preauth.value.browser_preauth_id) return preauth.value
    if (inFlight) return inFlight
    const current = generation
    inFlight = getBrowserIdentityStatus().then(status => status.enabled && generation === current
      ? prepareBrowserIdentity({ platform: account.platform, proxy_id: account.proxy_id, target_account_id: account.target_account_id, ...applyBrowserIdentity({}, options.value) })
      : {})
      .then(fields => {
        if (generation !== current) throw new Error('授权配置已变更，请重新授权')
        preauth.value = fields
        return fields
      }).finally(() => { if (generation === current) inFlight = undefined })
    return inFlight
  }
  return { options, preauth, authorize, capture, clear, reset: () => { options.value = defaultBrowserIdentity(); clear() } }
}

export function useReauthBrowserIdentity(getAccount: () => Account | null) {
  const extensions = useAdminExtensions()
  const identity = useBrowserIdentity(() => {
    const account = getAccount()
    return {
      platform: account?.platform ?? '', type: account?.type ?? '',
      proxy_id: account?.proxy_id, target_account_id: account?.id, parent_account_id: account?.parent_account_id,
      enabled: extensions.value.browser_identity_enabled
    }
  })
  watch(getAccount, account => {
    identity.options.value = readBrowserIdentity(account?.extra)
  }, { immediate: true })
  onScopeDispose(identity.clear)
  return identity
}
