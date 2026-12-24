import { isSupportedLanguage, type SupportedLanguage } from '@/i18n/languages'
import { i18n } from '@/i18n/i18n'
import { GENERATED_SPORT_DEFS } from '@/lib/generatedSportTaxonomy'
import {
  distanceInputUnit,
  distanceToDisplayValue,
  temperatureDisplayUnit,
  temperatureToDisplayValue,
} from '@/lib/units'
import templateScalars from './templateScalars.json'
import { fmtDate } from '@/lib/format'

export interface TemplatePreviewOptions {
  locale?: string
  units?: string
  multiline?: boolean
}

export const templateTokens: readonly string[] = [
  'city',
  'country',
  'sport',
  'weekday',
  'distance_km',
  'elevation_gain',
  'duration',
  'distance',
  'sport_label',
  'avg_temp',
  ...templateScalars,
]

const known = new Set(templateTokens)
const tokenPattern = /\{([^}]+)\}/g

export function unknownTemplateTokens(tmpl: string): string[] {
  const unknown = new Set<string>()
  for (const [, body] of tmpl.matchAll(tokenPattern)) {
    const name = body.split('|', 1)[0].trim()
    if (!known.has(name)) unknown.add(name)
  }
  return [...unknown]
}

function cleanLine(line: string) {
  return line
    .replace(/[\p{Cc}\s]/gu, ' ')
    .replace(/\( *\)/g, '')
    .replace(/ +/g, ' ')
    .trim()
}

function weekday(start: unknown, zone: unknown, locale: SupportedLanguage): string {
  const instant = start instanceof Date ? start : new Date(typeof start === 'string' ? start : '')
  if (!Number.isFinite(instant.getTime()) || instant.getTime() === Date.parse('0001-01-01T00:00:00Z')) return ''
  const timeZone = typeof zone === 'string' ? zone.trim() : ''
  const utc = (date: Date) => fmtDate(date, { weekday: 'long', timeZone: 'UTC' }, undefined, locale)
  const offset = /^(?:UTC)?([+-])(\d{2}):(\d{2})$/.exec(timeZone)
  if (offset) {
    const [, sign, hours, minutes] = offset
    const total = Number(hours) * 60 + Number(minutes)
    if (Number(minutes) >= 60 || total > 14 * 60) return utc(instant)
    return utc(new Date(instant.getTime() + (sign === '-' ? -1 : 1) * total * 60000))
  }
  if (!timeZone || /^[+-]/.test(timeZone)) return utc(instant)
  try {
    return fmtDate(instant, { weekday: 'long', timeZone }, undefined, locale)
  } catch {
    return utc(instant)
  }
}

function scalar(value: unknown): string {
  switch (typeof value) {
    case 'string':
    case 'boolean':
      return String(value)
    case 'number':
      return Number.isFinite(value) ? String(value) : ''
    default:
      return ''
  }
}

function numeric(value: unknown): number | undefined {
  const n = typeof value === 'string' && value.trim() ? Number(value) : value
  return typeof n === 'number' && Number.isFinite(n) ? n : undefined
}

function rounded(value: number): number {
  return Math.sign(value) * Math.round(Math.abs(value))
}

function decimal(n: number, locale: SupportedLanguage): string {
  const value = rounded(n * 10)
  const text = (value / 10).toFixed(1)
  return locale === 'en' ? text : text.replace('.', ',')
}

// Receives the same projected activity values as the server renderer.
export function templatePreview(tmpl: string, ctx: Record<string, unknown>, opts: TemplatePreviewOptions = {}): string {
  const lang = opts.locale?.toLowerCase().split(/[-_]/)[0] ?? ''
  const locale = isSupportedLanguage(lang) ? lang : 'de'
  const units = opts.units === 'imperial' ? 'imperial' : 'metric'

  function render(key: string): string {
    if (!known.has(key)) return ''
    switch (key) {
      case 'city':
        return scalar(ctx.start_city)
      case 'country':
        return scalar(ctx.start_country)
      case 'sport':
        return scalar(ctx.sport_type)
      case 'sport_label': {
        const sport = typeof ctx.sport_type === 'string' ? ctx.sport_type : ''
        return GENERATED_SPORT_DEFS.find(def => def.sportType === sport)?.labels[locale] ?? sport
      }
      case 'weather_condition': {
        const value = scalar(ctx.weather_condition)
        const labels = i18n.getResource(locale, 'translation', 'ruleEditor.optionLabels.weather')
        return labels && Object.hasOwn(labels, value) && typeof labels[value] === 'string' ? labels[value] : ''
      }
      case 'weekday':
        return weekday(ctx.started_at, ctx.timezone, locale)
      case 'distance_km':
      case 'distance': {
        const meters = numeric(ctx.distance_m)
        if (meters === undefined) return ''
        if (key === 'distance_km') {
          const km = meters > 0 && meters < 1000 ? decimal(meters / 1000, 'en') : rounded(meters / 1000)
          return `${km} km`
        }
        return `${decimal(distanceToDisplayValue(meters, units), locale)} ${distanceInputUnit(units)}`
      }
      case 'avg_temp': {
        const temp = numeric(ctx.weather_temp_c) ?? numeric(ctx.avg_temperature_c)
        if (temp === undefined) return ''
        return `${decimal(temperatureToDisplayValue(temp, units), locale)} ${temperatureDisplayUnit(units)}`
      }
      case 'duration': {
        const seconds = numeric(ctx.moving_time_s)
        if (seconds === undefined) return ''
        const minutes = Math.trunc(seconds / 60)
        return minutes >= 60 ? `${Math.trunc(minutes / 60)}h${String(minutes % 60).padStart(2, '0')}m` : `${minutes}m`
      }
      case 'elevation_gain': {
        const gain = numeric(ctx.elevation_gain_m)
        if (gain === undefined) return ''
        // The legacy zero-decimal format rounds exact ties to even.
        const lower = Math.floor(gain)
        return String(gain - lower === 0.5 && lower % 2 === 0 ? lower : Math.round(gain))
      }
      case 'tss': {
        const load = numeric(ctx.tss)
        return load === undefined ? '' : String(rounded(load))
      }
      default:
        return scalar(ctx[key])
    }
  }

  const rendered = tmpl.replace(tokenPattern, (_, body: string) => {
    const sep = body.indexOf('|')
    const key = sep === -1 ? body : body.slice(0, sep)
    const value = render(key.trim())
    return value.trim() ? value : sep === -1 ? '' : body.slice(sep + 1)
  })
  const cleaned = opts.multiline
    ? rendered
        .split(/\r\n?|\n/)
        .map(cleanLine)
        .join('\n')
        .trim()
    : cleanLine(rendered)
  return Array.from(cleaned)
    .slice(0, opts.multiline ? 4000 : 255)
    .join('')
    .trimEnd()
}
