import type { AccountPlatform, AccountType } from '@/types'

export interface AccountTLSState {
  enabled: boolean
  profileId: number | null
}

export interface TLSFingerprintProfile {
  id: number
  name: string
  owner_account_id?: number | null
}

export function supportsAccountTLSFingerprint(
  platform: AccountPlatform | string,
  type: AccountType | string
): boolean {
  return (
    platform === 'openai'
  ) || (
    platform === 'anthropic' && (type === 'oauth' || type === 'setup-token')
  ) || (
    platform === 'antigravity' && type === 'oauth'
  )
}

export function applyAccountTLSFingerprint(
  base: Record<string, unknown> | undefined,
  state: AccountTLSState
): Record<string, unknown> {
  const extra: Record<string, unknown> = { ...(base || {}) }

  if (!state.enabled) {
    delete extra.enable_tls_fingerprint
    delete extra.tls_fingerprint_profile_id
    return extra
  }

  extra.enable_tls_fingerprint = true
  if (state.profileId === null || state.profileId === undefined) {
    delete extra.tls_fingerprint_profile_id
  } else {
    extra.tls_fingerprint_profile_id = state.profileId
  }
  return extra
}

export function readAccountTLSFingerprint(account: {
  enable_tls_fingerprint?: boolean | null
  tls_fingerprint_profile_id?: number | null
  extra?: Record<string, unknown> | null
}): AccountTLSState {
  // Older API projections can omit the top-level fields while retaining extra.
  const profileId = account.tls_fingerprint_profile_id ?? account.extra?.tls_fingerprint_profile_id
  return {
    enabled: (account.enable_tls_fingerprint ?? account.extra?.enable_tls_fingerprint) === true,
    profileId: typeof profileId === 'number' && Number.isInteger(profileId) && profileId !== 0
      ? profileId
      : null
  }
}
