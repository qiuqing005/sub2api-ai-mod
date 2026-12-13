import { ref, watch } from 'vue'
import { getBrowserIdentityStatus, prepareBrowserIdentity } from '@/api/admin/browserIdentity'
import { applyBrowserIdentity, defaultBrowserIdentity, supportsBrowserIdentity, type BrowserPreauthFields } from '@/utils/accountBrowserIdentity'

export function useBrowserIdentity(getAccount: () => { platform: string; type: string; proxy_id?: number | null; target_account_id?: number }) {
  const options = ref(defaultBrowserIdentity())
  const preauth = ref<BrowserPreauthFields>({})
  let inFlight: Promise<BrowserPreauthFields> | undefined
  let generation = 0
  const clear = () => { generation++; preauth.value = {}; inFlight = undefined }
  watch(() => JSON.stringify([getAccount(), options.value]), clear, { flush: 'sync' })
  const authorize = async (): Promise<BrowserPreauthFields> => {
    const account = getAccount()
    if (options.value.mode === 'off' || !supportsBrowserIdentity(account.platform, account.type)) return {}
    if (preauth.value.browser_preauth_id) return preauth.value
    if (inFlight) return inFlight
    const current = generation
    inFlight = getBrowserIdentityStatus().then(status => status.enabled
      ? prepareBrowserIdentity({ platform: account.platform, proxy_id: account.proxy_id, target_account_id: account.target_account_id, ...applyBrowserIdentity({}, options.value) })
      : {})
      .then(fields => {
        if (generation !== current) throw new Error('授权配置已变更，请重新授权')
        preauth.value = fields
        return fields
      }).finally(() => { if (generation === current) inFlight = undefined })
    return inFlight
  }
  return { options, preauth, authorize, clear, reset: () => { options.value = defaultBrowserIdentity(); clear() } }
}
