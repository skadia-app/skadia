import { i18n } from '@/i18n/i18n'
import { parseLocalISO } from '@/lib/dateUtils'
import { isSupportedLanguage, localeForLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { cachedNumberFormat } from '@/lib/numberFormat'
import { formatDisplayNumber } from '@/lib/units'
import { de, enUS, es, fr, it, type Locale } from 'date-fns/locale'

export type DurationStyle = 'clock' | 'hours' | 'human' | 'compact' | 'short' | 'lifetime' | 'abbr'
export type DateFnsLocale = Locale

export const DEFAULT_LOCALE = localeForLanguage(FALLBACK_LANGUAGE)

const DATE_FNS_LOCALES: Record<SupportedLanguage, Locale> = { de, en: enUS, fr, it, es }

export function activeLocale(): string {
  const baseLanguage = i18n.language?.split('-')[0] ?? ''
  return localeForLanguage(isSupportedLanguage(baseLanguage) ? baseLanguage : FALLBACK_LANGUAGE)
}

// ── Numbers ─────────────────────────────────────────────────────────────────

/** The number format of the app language, for input fields and for parts of a number. Visible text uses fmtNumber. */
export function numberFormat(
  options: Intl.NumberFormatOptions | number = {},
  locale: string = activeLocale(),
): Intl.NumberFormat {
  return cachedNumberFormat(options, locale)
}

/**
 * Format a number in the app language, with the typographic minus sign. A plain number as options sets the exact
 * number of decimals: fmtNumber(1234.5, 2) is "1,234.50" in en-US.
 */
export function fmtNumber(
  value: number,
  options: Intl.NumberFormatOptions | number = {},
  locale: string = activeLocale(),
): string {
  return formatDisplayNumber(numberFormat(options, locale), value)
}

/** Join names into a list such as "a, b and c" in the active language. */
export function formatList(items: readonly string[]): string {
  return new Intl.ListFormat(activeLocale(), { style: 'long', type: 'conjunction' }).format(items)
}

export function dateFnsLocaleForLanguage(language: SupportedLanguage): Locale {
  return DATE_FNS_LOCALES[language]
}

/** Format seconds in various styles. Default 'clock' = h:mm:ss / m:ss; 'hours' = h:mm h */
export function fmtDuration(s: number | null | undefined, style: DurationStyle = 'clock'): string {
  if (s == null || isNaN(s)) return '—'
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = Math.floor(s % 60)
  switch (style) {
    case 'clock':
      if (h > 0) return `${h}:${m.toString().padStart(2, '0')}:${sec.toString().padStart(2, '0')}`
      return `${m}:${sec.toString().padStart(2, '0')}`
    case 'hours':
      return `${h}:${m.toString().padStart(2, '0')} h`
    case 'human':
      if (h > 0) return `${h}h ${m.toString().padStart(2, '0')}min`
      return `${m}min`
    case 'compact':
      if (h > 0) return `${h}h ${m}m`
      return `${m} min`
    case 'short':
      if (h > 0) return sec > 0 ? `${h}h ${m}m ${sec}s` : m > 0 ? `${h}h ${m}m` : `${h}h`
      if (m > 0) return sec > 0 ? `${m}m ${sec}s` : `${m} min`
      return `${sec}s`
    case 'abbr':
      if (h > 0) return `${h}h ${m}m`
      if (m > 0) return sec > 0 ? `${m}m ${sec}s` : `${m}m`
      return `${sec}s`
    case 'lifetime':
      // From ten days on the total is shown in days, with the unit word of the active language.
      if (h >= 240) {
        const options = { style: 'unit', unit: 'day', unitDisplay: 'long' } as const
        return fmtNumber(h / 24, { ...options, minimumFractionDigits: 1, maximumFractionDigits: 1 })
      }
      return `${h} h`
  }
}

/** Format minutes (not seconds) — wrapper around fmtDuration for router/planner use. */
export function fmtDurationMin(minutes: number, style: DurationStyle = 'human'): string {
  return fmtDuration(minutes * 60, style)
}

// Old DB data may have "UTC+HH:MM" format from before the b2f4b2f6 fix.
// Intl.DateTimeFormat rejects the "UTC" prefix with a RangeError — strip it.
export function normTz(tz: string | null | undefined): string | undefined {
  if (!tz) return undefined
  return tz.replace(/^UTC([+-])/, '$1')
}

const dateFormats = new Map<string, Intl.DateTimeFormat>()

function createDateFormat(options: Intl.DateTimeFormatOptions, timeZone: string | undefined, locale: string) {
  if (timeZone) {
    try {
      return new Intl.DateTimeFormat(locale, { ...options, timeZone })
    } catch (error) {
      if (!(error instanceof RangeError)) throw error
    }
  }
  return new Intl.DateTimeFormat(locale, options)
}

/**
 * The date format of a language. Without a time zone, dates are shown in the zone of the browser, and so they are for a
 * stored zone the browser does not know. A zone in the options is used as it is and throws when it is unknown.
 */
export function dateFormat(
  options: Intl.DateTimeFormatOptions,
  timezone?: string | null,
  locale: string = activeLocale(),
): Intl.DateTimeFormat {
  const timeZone = normTz(timezone)
  const key = `${locale}|${timeZone ?? ''}|${JSON.stringify(options)}`
  let format = dateFormats.get(key)
  if (!format) {
    format = createDateFormat(options, timeZone, locale)
    dateFormats.set(key, format)
  }
  return format
}

/** An ISO date string, a time in milliseconds or a Date. */
export type DateInput = string | number | Date

/**
 * Format a point in time in the app language. Pass the time zone of the activity for its times (IANA or UTC offset).
 * Returns '—' for an invalid date. For a variant with a name of its own, see the functions below.
 */
export function fmtDate(
  value: DateInput,
  options: Intl.DateTimeFormatOptions,
  timezone?: string | null,
  locale: string = activeLocale(),
): string {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return dateFormat(options, timezone, locale).format(date)
}

/** Format a point in time as HH:MM. */
export function fmtTime(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { hour: '2-digit', minute: '2-digit' }, timezone, locale)
}

/** Format a point in time as HH:MM:SS. */
export function fmtTimeSeconds(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { hour: '2-digit', minute: '2-digit', second: '2-digit' }, timezone, locale)
}

/** Format a point in time as a full weekday and date. Example in en-US: "Saturday, March 28, 2026" */
export function fmtActivityDate(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' }, timezone, locale)
}

/** Format a point in time as short weekday and date. Example in en-US: "Sat, Mar 28, 2026" */
export function fmtActivityDateShort(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' }, timezone, locale)
}

/** Format a point in time as date and time. Example in en-US: "03/28/2026, 10:15 AM" */
export function fmtDateTime(value: DateInput, timezone?: string | null, locale?: string): string {
  const day = { year: 'numeric', month: '2-digit', day: '2-digit' } as const
  return fmtDate(value, { ...day, hour: '2-digit', minute: '2-digit' }, timezone, locale)
}

/** Format a point in time as date and time with abbreviated month. Example in en-US: "Mar 28, 2026, 10:15 AM" */
export function fmtDateTimeMedium(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { dateStyle: 'medium', timeStyle: 'short' }, timezone, locale)
}

/** Format a point in time as date and time with seconds. Example in en-US: "3/28/2026, 10:15:30 AM" */
export function fmtDateTimeSeconds(value: DateInput, timezone?: string | null, locale?: string): string {
  const day = { year: 'numeric', month: 'numeric', day: 'numeric' } as const
  return fmtDate(value, { ...day, hour: 'numeric', minute: 'numeric', second: 'numeric' }, timezone, locale)
}

/** Format a point in time as compact numeric date. Example in en-US: "03/28/2026" */
export function fmtDateCompact(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { day: '2-digit', month: '2-digit', year: 'numeric' }, timezone, locale)
}

/** Format a point in time as short numeric date. Example in en-US: "3/28/2026" */
export function fmtDateNumeric(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { year: 'numeric', month: 'numeric', day: 'numeric' }, timezone, locale)
}

/** Format a point in time as medium date with abbreviated month. Example in en-US: "Mar 28, 2026" */
export function fmtDateMedium(value: DateInput, timezone?: string | null, locale?: string): string {
  return fmtDate(value, { day: 'numeric', month: 'short', year: 'numeric' }, timezone, locale)
}

/**
 * Format a calendar day (YYYY-MM-DD) without a time zone. The year is only shown when it is not the current one.
 * Example in en-US: "Mar 28"
 */
export function fmtDay(day: string, locale?: string): string {
  const date = parseLocalISO(day)
  const year = date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric'
  return fmtDate(date, { day: 'numeric', month: 'short', year }, undefined, locale)
}

/**
 * Format a Date as a `datetime-local` input value (YYYY-MM-DDTHH:MM).
 * Uses local time — suitable for `<input type="datetime-local">` default values.
 */
export function fmtLocalDateTimeInput(d: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

// ── Byte / size formatters ──────────────────────────────────────────────────

const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB'] as const

/** Format a size in bytes, e.g. "4.4 GB". Returns '—' for null, NaN and 0, which stands for an unknown size. */
export function fmtBytes(bytes: number | null | undefined, locale: string = activeLocale()): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) return '—'
  const i = Math.min(BYTE_UNITS.length - 1, Math.max(0, Math.floor(Math.log(bytes) / Math.log(1024))))
  const digits = i === 0 ? 0 : 1
  return `${fmtNumber(bytes / 1024 ** i, { maximumFractionDigits: digits }, locale)} ${BYTE_UNITS[i]}`
}

/** Like fmtBytes, for measured sizes: 0 is a size and not an unknown value. */
export function fmtKnownBytes(bytes: number, locale: string = activeLocale()): string {
  return bytes === 0 ? `0 ${BYTE_UNITS[0]}` : fmtBytes(bytes, locale)
}

// ── User-Agent parsing ─────────────────────────────────────────────────────

/** Extract browser name + version from a User-Agent string. */
export function parseUserAgent(ua: string): string {
  if (!ua) return '—'
  if (/Firefox\//i.test(ua)) {
    const m = ua.match(/Firefox\/([\d.]+)/)
    return m ? `Firefox ${m[1]}` : 'Firefox'
  }
  if (/Edg\//i.test(ua)) {
    const m = ua.match(/Edg\/([\d.]+)/)
    return m ? `Edge ${m[1]}` : 'Edge'
  }
  if (/Chrome\//i.test(ua) && !/Chromium/i.test(ua)) {
    const m = ua.match(/Chrome\/([\d.]+)/)
    return m ? `Chrome ${m[1]}` : 'Chrome'
  }
  if (/Safari\//i.test(ua) && !/Chrome/i.test(ua)) {
    const m = ua.match(/Version\/([\d.]+)/)
    return m ? `Safari ${m[1]}` : 'Safari'
  }
  return ua.length > 60 ? ua.slice(0, 57) + '...' : ua
}

// ── Comparison / summary formatters ──────────────────────────────────────────

/** Format a heart-rate value in bpm. Returns '—' for null/NaN. */
export function fmtHr(v: number | null | undefined): string {
  if (v == null || isNaN(v)) return '\u2014'
  return `${Math.round(v)} bpm`
}

/** Format a power value in Watts. Returns '—' for null/NaN. */
export function fmtPower(v: number | null | undefined, locale: string = activeLocale()): string {
  if (v == null || isNaN(v)) return '\u2014'
  return `${fmtNumber(v, 0, locale)} W`
}
