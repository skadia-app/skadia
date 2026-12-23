import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { comparePartGroups, type PartGroup, partGroup } from '../partGroups'
import { title } from './model'
import { typeAncestry } from '@/lib/gearSchemaHelpers'

interface TypeGroupEntry {
  type: ComponentType
  /** Nesting below the top type of its lineage that is part of the same list. */
  depth: number
}

export interface TypeGroup {
  key: string
  group?: PartGroup
  entries: TypeGroupEntry[]
}

/**
 * Orders part types by the subject group of the catalog, then as a tree of types and subtypes. Types without a group
 * end up in one last group.
 */
export function partTypeGroups(
  schema: EffectiveGearSchema,
  types: readonly ComponentType[],
  language: SupportedLanguage,
): TypeGroup[] {
  const all = new Map([...types, ...(schema.componentTypes ?? [])].map(type => [type.key, type]))
  const listed = new Set(types.map(type => type.key))
  const children = new Map<string, ComponentType[]>()
  const roots: ComponentType[] = []
  for (const type of types) {
    // The nearest listed ancestor becomes the parent, so a search result keeps its place in the tree.
    const parent = typeAncestry(all, type.key)
      .slice(1)
      .find(item => listed.has(item.key))
    if (parent) children.set(parent.key, [...(children.get(parent.key) ?? []), type])
    else roots.push(type)
  }
  const byTitle = (a: ComponentType, b: ComponentType) => title(a, language).localeCompare(title(b, language), language)
  const groups = new Map<string, TypeGroup>()
  for (const root of roots.sort(byTitle)) {
    const group = partGroup(all, root.key)
    const key = group?.key ?? ''
    const entry = groups.get(key) ?? { key, group, entries: [] }
    const visit = (type: ComponentType, depth: number, seen: Set<string>) => {
      if (seen.has(type.key)) return
      seen.add(type.key)
      entry.entries.push({ type, depth })
      for (const child of (children.get(type.key) ?? []).sort(byTitle)) visit(child, depth + 1, seen)
    }
    visit(root, 0, new Set())
    groups.set(key, entry)
  }
  return [...groups.values()].sort((a, b) => comparePartGroups(a.group, b.group))
}
