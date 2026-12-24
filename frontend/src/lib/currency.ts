import type { SupportedLanguage } from '@/i18n/languages'
import { currencyCodes } from './currencyCodes'
import { fmtNumber } from '@/lib/format'

const known = new Set(currencyCodes)

/** The ISO code a text stands for, or nothing when the API would refuse it. */
export function parseCurrency(raw: string) {
  const code = raw.trim().toUpperCase()
  return known.has(code) ? code : undefined
}

/** Every currency with its name, e.g. "Euro (EUR)": those in use today by name, then the historical ones. */
export function currencyChoices(language: SupportedLanguage) {
  const names = new Intl.DisplayNames(language, { type: 'currency' })
  const today = new Set(typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('currency') : [])
  return currencyCodes
    .map(code => {
      const name = names.of(code) ?? code
      return { code, name, label: name === code ? code : `${name} (${code})` }
    })
    .sort((a, b) => Number(today.has(b.code)) - Number(today.has(a.code)) || a.name.localeCompare(b.name, language))
}

/** The label of an amount field, with its currency where one is known. */
export function amountLabel(label: string, currency?: string) {
  return currency ? `${label} (${currency})` : label
}

/** An amount in the user's number format; without a known currency any recorded text stands behind the number. */
export function formatMoney(value: number, currency: string | undefined, locale: string) {
  const code = parseCurrency(currency ?? '')
  const options = { minimumFractionDigits: 2, maximumFractionDigits: 2 }
  if (code) return fmtNumber(value, { ...options, style: 'currency', currency: code }, locale)
  return [fmtNumber(value, options, locale), currency].filter(Boolean).join(' ')
}
