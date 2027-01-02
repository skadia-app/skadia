import type { TFunction } from 'i18next'
import { workshopSportText } from '@/components/gear/workshop/identityChanges'
import { fieldValueText } from '@/components/gear/workshop/partFields'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { careRule } from '@/components/gear/workshop/maintenance/conditionText'
import { partPositionLabel, statusLabel } from '@/components/gear/workshop/partPresentation'
import { type LocalizedString, localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateTimeSeconds, fmtDuration, fmtNumber } from '@/lib/format'
import { isRecord } from '@/lib/isRecord'
import { textValue } from '@/lib/textValue'
import type { UnitFormatters } from '@/lib/useUnitFormatters'

const key = 'chatPage.confirm.preview.workshop'

type DateText = (value: unknown) => string

export function formatWorkshopPreview(
  preview: Record<string, unknown>,
  t: TFunction,
  units: UnitFormatters,
  locale: string,
): string {
  const zone = textValue(preview.zone)
  const date: DateText = value => fmtDateTimeSeconds(textValue(value), zone, locale)
  const restated = new Set(
    records(preview.changes).flatMap(c => (c.kind === 'status' && isRecord(c.target) ? [textValue(c.target.id)] : [])),
  )
  const installations = records(preview.installations)
  const lines = [
    ...changeLines(preview.changes, t, locale, zone, date),
    ...records(preview.removals).flatMap(r =>
      removalLines(r, restated.has(textValue(r.partId)), t, locale, date, units),
    ),
    ...installations.flatMap(mount => installationLines(mount, t, locale, date, units)),
    ...records(preview.uses).map(use => useLine(use, t, locale, date)),
  ]
  if (installations.length) lines.push(t(`${key}.counts`))
  return lines.length ? lines.join('\n') : t(`${key}.unchanged`)
}

function removalLines(
  removal: Record<string, unknown>,
  restated: boolean,
  t: TFunction,
  locale: string,
  date: DateText,
  units: UnitFormatters,
) {
  const part = textValue(removal.part)
  const text = removal.carried ? 'carried' : 'removed'
  const lines = [
    t(removal.sinceUnknown ? `${key}.${text}Unknown` : `${key}.${text}`, {
      part,
      place: mountingPlace(removal, locale),
      since: date(removal.since),
      until: date(removal.until),
    }),
  ]
  if (
    typeof removal.activities === 'number' &&
    typeof removal.distanceM === 'number' &&
    typeof removal.movingTimeS === 'number'
  ) {
    const usage = removal.estimated ? 'usageEstimated' : removal.atLeast ? 'usageAtLeast' : 'usage'
    lines.push(
      t(`${key}.${usage}`, {
        activities: fmtNumber(removal.activities),
        distance: units.formatDistance(removal.distanceM),
        time: fmtDuration(removal.movingTimeS),
      }),
    )
  }
  const state = textValue(removal.state)
  if (state && !restated) lines.push(t(`${key}.outcome`, { part, state: t(statusLabel(state)) }))
  return lines
}

/** Where a part counts beyond its own installation: on the equipment of its assembly, or inside a new one. */
function useLine(use: Record<string, unknown>, t: TFunction, locale: string, date: DateText) {
  return t(use.until ? `${key}.usedUntil` : `${key}.used`, {
    part: textValue(use.part),
    place: mountingPlace(use, locale),
    since: date(use.since),
    until: date(use.until),
  })
}

function installationLines(
  mount: Record<string, unknown>,
  t: TFunction,
  locale: string,
  date: DateText,
  units: UnitFormatters,
) {
  const lines = [
    t(`${key}.installed`, {
      part: textValue(mount.part),
      place: mountingPlace(mount, locale),
      since: date(mount.since),
    }),
  ]
  const names = detailNames(mount.other)
  if (names) lines.push(t(`${key}.other`, { names }))
  for (const interval of records(mount.intervals))
    lines.push(t(`${key}.intervals`, { name: textValue(interval.name), rule: intervalRule(interval, units, t) }))
  for (const fill of records(mount.fills))
    lines.push(t(fill.kind === 'keepFill' ? `${key}.keepFill` : `${key}.discardFill`, { name: textValue(fill.name) }))
  return lines
}

function intervalRule(interval: Record<string, unknown>, units: UnitFormatters, t: TFunction) {
  const conditions = records(interval.conditions).flatMap(({ metric, limit, lead }) =>
    typeof metric === 'string' && typeof limit === 'number'
      ? [{ metric, limit, lead: typeof lead === 'number' ? lead : undefined }]
      : [],
  )
  const warningPercent = typeof interval.warningPercent === 'number' ? interval.warningPercent : undefined
  return careRule({ conditions, warningPercent }, units, t)
}

function changeLines(changes: unknown, t: TFunction, locale: string, zone: string, date: DateText) {
  const lines: string[] = []
  for (const change of records(changes)) {
    // A mounting, and the intervals it continues, appear with the installation.
    if (change.kind === 'move' || (change.kind === 'service' && change.after)) continue
    lines.push(t(`${key}.effective`, { name: textValue(change.name), time: date(change.at), zone }))
    if (change.kind === 'status') {
      lines.push(`${t(statusLabel(textValue(change.before)))} → ${t(statusLabel(textValue(change.after)))}`)
    } else if (change.kind === 'edit') {
      lines.push(...editedFields(change, t, locale))
    }
    const names = detailNames(change.related)
    if (names) lines.push(t(change.kind === 'service' ? `${key}.tasks` : `${key}.members`, { names }))
  }
  return lines
}

function detailNames(value: unknown) {
  return records(value)
    .map(detail => textValue(detail.name))
    .filter(Boolean)
    .join(', ')
}

function editedFields(change: Record<string, unknown>, t: TFunction, locale: string) {
  const labels: Record<string, string> = {
    name: t('chatPage.confirm.preview.name'),
    brand: t('gearPages.form.brand'),
    model: t('gearPages.form.model'),
    notes: t('gearPages.form.notes'),
    attributes: t('workshop.catalog.attributes'),
    serialNumber: t('gearPages.components.serialNumber'),
    applicableSportPredicates: t('gearPages.form.defaultSports'),
  }
  const before = isRecord(change.before) ? change.before : {}
  const after = isRecord(change.after) ? change.after : {}
  const language = supportedLanguageFrom(locale)
  const schema = getActiveSchema()
  const value = (field: string, raw: unknown) => {
    if (field === 'applicableSportPredicates')
      return (
        records(raw)
          .map(sport =>
            workshopSportText(
              textValue(sport.sport_type),
              textValue(sport.sub_type) || null,
              isRecord(sport.modifiers) ? sport.modifiers : undefined,
              t,
              language,
            ),
          )
          .join(' · ') || '—'
      )
    if (field === 'attributes' && isRecord(raw))
      return (
        Object.entries(raw)
          .map(([name, v]) => {
            const attr = schema.attributes.find(item => item.key === name)
            return [
              attr ? gearSchemaLabel(attr, language) : name,
              fieldValueText(v, attr, k => optionSetOptions(schema, k), t, language),
            ].join(' ')
          })
          .join(' · ') || '—'
      )
    return fieldValueText(raw, undefined, () => [], t, language) || '—'
  }
  return Object.keys({ ...before, ...after }).map(
    field => `${labels[field] ?? field} · ${value(field, before[field])} → ${value(field, after[field])}`,
  )
}

function mountingPlace(mount: Record<string, unknown>, locale: string) {
  const position = textValue(mount.position)
  const language = supportedLanguageFrom(locale)
  const labels = isRecord(mount.positionLabels) ? (mount.positionLabels as LocalizedString) : undefined
  const place =
    localizeString(labels, language) ||
    (position && partPositionLabel(position, undefined, language, getActiveSchema()))
  return [textValue(mount.gear), textValue(mount.parent), place].filter(Boolean).join(' · ')
}

function records(raw: unknown): Record<string, unknown>[] {
  return Array.isArray(raw) ? raw.filter(isRecord) : []
}
