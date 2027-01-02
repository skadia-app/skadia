import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatWorkshopPreview } from './workshopPreview'
import { renderWriteSummary } from './writeSummary'
import { formatPlannedRoutePreview } from './plannedRoutePreview'
import { formatRoutingVariantPreview } from './routingVariantPreview'
import { recomputeLines, selectionLines } from './selectionPreview'
import type { ToolConfirmRequest } from './ChatToolConfirm'
import { isRecord } from '@/lib/isRecord'
import { textValue } from '@/lib/textValue'
import { fmtDateCompact, fmtDateTime, fmtDateTimeSeconds, fmtNumber } from '@/lib/format'

/** The part of a confirmation that says what would change. */
export type ConfirmSubject = Pick<ToolConfirmRequest, 'tool' | 'summary' | 'summaryParams' | 'preview'>

export interface ConfirmText {
  summary: string
  previewText: string
  rulePreview: Record<string, unknown> | null
}

// Localized summary and preview text of a confirmation card.
export function useConfirmText(request: ConfirmSubject): ConfirmText {
  const { t, i18n } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const locale = i18n.language || 'de'
  const summary = useMemo(() => formatConfirmSummary(request, t, i18n), [request, t, i18n])
  const rulePreview = isRecord(request.preview) && request.preview.kind === 'automation_rule' ? request.preview : null
  const previewText = useMemo(
    () => (rulePreview ? '' : formatPreview(request.preview, t, formatDistance, locale)),
    [formatDistance, locale, request.preview, rulePreview, t],
  )
  return { summary, previewText, rulePreview }
}

export function formatConfirmSummary(
  request: ConfirmSubject,
  t: TFunction,
  i18n: { exists: (key: string) => boolean },
): string {
  const { summary, preview } = request
  if (isRecord(preview) && textValue(preview.kind) === 'external_read') {
    const purpose = textValue(preview.purpose)
    if (purpose === 'live_weather') {
      switch (weatherLookup(preview.query_kind)) {
        case 'current':
          return t('chatPage.confirm.preview.externalRead.summaries.current_weather')
        case 'past':
          return t('chatPage.confirm.preview.externalRead.summaries.past_weather')
      }
      return t('chatPage.confirm.preview.externalRead.summaries.live_weather')
    }
    if (purpose === 'external_geocoding') {
      return t('chatPage.confirm.preview.externalRead.summaries.external_geocoding')
    }
    return t('chatPage.confirm.preview.externalRead.summaries.default')
  }
  if (request.tool === 'record_health_metric' && isRecord(preview) && isRecord(preview.arguments)) {
    const value = healthValue(preview.arguments)
    const params = request.summaryParams
    const text = renderWriteSummary(t, i18n, request.tool, params && value ? { ...params, value } : params, summary)
    return formatHealthSummary(text, preview.arguments, t)
  }
  return renderWriteSummary(t, i18n, request.tool, request.summaryParams, summary)
}

// The card shows the value that is saved, not a rounded one.
const allDecimals = { maximumFractionDigits: 20 }

function healthValue(input: Record<string, unknown>): string | undefined {
  if (typeof input.kg === 'number') return `${fmtNumber(input.kg, { maximumFractionDigits: 3 })} kg`
  if (typeof input.total_minutes === 'number') return `${fmtNumber(input.total_minutes)} min`
  if (typeof input.value_ms === 'number') return `${fmtNumber(input.value_ms, allDecimals)} ms`
  return undefined
}

function formatHealthSummary(text: string, input: Record<string, unknown>, t: TFunction): string {
  const details = [text]
  const key = 'chatPage.confirm.tools.record_health_metric'
  if (typeof input.sleep_start_iso === 'string' && typeof input.sleep_end_iso === 'string')
    details.push(
      t(`${key}.night`, { start: fmtDateTime(input.sleep_start_iso), end: fmtDateTime(input.sleep_end_iso) }),
    )
  if (typeof input.deep_minutes === 'number') details.push(t(`${key}.deep`, { minutes: fmtNumber(input.deep_minutes) }))
  if (typeof input.rem_minutes === 'number') details.push(t(`${key}.rem`, { minutes: fmtNumber(input.rem_minutes) }))
  if (typeof input.body_fat_pct === 'number')
    details.push(t(`${key}.fat`, { percent: fmtNumber(input.body_fat_pct, allDecimals) }))
  if (input.override === true) details.push(t(`${key}.override`))
  return details.join(' · ')
}

// The day that is sent is the UTC day, so the card shows the time in UTC.
function formatUTCTimestamp(raw: string, locale: string): string {
  const parsed = new Date(raw)
  if (Number.isNaN(parsed.getTime())) return raw
  return `${fmtDateTimeSeconds(parsed, 'UTC', locale)} UTC`
}

// Older questions do not say which weather they are about.
function weatherLookup(kind: unknown): 'current' | 'past' | undefined {
  if (kind === 'current_place') return 'current'
  if (kind === 'dated_place' || kind === 'activity_point_time') return 'past'
  return undefined
}

// Recognised by the count of linked recordings, which only a prepared location
// change carries. The names of write tools stay in the rights catalog.
function formatTagLocationPreview(args: unknown, t: TFunction): string | undefined {
  if (!isRecord(args) || typeof args.prepared_assignments !== 'number' || !isRecord(args.fields)) return
  const { lat, lng, ...fields } = args.fields
  const lines = [t('chatPage.confirm.preview.tagLocation.links', { assignments: args.prepared_assignments })]
  if (typeof lat === 'number' && typeof lng === 'number') {
    lines.push(t('chatPage.confirm.preview.tagLocation.coordinates', { latitude: lat, longitude: lng }))
    // Without linked recordings nothing is sent to a weather service.
    if (args.prepared_assignments > 0) lines.push(t('chatPage.confirm.preview.tagLocation.weather'))
  } else if (lat === null && lng === null) {
    lines.push(t('chatPage.confirm.preview.tagLocation.remove'))
  } else {
    return
  }
  const labels: Record<string, string> = {
    name: t('chatPage.confirm.preview.name'),
    color: t('chatPage.confirm.preview.tagLocation.color'),
    text_color: t('chatPage.confirm.preview.tagLocation.textColor'),
    description: t('chatPage.confirm.preview.tagLocation.description'),
    conditions: t('chatPage.confirm.preview.tagLocation.conditions'),
    condition_groups: t('chatPage.confirm.preview.tagLocation.groups'),
    conditions_logic: t('chatPage.confirm.preview.rule.logic'),
  }
  for (const [field, value] of Object.entries(fields)) {
    lines.push(`${labels[field] ?? field}: ${JSON.stringify(value)}`)
  }
  return lines.join('\n')
}

function formatExternalReadPreview(preview: Record<string, unknown>, t: TFunction, locale: string): string {
  const lines: string[] = []
  const purpose = textValue(preview.purpose)
  if (purpose) {
    const purposeLabel = formatExternalReadPurpose(purpose, preview.query_kind, t)
    lines.push(`${t('chatPage.confirm.preview.externalRead.purpose')}: ${purposeLabel}`)
  }
  const provider = textValue(preview.provider)
  if (provider) {
    const model = textValue(preview.model)
    lines.push(`${t('chatPage.confirm.preview.externalRead.provider')}: ${provider}${model ? ` (${model})` : ''}`)
  }
  const query = textValue(preview.query)
  if (query) {
    lines.push(`${t('chatPage.confirm.preview.externalRead.query')}: ${query}`)
  }
  if (typeof preview.lat === 'number' && typeof preview.lng === 'number') {
    lines.push(
      `${t('chatPage.confirm.preview.externalRead.coordinates')}: ${preview.lat.toFixed(4)}, ${preview.lng.toFixed(4)}`,
    )
  } else if (isRecord(preview.near) && typeof preview.near.lat === 'number' && typeof preview.near.lng === 'number') {
    lines.push(
      `${t('chatPage.confirm.preview.externalRead.coordinates')}: ${preview.near.lat.toFixed(4)}, ${preview.near.lng.toFixed(4)}`,
    )
  }
  if (typeof preview.elevation_m === 'number') {
    // Always in meters, as it is sent.
    lines.push(`${t('chatPage.confirm.preview.externalRead.elevation')}: ${fmtNumber(preview.elevation_m)} m`)
  }
  const timeStr = textValue(preview.time)
  if (timeStr) {
    lines.push(`${t('chatPage.confirm.preview.externalRead.time')}: ${formatUTCTimestamp(timeStr, locale)}`)
  }
  return lines.join('\n')
}

function formatPreview(
  preview: unknown,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string {
  if (preview == null) return ''
  if (typeof preview === 'string') return preview
  if (isRecord(preview)) {
    const location = formatTagLocationPreview(preview.arguments, t)
    if (location) return location

    const lines: string[] = []
    const kind = textValue(preview.kind)
    if (kind === 'workshop') return formatWorkshopPreview(preview, t, formatDistance, locale)
    if (kind === 'routing_profile_variant') return formatRoutingVariantPreview(preview, t, locale)
    if (kind === 'planned_route') return formatPlannedRoutePreview(preview, t, formatDistance, locale)
    if (kind === 'external_read') {
      const text = formatExternalReadPreview(preview, t, locale)
      if (text) return text
    }
    const count = preview.activity_count ?? preview.count ?? preview.affected_count
    if (kind) lines.push(`${t('chatPage.confirm.preview.type')}: ${kind}`)
    if (typeof count === 'number') lines.push(`${t('chatPage.confirm.preview.affectedActivities')}: ${count}`)
    const tagName = textValue(preview.tag_name)
    if (tagName) lines.push(`${t('chatPage.confirm.preview.tag')}: ${tagName}`)
    const mode = textValue(preview.mode)
    if (mode) lines.push(`${t('chatPage.confirm.preview.action')}: ${formatMode(mode, t)}`)
    const gearName = textValue(preview.gear_name)
    if (gearName) lines.push(`${t('chatPage.confirm.preview.gear')}: ${gearName}`)
    lines.push(...recomputeLines(preview, t))
    // Only a gear change lists its fields and attribute keys here.
    const changedFields = uniqueStrings(preview.fields, preview.attribute_keys)
    if (changedFields.length > 0) {
      lines.push(`${t('chatPage.confirm.preview.fields')}: ${changedFields.join(', ')}`)
    }
    const routeName = textValue(preview.name)
    if (routeName) lines.push(`${t('chatPage.confirm.preview.name')}: ${routeName}`)
    if (isRecord(preview.criteria)) {
      lines.push(`${t('chatPage.confirm.preview.selection')}:`)
      lines.push(...selectionLines(preview.criteria, t, formatDistance, locale).map(line => `  ${line}`))
    }
    if (Array.isArray(preview.sample_activities) && preview.sample_activities.length > 0) {
      lines.push(`${t('chatPage.confirm.preview.examples')}:`)
      lines.push(
        ...preview.sample_activities
          .slice(0, 5)
          .map(item => `  - ${formatActivitySample(item, t, formatDistance, locale)}`),
      )
    }
    if (Array.isArray(preview.sample_ids) && preview.sample_ids.length > 0) {
      lines.push(`${t('chatPage.confirm.preview.sampleIds')}: ${preview.sample_ids.slice(0, 5).join(', ')}`)
    }
    if (isRecord(preview.cap)) {
      lines.push(`${t('chatPage.confirm.preview.limits')}:`)
      lines.push(formatObjectLines(preview.cap, '  '))
    }
    if (lines.length > 0) return lines.join('\n')
    // Bare IDs tell the user nothing, and the summary names what they stand for.
    if (isRecord(preview.arguments) && Object.keys(preview.arguments).every(key => key.endsWith('_id'))) return ''
  }
  try {
    return JSON.stringify(preview, null, 2)
  } catch {
    return ''
  }
}

function formatMode(mode: string, t: TFunction): string {
  if (mode === 'remove') return t('chatPage.confirm.preview.mode.remove')
  if (mode === 'add') return t('chatPage.confirm.preview.mode.add')
  return mode
}

function formatExternalReadPurpose(purpose: string, kind: unknown, t: TFunction): string {
  if (purpose === 'live_weather') {
    switch (weatherLookup(kind)) {
      case 'current':
        return t('chatPage.confirm.preview.externalRead.purposes.current_weather')
      case 'past':
        return t('chatPage.confirm.preview.externalRead.purposes.past_weather')
    }
    return t('chatPage.confirm.preview.externalRead.purposes.live_weather')
  }
  if (purpose === 'external_geocoding') return t('chatPage.confirm.preview.externalRead.purposes.external_geocoding')
  return purpose
}

function uniqueStrings(...lists: unknown[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const list of lists) {
    if (!Array.isArray(list)) continue
    for (const item of list) {
      const text = textValue(item)
      if (text && !seen.has(text)) {
        seen.add(text)
        out.push(text)
      }
    }
  }
  return out
}

function formatObjectLines(record: Record<string, unknown>, prefix: string): string {
  return Object.entries(record)
    .map(([key, value]) => `${prefix}${key}: ${formatPreviewValue(value)}`)
    .join('\n')
}

function formatPreviewValue(value: unknown): string {
  if (Array.isArray(value)) return value.join(', ')
  if (isRecord(value)) return JSON.stringify(value)
  if (value == null) return '-'
  return String(value)
}

function formatActivitySample(
  value: unknown,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string {
  if (!isRecord(value)) return String(value)
  const title =
    textValue(value.title) ||
    textValue(value.name) ||
    textValue(value.id) ||
    t('chatPage.confirm.preview.activityFallback')
  // Previews stored by older versions hold a day that is already written out.
  const day = textValue(value.date)
  const startedAt =
    textValue(value.started_at) || (/^\d{4}-\d{2}-\d{2}$/.test(day) ? fmtDateCompact(day, 'UTC', locale) : day)
  const sportType = textValue(value.sport_type) || textValue(value.sport)
  const distance =
    typeof value.distance_km === 'number'
      ? formatDistance(value.distance_km * 1000)
      : typeof value.km === 'number'
        ? formatDistance(value.km * 1000)
        : typeof value.distance_m === 'number'
          ? formatDistance(value.distance_m)
          : ''
  return [title, startedAt, sportType, distance].filter(Boolean).join(' · ')
}
