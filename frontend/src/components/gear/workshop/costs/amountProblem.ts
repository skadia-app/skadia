import { useTranslation } from 'react-i18next'
import { parseCurrency } from '@/lib/currency'
import { parseAmount } from './ledgerCommands'
import { numberFormat } from '@/lib/format'

function currencyDigits(code: string) {
  return numberFormat({ style: 'currency', currency: code }, 'en').resolvedOptions().maximumFractionDigits
}

/** A plain amount with the decimals its currency is written with, e.g. "20.5" euros as "20.50". */
export function withCurrencyDigits(amount: string, currency: string) {
  const code = parseCurrency(currency)
  const digits = code && currencyDigits(code)
  if (!digits) return amount
  const [whole, fraction = ''] = amount.split('.')
  return `${whole}.${fraction.padEnd(digits, '0')}`
}

/**
 * What is wrong with an amount entered in a currency: no amount at all, or more decimals than the currency has.
 * An amount recorded with more decimals stays valid until it is changed.
 */
export function useAmountProblem() {
  const { t } = useTranslation()
  return (text: string, currency: string, recorded?: string) => {
    const amount = parseAmount(text)
    if (!amount) return t('workshop.costs.fields.amountInvalid')
    const code = parseCurrency(currency)
    if (!code || (recorded !== undefined && amount === parseAmount(recorded))) return undefined
    const digits = currencyDigits(code)
    if (digits === undefined || (amount.split('.')[1]?.length ?? 0) <= digits) return undefined
    return digits
      ? t('workshop.costs.fields.amountDigits', { currency: code, digits })
      : t('workshop.costs.fields.amountWhole', { currency: code })
  }
}
