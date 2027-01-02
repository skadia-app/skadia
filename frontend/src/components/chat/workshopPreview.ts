import type { TFunction } from 'i18next'
import { workshopSportText } from '@/components/gear/workshop/identityChanges'
import { fieldValueText } from '@/components/gear/workshop/partFields'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearSchemaLabel, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { knownPositionLabel, statusLabel } from '@/components/gear/workshop/partPresentation'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateTimeSeconds, fmtDuration, fmtNumber } from '@/lib/format'
import { isRecord } from '@/lib/isRecord'
import { textValue } from '@/lib/textValue'

const key = 'chatPage.confirm.preview.workshop'

export function formatWorkshopPreview(
  preview: Record<string, unknown>,
  t: TFunction,
  formatDistance: (meters: number | null | undefined) => string,
  locale: string,
): string {
  const zone = textValue(preview.zone)
  const date = (value: unknown) => fmtDateTimeSeconds(textValue(value), zone, locale)
  const lines = changeLines(preview.changes, t, locale, zone, date)
  for (const removal of records(preview.removals)) {
    lines.push(
      t(removal.carried ? `${key}.carried` : `${key}.removed`, {
        part: textValue(removal.part),
        place: mountingPlace(removal, locale),
        since: date(removal.since),
        until: date(removal.until),
      }),
    )
    if (
      typeof removal.activities === 'number' &&
      typeof removal.distanceM === 'number' &&
      typeof removal.movingTimeS === 'number'
    ) {
      lines.push(
        t(`${key}.usage`, {
          activities: fmtNumber(removal.activities),
          distance: formatDistance(removal.distanceM),
          time: fmtDuration(removal.movingTimeS),
        }),
      )
    }
  }
  for (const mount of records(preview.installations)) {
    lines.push(
      t(`${key}.installed`, {
        part: textValue(mount.part),
        place: mountingPlace(mount, locale),
        since: date(mount.since),
      }),
    )
    const names = detailNames(mount.other)
    if (names) lines.push(t(`${key}.other`, { names }))
  }
  return lines.length ? lines.join('\n') : t(`${key}.unchanged`)
}

function changeLines(changes: unknown, t: TFunction, locale: string, zone: string, date: (value: unknown) => string) {
  const lines: string[] = []
  for (const change of records(changes)) {
    if (change.kind === 'move') continue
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
  return [
    textValue(mount.gear),
    textValue(mount.parent),
    knownPositionLabel(position, undefined, supportedLanguageFrom(locale)) ?? position,
  ]
    .filter(Boolean)
    .join(' · ')
}

function records(raw: unknown): Record<string, unknown>[] {
  return Array.isArray(raw) ? raw.filter(isRecord) : []
}
