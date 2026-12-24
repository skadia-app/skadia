/** Source of a pattern for a UUID within a longer text. Use it with the flag `i`. */
export const UUID_SOURCE = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'

/** Matches text that is a UUID, in either case. */
export const UUID_PATTERN = new RegExp(`^${UUID_SOURCE}$`, 'i')

/** Whether two ids name the same record; the server accepts canonical UUIDs in either case. */
export function sameId(a: string, b: string): boolean {
  return a.toLowerCase() === b.toLowerCase()
}

/** The spelling of a UUID the API returns; other text stays as it is. */
export function canonicalUuid(value: string): string {
  const trimmed = value.trim()
  return UUID_PATTERN.test(trimmed) ? trimmed.toLowerCase() : value
}
