export const antigravityIdentityKeys = [
  'antigravity_session_id_reuse',
  'antigravity_fingerprint_cleaning',
  'antigravity_fingerprint_convergence',
  'antigravity_experimental_fingerprint_convergence'
] as const

export type AntigravityIdentityKey = typeof antigravityIdentityKeys[number]
export type AntigravityIdentityState = Record<AntigravityIdentityKey, boolean>

export function readAntigravityIdentity(extra?: Record<string, unknown>): AntigravityIdentityState {
  return Object.fromEntries(antigravityIdentityKeys.map(key => [key, extra?.[key] === true])) as AntigravityIdentityState
}

export function applyAntigravityIdentity(
  extra: Record<string, unknown> | undefined,
  state: AntigravityIdentityState
): Record<string, unknown> {
  const result = { ...extra }
  for (const key of antigravityIdentityKeys) {
    if (state[key]) result[key] = true
    else delete result[key]
  }
  return result
}
