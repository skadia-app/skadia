/**
 * Format a Date as YYYY-MM-DD using LOCAL timezone.
 * Never use `toISOString().slice(0,10)` for date-only strings — that converts
 * to UTC first, causing an off-by-one error in UTC+ timezones (e.g. Germany).
 */
export function toLocalISO(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

/**
 * Parse a YYYY-MM-DD date-only string as local midnight instead of UTC midnight.
 * Avoids an off-by-one day shift in UTC-negative timezones when passing ISO
 * date strings to calendar widgets or `toLocaleDateString`.
 */
export function parseLocalISO(iso: string): Date {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(iso)
  if (match) {
    return new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]))
  }
  return new Date(iso)
}
