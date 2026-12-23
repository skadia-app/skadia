import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import { entryFacts, type FactContext, findEntry } from './facts'
import { type Kind, kinds, mergeDraft, overridesOf, title, usesOptions } from './model'

/** One statement about an entry that the change adds, removes or replaces. */
interface Difference {
  key: string
  label: string
  before: string
  after: string
}

export interface EntryChange {
  kind: Kind
  key: string
  name: string
  status: 'new' | 'changed' | 'removed'
  differences: Difference[]
}

/** The same text for the same content, whatever order it has and whether empty values are written out. */
function content(value: unknown): string {
  const clean = (item: unknown): unknown => {
    if (Array.isArray(item)) return item.length ? item.map(clean) : undefined
    if (item && typeof item === 'object') {
      const entries = Object.entries(item)
        .map(([key, inner]) => [key, clean(inner)] as const)
        .filter(([, inner]) => inner !== undefined)
        .sort(([a], [b]) => (a < b ? -1 : 1))
      return entries.length ? Object.fromEntries(entries) : undefined
    }
    return item === null || item === '' || item === false ? undefined : item
  }
  return JSON.stringify(clean(value)) ?? ''
}

function layer(catalog: PersonalCatalog, kind: Kind, key: string, set?: string) {
  return {
    entry: catalog[kind]?.find(item => item.key === key),
    override: overridesOf(catalog, kind)[key],
    options: set && [catalog.optionSets?.find(item => item.key === set)?.options, catalog.optionValues?.[set]],
  }
}

/** What saving the catalog changes, entry by entry, in the words of the editor. */
export function compareCatalog(
  saved: EffectiveGearSchema,
  draft: PersonalCatalog,
  tools: Omit<FactContext, 'schema'>,
): EntryChange[] {
  const before = saved.personal ?? {}
  const next = mergeDraft(saved, draft)
  const changes: EntryChange[] = []
  const add = (kind: Kind, key: string, name: string, set?: string) => {
    const was = layer(before, kind, key, set)
    const now = layer(draft, kind, key, set)
    if (content(was) === content(now)) return
    const status = was.entry && !now.entry ? 'removed' : !was.entry && now.entry ? 'new' : 'changed'
    const prior = entryFacts(kind, key, { ...tools, schema: saved })
    const later = status === 'removed' ? [] : entryFacts(kind, key, { ...tools, schema: next })
    const keys = new Set([...later, ...prior].map(fact => fact.key))
    const differences = [...keys].flatMap(fact => {
      const a = prior.find(item => item.key === fact)
      const b = later.find(item => item.key === fact)
      // The heading already names a new entry.
      if (status === 'new' && fact === 'name') return []
      if (status === 'removed' || (a?.value === b?.value && a?.label === b?.label)) return []
      return { key: fact, label: (b ?? a)?.label ?? '', before: a?.value ?? '', after: b?.value ?? '' }
    })
    changes.push({ kind, key, name, status, differences })
  }
  for (const kind of kinds) {
    const keys = new Set([before, draft].flatMap(catalog => (catalog[kind] ?? []).map(item => item.key)))
    for (const catalog of [before, draft]) for (const key of Object.keys(overridesOf(catalog, kind))) keys.add(key)
    for (const key of keys) {
      const item = findEntry(next, kind, key) ?? findEntry(saved, kind, key)
      const set = kind === 'attributes' && item && 'optionSetKey' in item ? item.optionSetKey : undefined
      add(kind, key, item ? title(item, tools.language) : '', set)
    }
  }
  // Options added to a list of the catalog belong to every field that uses the list.
  const sets = new Set([before, draft].flatMap(catalog => Object.keys(catalog.optionValues ?? {})))
  for (const set of sets) {
    const fields = next.attributes.filter(field => usesOptions(field, set))
    const field = fields.find(item => item.optionSetKey === set)
    if (!field || [before, draft].some(catalog => catalog.attributes?.some(item => item.key === field.key))) continue
    add('attributes', field.key, [...new Set(fields.map(item => title(item, tools.language)))].join(', '), set)
  }
  return changes
}
