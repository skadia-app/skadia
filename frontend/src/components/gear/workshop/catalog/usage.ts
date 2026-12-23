import type { TFunction } from 'i18next'
import type { WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { offered } from '@/lib/gearSchemaHelpers'
import { definitionOf, path } from '../editor/catalog'
import { type Kind, type Template, title } from './model'

const shown = 3

/** Where a catalog entry is used: parts, equipment, templates and types. */
export interface CatalogUsage {
  parts: number
  equipment: number
  templates: string[]
  types: string[]
}

/** Looks up the use of every entry of a kind; the rows are read once. */
export function usageIndex(
  schema: EffectiveGearSchema,
  kind: Kind,
  rows: readonly WorkshopRow[],
  language: SupportedLanguage,
): (key: string) => CatalogUsage {
  const counts = new Map<string, { part: number; gear: number }>()
  for (const row of rows) {
    const holder = row.target.kind
    if (holder !== 'part' && holder !== 'gear') continue
    for (const key of entriesOf(schema, kind, row)) {
      const count = counts.get(key) ?? { part: 0, gear: 0 }
      count[holder]++
      counts.set(key, count)
    }
  }
  const names = (items: readonly Parameters<typeof title>[0][]) => [
    ...new Set(items.map(item => title(item, language)).filter(Boolean)),
  ]
  const templates = offered(schema.templates)
  const types = [
    ...(kind === 'componentTypes' || kind === 'attributes' ? offered(schema.componentTypes) : []),
    ...(kind === 'gearTypes' || kind === 'attributes' ? offered(schema.gearTypes) : []),
  ]
  return key => ({
    parts: counts.get(key)?.part ?? 0,
    equipment: counts.get(key)?.gear ?? 0,
    templates: names(templates.filter(template => refersTo(template, kind, key))),
    types: names(
      types.filter(type => (kind === 'attributes' ? type.attributeKeys?.includes(key) : type.parentKey === key)),
    ),
  })
}

/** The entries of a kind that a part or equipment uses. */
function entriesOf(schema: EffectiveGearSchema, kind: Kind, row: WorkshopRow): string[] {
  if (kind === 'templates') return [definitionOf(row)?.template?.key ?? '']
  if (kind === 'attributes')
    return Object.entries(row.attributes ?? {}).flatMap(([key, value]) => (value == null ? [] : key))
  if ((kind === 'componentTypes') !== (row.target.kind === 'part')) return []
  const types = kind === 'componentTypes' ? schema.componentTypes : schema.gearTypes
  return definitionOf(row)?.typePath ?? path(types, row.typeKey)
}

function refersTo(
  template: Pick<Template, 'slots' | 'attributeKeys' | 'gearType' | 'componentType'>,
  kind: Kind,
  key: string,
) {
  switch (kind) {
    case 'templates':
      return !!template.slots?.some(slot => slot.template === key)
    case 'attributes':
      return !!template.attributeKeys?.includes(key)
    case 'gearTypes':
      return template.gearType === key
    case 'componentTypes':
      return template.componentType === key || !!template.slots?.some(slot => slot.componentType === key)
  }
}

/** The use of an entry in one line. */
export function usageText({ parts, equipment, templates, types }: CatalogUsage, t: TFunction) {
  const list = (names: string[]) =>
    names.length > shown
      ? t('workshop.catalog.typeFieldOptions', { names: names.slice(0, shown).join(', '), count: names.length - shown })
      : names.join(', ')
  const texts = [
    equipment ? t('workshop.catalog.usage.equipment', { count: equipment }) : '',
    parts ? t('workshop.catalog.usage.parts', { count: parts }) : '',
    templates.length ? t('workshop.catalog.usage.templates', { count: templates.length, names: list(templates) }) : '',
    types.length ? t('workshop.catalog.usage.types', { count: types.length, names: list(types) }) : '',
  ].filter(Boolean)
  return texts.length ? texts.join(' · ') : t('workshop.catalog.usage.none')
}
