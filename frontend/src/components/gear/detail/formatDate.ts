export function formatDateShort(dateStr: string, locale: string): string {
  try {
    return new Date(dateStr).toLocaleDateString(locale || undefined, {
      day: '2-digit',
      month: '2-digit',
      year: '2-digit',
    })
  } catch {
    return dateStr
  }
}

/** A calendar day such as the purchase date, the same in every time zone. */
export function formatDateLong(dateStr: string, locale: string): string {
  try {
    return new Date(dateStr).toLocaleDateString(locale || undefined, {
      day: 'numeric',
      month: 'long',
      year: 'numeric',
      timeZone: 'UTC',
    })
  } catch {
    return dateStr
  }
}
