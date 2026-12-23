import { formatMoney, parseCurrency } from '@/lib/currency'
import { toUnits } from './costBreakdown'

const grouped =
  /^\d{1,3}(?:(?:\.\d{3})+,\d+|(?:,\d{3})+\.\d+|(?:\.\d{3}){2,}|(?:,\d{3}){2,}|(?:[\s'’]\d{3})+(?:[.,]\d+)?)$/

/** Takes away separators that can only group thousands: "2.000,50" and "2,000.50" both mean 2000.5. */
function withoutGroups(text: string) {
  if (!grouped.test(text)) return text
  const decimal =
    text.match(/[\s'’]/) || new Set(text.match(/[.,]/g)).size > 1 ? text.match(/[.,]\d+$/)?.[0] : undefined
  const whole = decimal ? text.slice(0, -decimal.length) : text
  return whole.replace(/\D/g, '') + (decimal ?? '')
}

export function parseAmount(raw: string): string | undefined {
  const match = withoutGroups(raw.trim()).match(/^(\d{1,38})(?:[.,](\d{1,18}))?$/)
  if (!match) return undefined
  const whole = match[1].replace(/^0+(?=\d)/, '')
  const fraction = match[2]?.replace(/0+$/, '')
  return fraction ? `${whole}.${fraction}` : whole
}

/** What the shares leave of an amount, in exact units: negative when they exceed it. Shares without an amount count nothing. */
export function remainingUnits(amount: string, shares: readonly string[]) {
  const whole = toUnits(parseAmount(amount))
  if (whole === undefined) return undefined
  return shares.reduce((rest, share) => rest - (toUnits(parseAmount(share)) ?? 0n), whole)
}

/** Whether the shares, at least so many, add up to the whole amount. */
export function exactSplit(amount: string, shares: readonly string[], least = 2) {
  return (
    shares.length >= least &&
    shares.every(share => parseAmount(share) !== undefined) &&
    remainingUnits(amount, shares) === 0n
  )
}

export function formatCostAmount(amount: string | undefined | null, code: string | undefined, lang: string) {
  const value = typeof amount === 'string' && /^\d+(?:\.\d+)?$/.test(amount) ? amount : undefined
  if (value === undefined) return '—'
  const currency = code && parseCurrency(code)
  const format = new Intl.NumberFormat(lang, currency ? { style: 'currency', currency } : undefined)
  const minDigits = format.resolvedOptions().minimumFractionDigits ?? 0
  const [whole, fraction = ''] = value.split('.')
  const digits = fraction.padEnd(minDigits, '0')
  const digitFormat = new Intl.NumberFormat(lang, { useGrouping: false })
  const separator = new Intl.NumberFormat(lang).formatToParts(0.1).find(part => part.type === 'decimal')?.value ?? '.'
  const localized = [...digits].map(digit => digitFormat.format(Number(digit))).join('')
  const parts = format.formatToParts(BigInt(whole))
  if (parts.some(part => part.type === 'fraction')) {
    return parts.map(part => (part.type === 'fraction' ? localized : part.value)).join('')
  }
  const lastInteger = parts.map(part => part.type).lastIndexOf('integer')
  return parts
    .map((part, index) => (index === lastInteger && digits ? part.value + separator + localized : part.value))
    .join('')
}

/** Amount without a known currency: two decimals and no currency sign, so it cannot pass for a priced amount. */
export function formatBareAmount(amount: string | undefined | null, lang: string) {
  const value = typeof amount === 'string' && /^\d+(?:\.\d+)?$/.test(amount) ? Number(amount) : undefined
  if (value === undefined) return '—'
  return formatMoney(value, undefined, lang)
}

/** Cost per unit of use, rounded for comparison: two decimals, or three significant digits below one cent. */
export function formatRatio(value: number | undefined, code: string | undefined, lang: string) {
  if (value === undefined || !Number.isFinite(value)) return '—'
  const currency = code ? parseCurrency(code) : undefined
  const digits: Intl.NumberFormatOptions =
    value > 0 && value < 0.01 ? { maximumSignificantDigits: 3 } : { minimumFractionDigits: 2, maximumFractionDigits: 2 }
  return new Intl.NumberFormat(lang, currency ? { style: 'currency', currency, ...digits } : digits).format(value)
}
