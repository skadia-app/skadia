import type { ComponentType as View } from 'react'
import type { WorkshopChange } from '@/api/workshop'
import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import type { Attribute, ComponentType, GearType, LocalizedString, OptionSet } from '@/lib/generatedGearSchema'
import { componentTypeLabel, isRemovedType } from '@/lib/gearSchemaHelpers'
import { localizeString } from '@/i18n/localizedString'
import type { SupportedLanguage } from '@/i18n/languages'
import { newUuid } from '@/lib/uuid'

export type Template = NonNullable<PersonalCatalog['templates']>[number]
export type Slot = Template['slots'][number]
export type Kind = 'templates' | 'componentTypes' | 'gearTypes' | 'attributes'
export const kinds: Kind[] = ['templates', 'componentTypes', 'gearTypes', 'attributes']
export type Named = Template | Attribute | ComponentType | GearType
export type Selection = { kind: Kind; key: string }
type Change = (draft: PersonalCatalog) => void
export type Icon = View<{ typeKey?: string; icon?: string; types?: ReadonlyMap<string, ComponentType> }>
export type EditorProps = { PartIcon?: Icon; schema: EffectiveGearSchema; draft: PersonalCatalog; change: Change }
export function key() {
  return 'personal.' + newUuid()
}
export function title(row: Named, language: SupportedLanguage) {
  return (
    localizeString(row.labels, language) ||
    ('labelDe' in row && row.labelDe) ||
    Object.values(row.labels ?? {}).find(Boolean) ||
    ''
  )
}
export function position(slot: Slot, schema: EffectiveGearSchema, language: SupportedLanguage) {
  return localizeString(slot.labels, language) || componentTypeLabel(schema, slot.componentType, language) || ''
}
export function copyTemplate(source: Template): Template {
  return { ...structuredClone(source), key: key(), labels: { de: '' }, slots: structuredClone(source.slots ?? []) }
}
export function createEntry(kind: Kind): Named {
  const base = { key: key(), labels: { de: '' } }
  switch (kind) {
    case 'templates':
      return { ...base, slots: [] }
    case 'componentTypes':
      return { ...base, labelDe: '' }
    case 'gearTypes':
      return { ...base, labelDe: '', scope: '', defaultAssignmentRoleKey: '', modifierKeys: [], attributeKeys: [] }
    case 'attributes':
      return { ...base, labelDe: '', valueType: 'string' }
  }
}

export function put<T extends { key: string }>(items: readonly T[] | undefined, item: T): T[] {
  if (!items?.some(v => v.key === item.key)) return [...(items ?? []), item]
  return items.map(v => (v.key === item.key ? item : v))
}
export function omit<T>(map: Record<string, T> | undefined, entry: string) {
  const rest = { ...map }
  delete rest[entry]
  return rest
}

const overrideLists = { componentTypes: 'componentOverrides', gearTypes: 'gearOverrides' } as const
export type TypeKind = keyof typeof overrideLists
export type Override = NonNullable<PersonalCatalog['componentOverrides'] & PersonalCatalog['gearOverrides']>[string]
const hasOverrides = (kind: Kind): kind is TypeKind => kind in overrideLists

/** What the account adds to the types of a kind, its own and built-in ones, by their key. */
export function overridesOf(catalog: PersonalCatalog | undefined, kind: Kind): Readonly<Record<string, Override>> {
  return (hasOverrides(kind) && catalog?.[overrideLists[kind]]) || {}
}
export function patchOverride(
  catalog: PersonalCatalog,
  kind: TypeKind,
  id: string,
  changes: Partial<Override>,
): PersonalCatalog {
  const overrides = overridesOf(catalog, kind)
  return { ...catalog, [overrideLists[kind]]: { ...overrides, [id]: { ...overrides[id], ...changes } } }
}
export function dropOverride(catalog: PersonalCatalog, kind: Kind, id: string): PersonalCatalog {
  return hasOverrides(kind) ? { ...catalog, [overrideLists[kind]]: omit(overridesOf(catalog, kind), id) } : catalog
}

export function usesOptions(field: Attribute, set: string): boolean {
  return field.optionSetKey === set || !!field.subfields?.some(f => usesOptions(f, set))
}
export function removeEntry(draft: PersonalCatalog, kind: Kind, id: string): PersonalCatalog {
  const result = { ...draft, [kind]: draft[kind]?.filter(r => r.key !== id) }
  if (kind === 'attributes') {
    const set = draft.attributes?.find(a => a.key === id)?.optionSetKey
    if (set && draft.optionSets?.some(s => s.key === set) && !result.attributes?.some(a => usesOptions(a, set))) {
      result.optionSets = draft.optionSets.filter(s => s.key !== set)
      result.optionValues = omit(draft.optionValues, set)
    }
  }
  return dropOverride(result, kind, id)
}
export function catalogChange(catalog: PersonalCatalog): WorkshopChange {
  return { kind: 'catalog', target: { kind: 'account' }, at: new Date().toISOString(), data: { catalog } }
}

// Rebuild lists from the account snapshot. The endpoint already includes the
// saved personal layer, which must be removed before resolving draft references.
export function system<T extends { key: string }>(effective: T[] | undefined, saved: T[] | undefined): T[] {
  const keys = new Set(saved?.map(item => item.key))
  return (effective ?? []).filter(item => !keys.has(item.key))
}
function options(schema: EffectiveGearSchema, draft: PersonalCatalog): OptionSet[] {
  const base = system(schema.optionSets, schema.personal?.optionSets).map(s => ({
    ...s,
    options: system(s.options, schema.personal?.optionValues?.[s.key]),
  }))
  return [...base, ...(draft.optionSets ?? [])].map(s => ({
    ...s,
    options: [...(s.options ?? []), ...(draft.optionValues?.[s.key] ?? [])],
  }))
}
export function mergeDraft(schema: EffectiveGearSchema, draft: PersonalCatalog): EffectiveGearSchema {
  const saved = schema.personal
  // Deleted types only name existing items; nothing in the catalog may refer to them.
  const gear = system(schema.gearTypes, saved?.gearTypes).filter(type => !isRemovedType(type))
  const parts = system(schema.componentTypes, saved?.componentTypes).filter(type => !isRemovedType(type))
  const gearTypes = [...gear, ...(draft.gearTypes ?? [])]
  const parents = new Map(gearTypes.map(t => [t.key, t]))
  const resolve = (type: GearType) => {
    let { scope, defaultAssignmentRoleKey } = type
    let current = type
    const seen = new Set<string>()
    while ((!scope || !defaultAssignmentRoleKey) && current.parentKey && !seen.has(current.key)) {
      const parent = parents.get(current.parentKey)
      if (!parent) break
      seen.add(current.key)
      scope ||= parent.scope
      defaultAssignmentRoleKey ||= parent.defaultAssignmentRoleKey
      current = parent
    }
    return { ...type, scope, defaultAssignmentRoleKey }
  }
  const withFields = <T extends GearType | ComponentType>(type: T, kind: TypeKind) => {
    const before = overridesOf(saved, kind)[type.key]?.attributeKeys
    const now = overridesOf(draft, kind)[type.key]?.attributeKeys
    return {
      ...type,
      attributeKeys: [...new Set([...(type.attributeKeys ?? []).filter(k => !before?.includes(k)), ...(now ?? [])])],
      hiddenAttributeKeys: type.hiddenAttributeKeys?.filter(k => !now?.includes(k)),
    }
  }
  return {
    ...schema,
    personal: draft,
    templates: [...system(schema.templates, saved?.templates), ...(draft.templates ?? [])],
    attributes: [...system(schema.attributes, saved?.attributes), ...(draft.attributes ?? [])],
    optionSets: options(schema, draft),
    gearTypes: gearTypes.map(type => withFields(resolve(type), 'gearTypes')),
    componentTypes: [...parts, ...(draft.componentTypes ?? [])].map(type => withFields(type, 'componentTypes')),
  }
}
export function updateName<T extends { labels?: LocalizedString; labelDe?: string }>(
  source: T,
  labels: LocalizedString,
) {
  return { ...source, labels, ...('labelDe' in source ? { labelDe: labels.de } : {}) }
}
