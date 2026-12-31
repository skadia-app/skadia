export type KeyExpiryOption = '30' | '90' | '365' | 'custom' | 'never'

export interface KeyExpiry {
  option: KeyExpiryOption
  /** Date of the date input, used with the option `custom`. */
  customDate: string
}

/** The longest lifetime the server accepts for a key. */
export const MAX_KEY_DAYS = 3650

const DAY_MS = 24 * 60 * 60 * 1000

/** Local calendar date in the format of a date input. */
export function dateInputInDays(daysFromNow: number): string {
  const d = new Date(Date.now() + daysFromNow * DAY_MS)
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

export function defaultKeyExpiry(): KeyExpiry {
  return { option: '90', customDate: dateInputInDays(30) }
}

/** Lifetime in whole days, `null` for a key without expiry, `undefined` while the chosen date is not usable. */
export function keyExpiryDays({ option, customDate }: KeyExpiry): number | null | undefined {
  if (option === 'never') return null
  if (option !== 'custom') return Number(option)
  // Both dates read as UTC, so a clock change in between does not shift the count.
  const days = (Date.parse(customDate) - Date.parse(dateInputInDays(0))) / DAY_MS
  return Number.isInteger(days) && days >= 1 && days <= MAX_KEY_DAYS ? days : undefined
}
