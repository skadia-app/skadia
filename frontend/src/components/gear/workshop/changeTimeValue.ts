import type { WorkshopOperation } from '@/api/workshop'
import { isWorkshopDay, wallFormatter } from './dates'

export type ChangeTimeMode = 'now' | 'date' | 'dateOnly' | 'before' | 'after' | 'original'

export interface ChangeTimeValue {
  mode: ChangeTimeMode
  date?: string
  time?: string
  offsetSeconds?: number
  activityId?: string
  beforeId?: string
}

export interface ChangeTimeActivity {
  id: string
  title: string
  startedAt: string
  endedAt?: string | null
}

export interface WorkshopAnchor {
  activityId: string
  boundary: 'start' | 'end'
}

/** The recorded instant of an entry and the start or end of the activity it was recorded at. */
export interface OriginalChangeTime {
  at: string
  anchor?: WorkshopAnchor
  /** The activity has been moved since: its boundary no longer is this instant, so the entry has to let go of it. */
  drifted?: boolean
}

export interface ChangeTimeContext {
  zone: string
  activities?: readonly ChangeTimeActivity[]
  operations?: readonly Pick<WorkshopOperation, 'id' | 'at' | 'order' | 'displayOrder' | 'kind'>[]
  original?: OriginalChangeTime
}

/** A lone earlier import can have a negative placement rank. */
export function entryNumber(operation: Pick<WorkshopOperation, 'order' | 'displayOrder'>) {
  return operation.displayOrder ?? Math.max(1, operation.order)
}

interface LocalCandidate {
  at: string
  offsetSeconds: number
}

type TimeError = 'invalid' | 'gap' | 'fold' | 'chooseActivity' | 'missingEnd' | 'future' | 'orderChanged'

export type ResolvedChangeTime =
  | { ok: true; at: string; anchor?: WorkshopAnchor; beforeId?: string }
  | { ok: false; error: TimeError; candidates?: LocalCandidate[] }

const hourMs = 3_600_000

function timestampParts(at: string): [number, number] {
  const epoch = Date.parse(at)
  const fraction = at.match(/\.(\d+)(?:Z|[+-]\d\d:\d\d)$/i)?.[1] ?? ''
  return [epoch, Number(fraction.padEnd(9, '0').slice(3, 9))]
}

export function compareChangeInstants(a: string, b: string) {
  const [aMs, aRemainder] = timestampParts(a)
  const [bMs, bRemainder] = timestampParts(b)
  return aMs - bMs || aRemainder - bRemainder
}

/** Whether a workshop instant is known and not in the future. */
export function isPastInstant(at: string | undefined, now = new Date()) {
  return !!at && Number.isFinite(Date.parse(at)) && compareChangeInstants(at, now.toISOString()) <= 0
}

/**
 * Resolves a local date and clock reading with explicit handling of repeated and skipped times. A date without a
 * clock reading is the first instant of that local day, also where the clock skips or repeats midnight.
 */
export function resolveLocalInstant(
  date: string,
  time: string,
  zone: string,
  offsetSeconds?: number,
): ResolvedChangeTime {
  if (!isWorkshopDay(date) || !/^(?:([01]\d|2[0-3]):[0-5]\d(?::[0-5]\d)?)?$/.test(time)) {
    return { ok: false, error: 'invalid' }
  }
  if (!time) {
    const midnight = resolveLocalInstant(date, '00:00', zone)
    if (midnight.ok) return midnight
    return { ok: true, at: midnight.candidates?.[0].at ?? afterGap(date, zone) }
  }
  const wall = `${date}T${time.length === 5 ? `${time}:00` : time}`
  const naive = Date.parse(`${wall}Z`)
  const wallAt = wallClock(zone)
  const offsetAt = (instant: number) => wallAt(instant) - instant
  // Sample both sides of any nearby offset transition, including changes
  // that shift by less than an hour or skip a calendar day.
  const offsets = new Set<number>()
  for (let hours = -36; hours <= 36; hours += 6) offsets.add(offsetAt(naive + hours * hourMs))
  const candidates = [...offsets]
    .flatMap(offset => {
      const ms = naive - offset
      return offsetAt(ms) === offset ? [{ at: new Date(ms).toISOString(), offsetSeconds: offset / 1000 }] : []
    })
    .sort((a, b) => a.at.localeCompare(b.at))
  if (!candidates.length) return { ok: false, error: 'gap' }
  const selected = candidates.length === 1 ? candidates[0] : candidates.find(c => c.offsetSeconds === offsetSeconds)
  return selected ? { ok: true, at: selected.at } : { ok: false, error: 'fold', candidates }
}

/** The wall reading at an instant, written as if it were UTC so that readings can be compared. */
function wallClock(zone: string) {
  const formatter = wallFormatter(zone)
  return (instant: number) => Date.parse(`${formatter.format(instant).replace(' ', 'T')}Z`)
}

/** The instant at which the clock jumps over the midnight that starts this day. */
function afterGap(date: string, zone: string) {
  const midnight = Date.parse(`${date}T00:00:00Z`)
  const wallAt = wallClock(zone)
  let before = midnight - 36 * hourMs
  let after = midnight + 36 * hourMs
  while (after - before > 1000) {
    const middle = Math.floor((before + after) / 2000) * 1000
    if (wallAt(middle) < midnight) before = middle
    else after = middle
  }
  return new Date(after).toISOString()
}

/** The recorded time of an entry, for a change that leaves it as it is. */
export function keptTime({ at, anchor, drifted }: OriginalChangeTime): Extract<ResolvedChangeTime, { ok: true }> {
  return { ok: true, at, anchor: drifted ? undefined : anchor }
}

/**
 * The instant a time field stands for. An entry recorded at the start or end of an activity stays tied to it for as
 * long as its instant stays the same, whatever else is edited and however that instant was entered.
 */
export function resolveChangeTime(
  value: ChangeTimeValue,
  { zone, activities, operations, original }: ChangeTimeContext,
  now = new Date(),
): ResolvedChangeTime {
  let resolved: ResolvedChangeTime
  if (value.mode === 'date' || value.mode === 'dateOnly') {
    if (value.mode === 'date' && !value.time) return { ok: false, error: 'invalid' }
    resolved = resolveLocalInstant(
      value.date ?? '',
      value.mode === 'dateOnly' ? '' : (value.time ?? ''),
      zone,
      value.offsetSeconds,
    )
  } else if (value.mode === 'before' || value.mode === 'after') {
    const activity = activities?.find(item => item.id === value.activityId)
    if (!activity) return { ok: false, error: 'chooseActivity' }
    const before = value.mode === 'before'
    const at = before ? activity.startedAt : activity.endedAt
    if (!at) return { ok: false, error: before ? 'invalid' : 'missingEnd' }
    resolved = { ok: true, at, anchor: { activityId: activity.id, boundary: before ? 'start' : 'end' } }
  } else if (value.mode === 'original') {
    if (!original) return { ok: false, error: 'invalid' }
    // Keeping the same instant without a beforeId preserves the original journal order.
    resolved = keptTime(original)
  } else {
    resolved = { ok: true, at: now.toISOString() }
  }
  if (!resolved.ok) return resolved
  if (!Number.isFinite(Date.parse(resolved.at))) return { ok: false, error: 'invalid' }
  if (compareChangeInstants(resolved.at, now.toISOString()) > 0) return { ok: false, error: 'future' }
  if (original && !resolved.anchor && compareChangeInstants(resolved.at, original.at) === 0)
    resolved.anchor = keptTime(original).anchor
  if (!value.beforeId) return resolved
  const operation = operations?.find(item => item.id === value.beforeId)
  if (!operation || compareChangeInstants(operation.at, resolved.at) !== 0) {
    return { ok: false, error: 'orderChanged' }
  }
  return { ...resolved, beforeId: value.beforeId }
}

/** A wall time that carries seconds other than zero, e.g. typed with seconds or taken from an existing change. */
export function withSeconds(time?: string) {
  return !!time && /^\d\d:\d\d:\d\d$/.test(time) && !time.endsWith(':00')
}
