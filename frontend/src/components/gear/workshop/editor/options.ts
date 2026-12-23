import type { TFunction } from 'i18next'
import type { WorkshopIdentityInput } from '@/api/workshop'
import type { DisplayOptionValue } from '@/components/gear/inputs/SearchableEnumInput'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import {
  gearSchemaLabel,
  holdsParts,
  offered,
  optionSetOptions,
  componentTypeMap,
  perSchema,
} from '@/lib/gearSchemaHelpers'
import type { Attribute } from '@/lib/generatedGearSchema'
import { GEAR_CATEGORY_SCOPES, type GearCategoryScope, gearCategoryLabel } from '@/lib/gearSchemaTypes'
import { unitLabel } from '@/lib/technicalUnits'
import { partGroup, partGroupNamer } from '../partGroups'
import { defaultsForType } from '../catalog/defaults'
import { parentPath } from './catalog'

const shownOptions = 4
const shownTypes = 3

/** What a field holds: its units, a few of its options, or the kind of value. */
export function fieldFormat(
  schema: EffectiveGearSchema,
  field: Attribute,
  language: SupportedLanguage,
  t: TFunction,
): string {
  const label = (item: Attribute) => gearSchemaLabel(item, language)
  if (field.valueType === 'unit_number' && field.allowedUnits?.length)
    return field.allowedUnits.map(unit => unitLabel(unit, t)).join(' / ')
  const options = optionSetOptions(schema, field.optionSetKey)
  if (options.length) {
    const names = options
      .slice(0, shownOptions)
      .map(option => gearSchemaLabel(option, language))
      .join(', ')
    return options.length > shownOptions
      ? t('workshop.catalog.typeFieldOptions', { names, count: options.length - shownOptions })
      : names
  }
  if (field.subfields?.length)
    return field.subfields
      .map(sub =>
        sub.valueType === 'unit_number' ? `${label(sub)} (${fieldFormat(schema, sub, language, t)})` : label(sub),
      )
      .join(', ')
  return fieldKind(field.valueType.includes('enum') ? 'string' : field.valueType, t)
}

/** The name of a kind of field. A geometry is a group of fields like any other. */
export function fieldKind(valueType: string, t: TFunction): string {
  return t('workshop.catalog.kind.' + (valueType === 'geometry' ? 'object' : valueType))
}

/** Equipment types to choose from, by area, with the types above them. */
export function gearTypeOptions(schema: EffectiveGearSchema, language: SupportedLanguage, chosen?: string) {
  const rank = (scope: string) => GEAR_CATEGORY_SCOPES.indexOf(scope as GearCategoryScope)
  return offered(schema.gearTypes, chosen)
    .map(type => ({
      ...type,
      displayLabel: gearSchemaLabel(type, language),
      heading: rank(type.scope) < 0 ? undefined : gearCategoryLabel(type.scope as GearCategoryScope, language),
      detail: parentPath(schema.gearTypes, type.key, language),
    }))
    .sort((a, b) => rank(a.scope) - rank(b.scope) || a.displayLabel.localeCompare(b.displayLabel, language))
}

/**
 * The types of equipment a part can be limited to: those of its area that hold parts. The one already chosen stays
 * available, by its key once the account has deleted it. The older form of a mounted part offers only the types below
 * that of its equipment.
 */
export function presetOptions(
  schema: EffectiveGearSchema,
  part: Pick<WorkshopIdentityInput, 'typeKey' | 'scope' | 'presetGearTypeKey'>,
  language: SupportedLanguage,
): DisplayOptionValue[] {
  const chosen = part.presetGearTypeKey
  const scopes = part.scope ? [part.scope] : defaultsForType(schema, part.typeKey).scopes
  const options: DisplayOptionValue[] = gearTypeOptions(schema, language, chosen).filter(
    type =>
      type.key === chosen ||
      (holdsParts(type.defaultAssignmentRoleKey) && (!scopes?.length || !type.scope || scopes.includes(type.scope))),
  )
  return !chosen || options.some(type => type.key === chosen)
    ? options
    : [{ key: chosen, labelDe: chosen, displayLabel: chosen }, ...options]
}

/** The types that list each field themselves, with the area each belongs to. */
const fieldCarriers = perSchema((schema: EffectiveGearSchema, language: SupportedLanguage, t: TFunction) => {
  const parts = componentTypeMap(schema)
  const types = offered(schema.componentTypes ?? []).map(type => ({ type, group: partGroup(parts, type.key) }))
  const groupName = partGroupNamer(
    types.map(({ group }) => group),
    { t, language, fallback: t('workshop.catalog.otherTypes') },
  )
  const carriers = new Map<string, { name: string; area: string }[]>()
  const add = (keys: readonly string[] | undefined, entry: { name: string; area: string }) => {
    for (const key of keys ?? []) carriers.set(key, [...(carriers.get(key) ?? []), entry])
  }
  for (const { type, group } of types)
    add(type.attributeKeys, { name: gearSchemaLabel(type, language), area: groupName(group) })
  for (const type of offered(schema.gearTypes))
    add(type.attributeKeys, {
      name: gearSchemaLabel(type, language),
      area: gearCategoryLabel(type.scope as GearCategoryScope, language),
    })
  return carriers
})

/** Fields to choose from, by the area of the types that have them; the detail tells fields of the same name apart. */
export function fieldOptions(
  schema: EffectiveGearSchema,
  fields: readonly Attribute[],
  language: SupportedLanguage,
  t: TFunction,
): DisplayOptionValue[] {
  const carriers = fieldCarriers(schema, language, t)
  return fields
    .map(field => {
      const types = carriers.get(field.key) ?? []
      const areas = [...new Set(types.map(type => type.area))]
      const names = [...new Set(types.map(type => type.name))]
      const shown = names.slice(0, shownTypes).join(', ')
      const used =
        names.length > shownTypes
          ? t('workshop.catalog.typeFieldOptions', { names: shown, count: names.length - shownTypes })
          : shown
      return {
        key: field.key,
        labelDe: field.labelDe,
        labels: field.labels,
        displayLabel: gearSchemaLabel(field, language),
        // Areas first, then what several of them share, then fields no type has yet.
        order: areas.length === 1 ? 0 : areas.length ? 1 : 2,
        heading:
          areas.length === 1
            ? areas[0]
            : t(areas.length ? 'workshop.catalog.areas.several' : 'workshop.catalog.areas.none'),
        detail: [fieldFormat(schema, field, language, t), used].filter(Boolean).join(' · '),
        keywords: [...names, ...areas],
      }
    })
    .sort(
      (a, b) =>
        a.order - b.order ||
        a.heading.localeCompare(b.heading, language) ||
        a.displayLabel.localeCompare(b.displayLabel, language),
    )
}
