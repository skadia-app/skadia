import type { TFunction } from 'i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtNumber } from '@/lib/format'
import { isRecord } from '@/lib/isRecord'
import { getRouteModifierLabels, type RouteModifierKey } from '@/lib/routeModifierLabels'
import { FIELD_METADATA, SURFACE_OPTIONS } from '@/lib/routingProfiles'
import { sportLabel } from '@/lib/sportTaxonomy'
import { textValue } from '@/lib/textValue'

const texts = 'chatPage.confirm.preview.routingProfile'
const editor = 'routePlanner.profileEditor'

function fieldLabel(field: string, t: TFunction): string {
  const known = FIELD_METADATA.find(meta => meta.key === field)
  if (field === 'surface_tendency') return t('routePlanner.suggestion.surfaceLabel')
  if (known) return t(known.labelKey)
  if (field === 'allow_unscaled_via_ferrata') return t(`${editor}.allowUnscaledViaFerrata`)
  if (field === 'snap_threshold_m') return t(`${texts}.snapThreshold`)
  return t(`${editor}.highway.costs.${field}`, { defaultValue: field })
}

function gradeLabel(field: string, value: unknown, t: TFunction): string {
  if (value == null || value === -1) return t(`${texts}.noLimit`)
  if (typeof value !== 'number') return t(`${editor}.notSet`)
  return `${field === 'max_mtb_scale' ? 'S' : 'T'}${value}`
}

function fieldValue(field: string, value: unknown, t: TFunction, locale: string): string {
  if (typeof value === 'boolean') return t(`${editor}.modifierValue.${value ? 'yes' : 'no'}`)
  if (field === 'surface_tendency') {
    const option = SURFACE_OPTIONS.find(item => item.value === (value ?? 'mixed'))
    return option ? t(option.labelKey) : t(`${editor}.notSet`)
  }
  if (field === 'max_sac_scale' || field === 'max_mtb_scale') return gradeLabel(field, value, t)
  if (value === 0 && field === 'max_trail_visibility') return t(`${texts}.noLimit`)
  if (typeof value === 'number') return fmtNumber(value, { maximumFractionDigits: 20 }, locale)
  return t(field.endsWith('_cost') ? `${editor}.blocked` : `${editor}.notSet`)
}

// Everything a new routing profile takes over from its base and what changes.
export function formatRoutingVariantPreview(preview: Record<string, unknown>, t: TFunction, locale: string): string {
  const lines = [`${t('chatPage.confirm.preview.name')}: ${textValue(preview.name)}`]
  if (isRecord(preview.base)) {
    const kind = textValue(preview.base.base_profile)
    lines.push(
      t(preview.base.own === true ? `${texts}.ownBase` : `${texts}.sharedBase`, {
        name: textValue(preview.base.name),
        kind: t(`${editor}.profiles.${kind}.label`, { defaultValue: kind }),
        interpolation: { escapeValue: false },
      }),
    )
  }
  const language = supportedLanguageFrom(locale)
  const sports = (Array.isArray(preview.predicates) ? preview.predicates.filter(isRecord) : []).map(predicate =>
    sportLabel(textValue(predicate.sport), textValue(predicate.sub_type), { mode: 'withParent', language }),
  )
  if (sports.length > 0) lines.push(`${t(`${editor}.sportMapping`)}: ${sports.join(', ')}`)
  const labels = getRouteModifierLabels()
  for (const [key, value] of Object.entries(isRecord(preview.modifier_filters) ? preview.modifier_filters : {})) {
    if (typeof value === 'boolean') {
      lines.push(`${labels[key as RouteModifierKey] ?? key}: ${fieldValue(key, value, t, locale)}`)
    }
  }
  lines.push(`${t(`${texts}.changes`)}:`)
  for (const change of Array.isArray(preview.changes) ? preview.changes.filter(isRecord) : []) {
    const field = textValue(change.field)
    const values = [change.old, change.new].map(value => fieldValue(field, value, t, locale))
    lines.push(`  ${fieldLabel(field, t)}: ${values.join(' → ')}`)
  }
  lines.push(t(`${texts}.notDefault`))
  return lines.join('\n')
}
