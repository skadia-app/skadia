import type { TFunction } from 'i18next'
import type { WorkshopIdentity, WorkshopIdentityInput, WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString } from '@/i18n/localizedString'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { GearApplicableModifierKeys } from '@/lib/generatedGearApplicableModifiers'
import { modifierLabel } from '@/lib/sportModifiers'
import { sportDetailLabel } from '@/lib/sportTaxonomy'
import { weightText } from '@/lib/technicalUnits'
import type { UnitSystem } from '@/lib/units'
import { formatLocalDay } from './dates'
import { metadata } from './editor/catalog'
import { partFieldValues, type PartFieldValue } from './partFields'
import { equipmentTypeLabel, partTypeLabel } from './partPresentation'

/** A value shown by name; two types or templates of the same name are still different ones. */
type IdentityValue = PartFieldValue & { reference?: string }

const sameValue = (a: IdentityValue | undefined, b: IdentityValue | undefined) =>
  a?.value === b?.value && a?.reference === b?.reference

/** The fields of the master data that differ between two states of an entry, with the old and the new value. */
export function identityChanges(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  from: WorkshopIdentity | undefined,
  to: WorkshopIdentity | undefined,
  t: TFunction,
  language: SupportedLanguage,
  units: UnitSystem,
) {
  const [before, after] = [from, to].map(
    identity => new Map(identityValues(schema, row, identity, t, language, units).map(item => [item.key, item])),
  )
  return [...new Map([...after, ...before]).values()].flatMap(({ key, label }) => {
    const old = before.get(key)
    const next = after.get(key)
    return sameValue(old, next) ? [] : [{ key, label, before: old?.value, after: next?.value }]
  })
}

/** Every field of the master data that carries a value, in the order of the form. */
export function identityValues(
  schema: EffectiveGearSchema,
  row: WorkshopRow,
  recorded: WorkshopIdentity | undefined,
  t: TFunction,
  language: SupportedLanguage,
  units: UnitSystem,
): IdentityValue[] {
  const item: WorkshopIdentityInput = metadata({ ...row, identity: recorded })
  // A field the type no longer offers keeps its name through the older record or the catalog.
  const fields = Object.fromEntries(
    Object.keys(item.attributes ?? {}).flatMap(key => {
      const field =
        recorded?.fields?.[key] ?? row.identity?.fields?.[key] ?? schema.attributes?.find(entry => entry.key === key)
      return field ? [[key, field] as const] : []
    }),
  )
  const typed = { ...row, typeKey: item.typeKey, identity: { ...recorded, ...item, fields } as WorkshopIdentity }
  const template =
    recorded?.definition?.template?.key === item.templateKey
      ? recorded?.definition?.template
      : schema.templates?.find(entry => entry.key === item.templateKey)
  const texts: [key: string, label: string, value: string | undefined, reference?: string][] = [
    ['name', 'gearPages.form.name', item.name],
    [
      'typeKey',
      'gearPages.form.type',
      row.target.kind === 'gear' ? equipmentTypeLabel(schema, typed, language) : partTypeLabel(schema, typed, language),
      item.typeKey,
    ],
    [
      'template',
      'workshop.editor.template',
      item.templateKey && localizeString(template?.labels, language),
      item.templateKey,
    ],
    ['brand', 'gearPages.form.brand', item.brand],
    ['model', 'gearPages.form.model', item.model],
    ['condition', 'workshop.editor.condition', item.condition && t(`workshop.editor.${item.condition}`)],
    ['purchasedAt', 'gearPages.form.purchaseDate', item.purchasedAt && formatLocalDay(item.purchasedAt, language)],
    ['weight', 'gearPages.form.weight', item.weightG == null ? undefined : weightText(item.weightG, units, language)],
    ['modifiers', 'gearPages.form.features', modifierTexts(item.modifiers, t, language).join('\n')],
    [
      'sports',
      'gearPages.form.defaultSports',
      item.applicableSportPredicates
        ?.map(({ sport_type, sub_type, modifiers }) => workshopSportText(sport_type, sub_type, modifiers, t, language))
        .join('\n'),
    ],
  ]
  return [
    ...texts.flatMap(([key, label, value, reference]) => (value ? [{ key, label: t(label), value, reference }] : [])),
    // Own fields and technical fields may share a key with the fields above.
    ...partFieldValues(schema, typed, t, language).map(value => ({ ...value, key: `field:${value.key}` })),
    ...(item.links?.length
      ? [
          {
            key: 'links',
            label: t('workshop.identity.links.title'),
            value: item.links.map(link => [link.label, link.url].filter(Boolean).join(': ')).join('\n'),
          },
        ]
      : []),
    ...(item.notes ? [{ key: 'notes', label: t('gearPages.form.notes'), value: item.notes }] : []),
  ]
}

function modifierTexts(modifiers: object | null | undefined, t: TFunction, language: SupportedLanguage) {
  const values = new Map<string, unknown>(Object.entries(modifiers ?? {}))
  return GearApplicableModifierKeys.flatMap(key => {
    const value = values.get(key)
    return value == null
      ? []
      : `${modifierLabel(key, language)}: ${t(value ? 'gearPages.form.yes' : 'gearPages.form.no')}`
  })
}

export function workshopSportText(
  sport: string,
  subtype: string | null | undefined,
  modifiers: object | null | undefined,
  t: TFunction,
  language: SupportedLanguage,
) {
  return [sportDetailLabel(sport, subtype, language), ...modifierTexts(modifiers, t, language)].join(', ')
}
