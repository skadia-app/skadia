import { i18n } from '@/i18n/i18n'
import { parseLocalISO } from '@/lib/dateUtils'
import { isSupportedLanguage, localeForLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { formatDisplayNumber } from '@/lib/units'
import { de, enUS, es, fr, it, type Locale } from 'date-fns/locale'

export type DurationStyle = 'clock' | 'hours' | 'human' | 'compact' | 'short' | 'lifetime' | 'abbr' | 'decimal'
export type DateFnsLocale = Locale

export const DEFAULT_LOCALE = localeForLanguage(FALLBACK_LANGUAGE)

const DATE_FNS_LOCALES: Record<SupportedLanguage, Locale> = { de, en: enUS, fr, it, es }

export function activeLocale(): string {
  const baseLanguage = i18n.language?.split('-')[0] ?? ''
  return localeForLanguage(isSupportedLanguage(baseLanguage) ? baseLanguage : FALLBACK_LANGUAGE)
}

// ── Numbers ─────────────────────────────────────────────────────────────────

const numberFormats = new Map<string, Intl.NumberFormat>()

/** The number format of a language; a plain number as options sets the exact number of decimals. */
export function numberFormat(
  options: Intl.NumberFormatOptions | number = {},
  locale: string = activeLocale(),
): Intl.NumberFormat {
  const resolved =
    typeof options === 'number' ? { minimumFractionDigits: options, maximumFractionDigits: options } : options
  const key = `${locale}|${JSON.stringify(resolved)}`
  let format = numberFormats.get(key)
  if (!format) {
    format = new Intl.NumberFormat(locale, resolved)
    numberFormats.set(key, format)
  }
  return format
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
    case 'decimal': {
      const hours = s / 3600
      if (hours >= 1) return `${hours.toFixed(1)} h`
      return `${m} min`
    }
  }
}

/** Format minutes (not seconds) — wrapper around fmtDuration for router/planner use. */
export function fmtDurationMin(minutes: number, style: DurationStyle = 'human'): string {
  return fmtDuration(minutes * 60, style)
}

/** Format meters as km or m. Returns '--' for null/NaN. */
export function fmtDist(m?: number | null): string {
  if (m == null || isNaN(m)) return '—'
  if (m >= 1000) return `${(m / 1000).toFixed(2)} km`
  return `${Math.round(m)} m`
}

// Old DB data may have "UTC+HH:MM" format from before the b2f4b2f6 fix.
// Intl.DateTimeFormat rejects the "UTC" prefix with a RangeError — strip it.
export function normTz(tz: string | null | undefined): string | undefined {
  if (!tz) return undefined
  return tz.replace(/^UTC([+-])/, '$1')
}

/** Format an ISO date string as HH:MM. Optional timezone (IANA or UTC offset). */
export function fmtTime(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleTimeString(locale, opts)
}

/** Format a Date object as HH:MM. Optional timezone (IANA or UTC offset). */
export function fmtTimeFromDate(date: Date, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return date.toLocaleTimeString(locale, opts)
}

/**
 * Format an ISO date string as a full weekday+date string.
 * Optional timezone — avoids date-fns format() which ignores timezone.
 * Example in en-US: "Saturday, March 28, 2026"
 */
export function fmtActivityDate(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = {
    weekday: 'long',
    day: 'numeric',
    month: 'long',
    year: 'numeric',
  }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleDateString(locale, opts)
}

/**
 * Format an ISO date string as short weekday+date.
 * Example in en-US: "Sat, Mar 28, 2026"
 */
export function fmtActivityDateShort(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = {
    weekday: 'short',
    day: 'numeric',
    month: 'short',
    year: 'numeric',
  }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleDateString(locale, opts)
}

/**
 * Format an ISO date string as date + time.
 * Example in en-US: "03/28/2026, 10:15 AM"
 */
export function fmtDateTime(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleString(locale, opts)
}

/**
 * Format an ISO date string as compact numeric date.
 * Example in en-US: "03/28/2026"
 */
export function fmtDateCompact(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = { day: '2-digit', month: '2-digit', year: 'numeric' }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleDateString(locale, opts)
}

/**
 * Format an ISO date string as medium date with abbreviated month.
 * Example in en-US: "Mar 28, 2026"
 */
export function fmtDateMedium(iso: string, timezone?: string | null, locale: string = activeLocale()): string {
  const opts: Intl.DateTimeFormatOptions = { day: 'numeric', month: 'short', year: 'numeric' }
  const tz = normTz(timezone)
  if (tz) opts.timeZone = tz
  return new Date(iso).toLocaleDateString(locale, opts)
}

/**
 * Format a calendar day (YYYY-MM-DD) without a time zone. The year is only shown when it is not the current one.
 * Example in en-US: "Mar 28"
 */
export function fmtDay(day: string, locale: string = activeLocale()): string {
  const date = parseLocalISO(day)
  return date.toLocaleDateString(locale, {
    day: 'numeric',
    month: 'short',
    year: date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric',
  })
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
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(Math.round(v))} W`
}

/** Format an elevation gain value in metres. Returns '—' for null/NaN/zero. */
export function fmtElevation(v: number | null | undefined, locale: string = activeLocale()): string {
  if (v == null || isNaN(v) || v <= 0) return '\u2014'
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: 0 }).format(Math.round(v))} m`
}
