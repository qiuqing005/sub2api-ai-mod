import { useI18n } from 'vue-i18n'
import type { NewAPIBalanceReading } from '@/types'

export function useNewAPIBalanceFormat() {
  const { t, locale } = useI18n()
  function amount(n?: number, reading?: NewAPIBalanceReading) {
    if (n == null || !Number.isSafeInteger(n)) return t('admin.accounts.upstreamBilling.unknownAmount')
    const ratio = reading?.quota_per_unit
    if (reading?.display_unit === 'USD' && ratio != null && ratio > 0 && Number.isFinite(ratio) && Number.isFinite(n / ratio)) {
      return new Intl.NumberFormat(locale.value, { style: 'currency', currency: 'USD', maximumFractionDigits: 6 }).format(n / ratio)
    }
    return t('admin.accounts.upstreamBilling.quotaUnits', { n: n.toLocaleString(locale.value) })
  }
  function keyAmount(reading?: NewAPIBalanceReading) {
    return reading?.key_unlimited === true ? t('admin.accounts.upstreamBilling.unlimitedKey') : amount(reading?.key_remaining, reading)
  }
  return { amount, keyAmount }
}
