// CPR can return a credential-bearing proxy URL. Never display its userinfo.
export const cprOutboundProxy = (account: { extra?: unknown } | null | undefined): string => {
  const raw = (account?.extra as Record<string, unknown> | undefined)?.cpr_outbound_proxy
  if (typeof raw !== 'string') return ''
  return raw.trim().replace(/\/\/[^/]*@/, '//')
}
