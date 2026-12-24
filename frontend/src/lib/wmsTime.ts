import { dateFormat } from '@/lib/format'

// Reads the times a map service (WMS) can draw a map for: a list of values, of
// intervals `start/end/period` or of both, as in annex D of its standard.

/** How exactly a time is given. */
type Precision = 'year' | 'month' | 'day' | 'time'

export interface TimeStep {
  /** As the service expects it. */
  value: string
  /** Its beginning in milliseconds since 1970. */
  at: number
  precision: Precision
}

/** Most steps to choose from. */
export const MAX_STEPS = 1000

/** Most characters of a list that are read, from its end, where the newest times usually are. */
const MAX_LISTED = 1_000_000

const PRECISIONS: readonly Precision[] = ['year', 'month', 'day', 'time']

const TIME_VALUE =
  /^(\d{4})(?:-(\d\d)(?:-(\d\d)(?:T(\d\d)(?::?(\d\d)(?::?(\d\d(?:\.\d+)?))?)?(Z|[+-]\d\d(?::?\d\d)?)?)?)?)?$/i

function zoneOffset(zone: string | undefined): number {
  if (!zone || zone.toUpperCase() === 'Z') return 0
  const minutes = Number(zone.slice(1, 3)) * 60 + Number(zone.slice(3).replace(':', ''))
  return (zone.startsWith('-') ? -minutes : minutes) * 60_000
}

/** A single time, null when it is not one. Without a zone it is in UTC. */
function parseTime(value: string): TimeStep | null {
  const match = TIME_VALUE.exec(value)
  if (!match) return null
  const [, year, month, day, hour, minute, second, zone] = match
  const midnight = Date.UTC(Number(year), Number(month ?? 1) - 1, Number(day ?? 1))
  // A day that the month does not have would end up in the next one.
  if (new Date(midnight).toISOString().slice(0, 10) !== `${year}-${month ?? '01'}-${day ?? '01'}`) return null
  if (Number(hour ?? 0) > 23 || Number(minute ?? 0) > 59 || Number(second ?? 0) >= 60) return null
  const seconds = (Number(hour ?? 0) * 60 + Number(minute ?? 0)) * 60 + Number(second ?? 0)
  return {
    value,
    at: midnight + Math.round(seconds * 1000) - zoneOffset(zone),
    precision: PRECISIONS[[month, day, hour].filter(Boolean).length],
  }
}

interface Period {
  months: number
  milliseconds: number
  precision: Precision
}

const PERIOD = /^P(?:(\d+)Y)?(?:(\d+)M)?(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$/i

/** The distance between two times, null for a continuous interval and for anything else. */
function parsePeriod(value: string): Period | null {
  const match = PERIOD.exec(value)
  if (!match) return null
  const [years, months, weeks, days, hours, minutes, seconds] = match.slice(1).map(part => Number(part ?? 0))
  const time = Math.round(((hours * 60 + minutes) * 60 + seconds) * 1000)
  const period: Period = {
    months: years * 12 + months,
    milliseconds: (weeks * 7 + days) * 86_400_000 + time,
    precision: time > 0 ? 'time' : weeks + days > 0 ? 'day' : months > 0 ? 'month' : 'year',
  }
  return period.months + period.milliseconds > 0 ? period : null
}

/** The time `count` periods after `start`. A month that is too short ends the date on its last day. */
function addPeriods(start: number, { months, milliseconds }: Period, count: number): number {
  const date = new Date(start)
  if (months > 0) {
    const day = date.getUTCDate()
    date.setUTCDate(1)
    date.setUTCMonth(date.getUTCMonth() + months * count)
    const days = new Date(Date.UTC(date.getUTCFullYear(), date.getUTCMonth() + 1, 0)).getUTCDate()
    date.setUTCDate(Math.min(day, days))
  }
  return date.getTime() + milliseconds * count
}

/** A calculated time, written as exactly as `like`, but not less exactly than it is. */
function writeTime(at: number, precision: Precision, like = ''): TimeStep {
  const text = new Date(at).toISOString()
  if (precision !== 'time') return { value: text.slice(0, { year: 4, month: 7, day: 10 }[precision]), at, precision }
  const withoutFraction = like.includes('.') ? text : text.replace('.000Z', 'Z')
  const value = /T\d\d:\d\d(?!:)/i.test(like) ? withoutFraction.replace(/(T\d\d:\d\d):00Z$/, '$1Z') : withoutFraction
  return { value: /T[\d:.]+$/i.test(like) ? value.replace('Z', '') : value, at, precision }
}

const morePrecise = (a: Precision, b: Precision): Precision =>
  PRECISIONS[Math.max(PRECISIONS.indexOf(a), PRECISIONS.indexOf(b))]

/** Most times that are looked at. Intervals can overlap, so thousands of them may have the same ones. */
const MAX_LOOKED_AT = 100_000

/** Times that differ for the user, at most as many as can be chosen. */
class NewestSteps {
  private lookedAt = 0
  private steps = new Map<string, TimeStep>()
  private oldest = -Infinity

  /** False when enough newer ones are known. */
  accepts(at: number): boolean {
    this.lookedAt++
    return at > this.oldest && this.lookedAt <= MAX_LOOKED_AT
  }

  /** `write` is called only for a time that is not known yet. */
  add(at: number, precision: Precision, write: () => TimeStep): void {
    const key = `${at}/${precision}`
    if (at <= this.oldest || this.steps.has(key)) return
    this.steps.set(key, write())
    // Sorting them for each new one would take long.
    if (this.steps.size >= 2 * MAX_STEPS) this.shorten()
  }

  /** The newest first. */
  shorten(): TimeStep[] {
    const newest = [...this.steps].sort(([, a], [, b]) => b.at - a.at).slice(0, MAX_STEPS)
    this.steps = new Map(newest)
    if (newest.length === MAX_STEPS) this.oldest = newest[MAX_STEPS - 1][1].at
    return newest.map(([, step]) => step)
  }
}

/** Adds the last times of an interval. */
function addInterval(steps: NewestSteps, { start, period }: NonNullable<Entry['interval']>, end: TimeStep): void {
  const precision = morePrecise(start.precision, period.precision)
  // The shortest month has 28 days, so the last step is not beyond this one.
  const shortest = period.months * 28 * 86_400_000 + period.milliseconds
  let last = 0
  let beyond = Math.floor((end.at - start.at) / shortest) + 1
  while (beyond - last > 1) {
    const middle = Math.floor((last + beyond) / 2)
    if (addPeriods(start.at, period, middle) <= end.at) last = middle
    else beyond = middle
  }
  for (let count = last; count > 0 && last - count < MAX_STEPS; count--) {
    const at = addPeriods(start.at, period, count)
    if (!steps.accepts(at)) return
    steps.add(at, precision, () => writeTime(at, precision, start.value))
  }
  if (last < MAX_STEPS) steps.add(start.at, start.precision, () => start)
}

/** An entry of the list: a single time, or an interval with the distance between its times. */
interface Entry {
  end: TimeStep
  interval?: { start: TimeStep; period: Period }
}

function parseEntry(entry: string, now: number): Entry[] {
  const [first, last, distance = ''] = entry.split('/').map(part => part.trim())
  if (last === undefined) {
    // The word for the current state is none: it can always be chosen.
    const end = parseTime(first)
    return end ? [{ end }] : []
  }
  // An interval cannot begin with the present: no time calculated from it would be one of the service.
  const start = parseTime(first)
  const end = /^(?:current|present|now)$/i.test(last) ? writeTime(now, 'time') : parseTime(last)
  if (!start || !end || end.at < start.at) return []
  const period = parsePeriod(distance)
  if (period) return [{ end, interval: { start, period } }]
  // Of a continuous interval only the ends are named. The present is no time the service has an image for.
  return [first, last].flatMap(value => parseTime(value) ?? []).map(step => ({ end: step }))
}

/** The times that a service lists, the newest first and at most `MAX_STEPS`. */
export function parseTimes(listed: string, now: number): TimeStep[] {
  // The first entry of a shortened list may lack its beginning.
  const read = listed.length > MAX_LISTED ? listed.slice(-MAX_LISTED).replace(/^[^,]*,/, '') : listed
  const entries = [...new Set(read.split(',').map(entry => entry.trim()))]
    .flatMap(entry => parseEntry(entry, now))
    .sort((a, b) => b.end.at - a.end.at)
  const steps = new NewestSteps()
  for (const { end, interval } of entries) {
    if (!steps.accepts(end.at)) break
    if (interval) addInterval(steps, interval, end)
    else steps.add(end.at, end.precision, () => end)
  }
  return steps.shorten()
}

/** The nearest earlier and later time. Without a chosen one the map shows the current state. */
export function neighbours(
  steps: TimeStep[],
  chosen: TimeStep | null,
  now: number,
): { earlier: TimeStep | undefined; later: TimeStep | undefined } {
  const at = chosen?.at ?? now
  return {
    earlier: steps.find(step => (chosen ? step.at < at : step.at <= at)),
    later: steps.filter(step => step.at > at).at(-1),
  }
}

/** Most steps on the slider and in an animation. */
const WINDOW_STEPS = 24

/** The times around `at`, the oldest first: as many before it as after it, more on one side when the other has fewer. */
export function timesAround(steps: TimeStep[], at: number): TimeStep[] {
  const later = steps.filter(step => step.at > at).length
  const end = Math.min(steps.length, Math.max(later - WINDOW_STEPS / 2, 0) + WINDOW_STEPS)
  return steps.slice(Math.max(end - WINDOW_STEPS, 0), end).reverse()
}

/** Texts for times: those with a time of day in the zone of the browser, dates as the service means them. */
export function timeFormatter(language: string): (step: TimeStep) => string {
  const options: Record<Precision, Intl.DateTimeFormatOptions> = {
    year: { year: 'numeric', timeZone: 'UTC' },
    month: { year: 'numeric', month: 'long', timeZone: 'UTC' },
    day: { year: 'numeric', month: '2-digit', day: '2-digit', timeZone: 'UTC' },
    time: { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' },
  }
  const formats = new Map(PRECISIONS.map(precision => [precision, dateFormat(options[precision], undefined, language)]))
  const withSeconds = dateFormat({ ...options.time, second: '2-digit' }, undefined, language)
  return ({ at, precision }) =>
    (precision === 'time' && at % 60_000 !== 0 ? withSeconds : formats.get(precision)!).format(at)
}

/**
 * Shorter texts for the two ends of a section, where the full time of a step is
 * shown elsewhere: without the year within one year, and without the date
 * within one day.
 */
export function endFormatter(language: string, first: TimeStep, last: TimeStep): (step: TimeStep) => string {
  if (first.precision !== 'time' || last.precision !== 'time') return timeFormatter(language)
  const [from, to] = [new Date(first.at), new Date(last.at)]
  const sameDay = from.toDateString() === to.toDateString()
  const format = dateFormat(
    {
      ...(from.getFullYear() !== to.getFullYear() && { year: 'numeric' }),
      ...(!sameDay && { month: '2-digit', day: '2-digit' }),
      hour: '2-digit',
      minute: '2-digit',
    },
    undefined,
    language,
  )
  return ({ at }) => format.format(at)
}
