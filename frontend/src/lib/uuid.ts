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

/**
 * A new random (version 4) UUID. Browsers offer `crypto.randomUUID` only in
 * secure contexts (HTTPS and localhost), `crypto.getRandomValues` on plain HTTP
 * too. Use this instead of calling `randomUUID` directly.
 */
export function newUuid(): string {
  // biome-ignore lint/plugin: the one place that may call it, after checking that it exists.
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40 // version 4
  bytes[8] = (bytes[8] & 0x3f) | 0x80 // variant 10
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}
