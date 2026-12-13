export interface BalanceAlert {
  enabled: boolean
  scope: 'auto' | 'key' | 'wallet'
  threshold: number
  cooldown_minutes: number
  notify_recovery: boolean
  custom_emails: string[]
}

export function balanceAlertDraft(saved?: Partial<BalanceAlert>): BalanceAlert {
  return {
    enabled: saved?.enabled === true,
    scope: saved?.scope ?? 'auto',
    threshold: saved?.threshold ?? 5,
    cooldown_minutes: saved?.cooldown_minutes ?? 60,
    notify_recovery: saved?.notify_recovery ?? true,
    custom_emails: [...(saved?.custom_emails ?? [])]
  }
}
