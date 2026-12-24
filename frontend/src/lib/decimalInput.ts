import { numberFormat } from '@/lib/format'

/**
 * A decimal number typed into a text field: with a comma or a point as the
 * decimal separator, as people write it in their language ("1,5" or "1.5").
 * Native number fields reject the separator the browser's locale does not use.
 */
const decimal = /^(\d+([.,]\d*)?|[.,]\d+)$/

/** The `pattern` of a field that takes a non-negative decimal with either separator. */
export const decimalPattern = '\\d+([.,]\\d*)?|[.,]\\d+'

/** The decimal separator of a language. */
export function decimalSeparator(language: string): string {
  return (
    numberFormat({}, language)
      .formatToParts(1.5)
      .find(part => part.type === 'decimal')?.value ?? '.'
  )
}

/** The non-negative number of the text, or NaN when it is none (thousands separators included). */
export function parseDecimal(text: string | undefined): number {
  const value = (text ?? '').trim()
  return decimal.test(value) ? Number(value.replace(',', '.')) : Number.NaN
}

/**
 * Whether the text uses the separator the language does not use for decimals
 * before exactly three digits, e.g. "1,234" in English or "1.234" in German.
 * It is read as a decimal, but the writer may have meant a thousand.
 */
export function ambiguousDecimal(text: string | undefined, language: string): boolean {
  const value = (text ?? '').trim()
  const other = decimalSeparator(language) === ',' ? '.' : ','
  return /^\d{1,3}[.,]\d{3}$/.test(value) && value.includes(other)
}

/** The `pattern` of a field that also takes negative decimals; browsers compile it with the `v` flag, which wants the hyphen escaped. */
export const signedDecimalPattern = `[\\-−]?(${decimalPattern})`

/** Like parseDecimal, for quantities that can be negative such as angles and offsets. */
export function parseSignedDecimal(text: string | undefined): number {
  const value = (text ?? '').trim()
  return /^[-−]/.test(value) ? -parseDecimal(value.slice(1)) : parseDecimal(value)
}

/** Like parseSignedDecimal, but also takes a leading plus and gives null for anything that is no number. */
export function parseDecimalInput(text: string): number | null {
  const value = parseSignedDecimal(text.trim().replace(/^\+(?=[\d.,])/, ''))
  return Number.isFinite(value) ? value : null
}
