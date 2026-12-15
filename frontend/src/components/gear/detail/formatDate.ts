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

export function formatDateLong(dateStr: string, locale: string): string {
  try {
    return new Date(dateStr).toLocaleDateString(locale || undefined, { day: '2-digit', month: 'long', year: 'numeric' })
  } catch {
    return dateStr
  }
}
