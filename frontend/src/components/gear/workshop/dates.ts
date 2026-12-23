export function workshopDay(zone: string, time = new Date()): string {
  const fields = new Intl.DateTimeFormat('en', {
    timeZone: zone,
    calendar: 'iso8601',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(time)
  const year = fields.find(part => part.type === 'year')?.value.padStart(4, '0')
  const month = fields.find(part => part.type === 'month')?.value
  const day = fields.find(part => part.type === 'day')?.value
  return `${year}-${month}-${day}`
}

export function isWorkshopDay(value: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value) || value.startsWith('0000-')) return false
  const date = new Date(`${value}T00:00:00Z`)
  return Number.isFinite(date.getTime()) && date.toISOString().slice(0, 10) === value
}

/** A local date (YYYY-MM-DD) in the user's language, without moving it into another zone. */
export function formatLocalDay(day: string, locale: string) {
  if (!isWorkshopDay(day)) return undefined
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeZone: 'UTC' }).format(new Date(`${day}T00:00:00Z`))
}

/** Writes an instant as a sortable local reading, `YYYY-MM-DD HH:MM:SS`. */
export function wallFormatter(zone: string) {
  return new Intl.DateTimeFormat('sv-SE', {
    timeZone: zone,
    calendar: 'iso8601',
    numberingSystem: 'latn',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  })
}

export function changeLocalFields(zone: string, at: Date) {
  const [date, time] = wallFormatter(zone).format(at).split(' ')
  return { date, time }
}

/** Whether an instant falls exactly on midnight in the zone, e.g. a booking recorded with a date and no time. */
export function atLocalMidnight(at: string, zone: string) {
  const instant = new Date(at)
  return (
    Number.isFinite(instant.getTime()) &&
    instant.getUTCMilliseconds() === 0 &&
    changeLocalFields(zone, instant).time === '00:00:00'
  )
}

/** The date of an instant, with `time` also its clock time. Without a known zone it is the browser's. */
export function partDate(value: string | Date, zone: string | undefined, locale: string, time = false) {
  const style = { dateStyle: 'medium', timeStyle: time ? 'short' : undefined } as const
  const at = new Date(value)
  try {
    return new Intl.DateTimeFormat(locale, { ...style, timeZone: zone || undefined }).format(at)
  } catch {
    return new Intl.DateTimeFormat(locale, style).format(at)
  }
}

/** Date and time of a recorded entry; an entry at exactly midnight was recorded with its date only. */
export function partInstant(value: string, zone: string, locale: string) {
  return partDate(value, zone, locale, !atLocalMidnight(value, zone))
}

interface ChangeInstantOptions {
  /** Always name the zone, e.g. to tell apart the two occurrences of a repeated local time. */
  zoneName?: boolean
  /** Show only the date for an instant at exactly midnight, the time of an entry recorded with a date only. */
  dayAtMidnight?: boolean
}

/**
 * Date and time of a workshop instant in the workshop zone, to the minute. Seconds appear
 * only for whole-second instants that carry them, i.e. times entered with seconds;
 * recorded "now" instants with sub-second precision are shown to the minute.
 */
export function formatChangeInstant(at: string, locale: string, timeZone: string, options: ChangeInstantOptions = {}) {
  const instant = new Date(at)
  if (!Number.isFinite(instant.getTime())) return at
  if (options.dayAtMidnight && atLocalMidnight(at, timeZone))
    return new Intl.DateTimeFormat(locale, { timeZone, year: 'numeric', month: 'short', day: 'numeric' }).format(
      instant,
    )
  const subSecond = /\.\d*[1-9]/.test(at)
  const seconds = !subSecond && instant.getUTCSeconds() !== 0
  return new Intl.DateTimeFormat(locale, {
    timeZone,
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    ...(seconds ? { second: '2-digit' } : {}),
    ...(options.zoneName ? { timeZoneName: 'short' } : {}),
  }).format(instant)
}
