import type { LegacyReference } from '@/api/workshop'

const prefix = 'legacy:'
const taskKind = 'gear_service_intervals'
const bookingKinds = ['gear', 'gear_components', 'gear_service_events']

/** The identity the journal gives a record taken over: "legacy:<id>" for a task, "legacy:<table>:<id>" for a booking. */
export function legacyId({ kind, id }: LegacyReference) {
  return kind === taskKind ? prefix + id : `${prefix}${kind}:${id}`
}

/** The record behind a journal identity; undefined for one recorded in the workshop. */
export function parseLegacyId(id: string): LegacyReference | undefined {
  if (!id.startsWith(prefix)) return undefined
  const [first, second, ...rest] = id.slice(prefix.length).split(':')
  if (second === undefined) return first ? { kind: taskKind, id: first } : undefined
  return second && !rest.length && bookingKinds.includes(first) ? { kind: first, id: second } : undefined
}
