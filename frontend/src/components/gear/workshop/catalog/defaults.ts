import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { PartDefaults, LocalizedString } from '@/lib/generatedGearSchema'
import { componentTypeMap, perSchema, typeAncestry } from '@/lib/gearSchemaHelpers'

function inherit<T extends { key: string }>(local: T[] | undefined, base: T[] | undefined) {
  if (!local) return base
  return [...local, ...(base?.filter(item => !local.some(v => v.key === item.key)) ?? [])]
}
function aliases(local: LocalizedString[] | undefined, base: LocalizedString[] | undefined) {
  if (!base) return local
  const unique = new Map<string, LocalizedString>()
  for (const label of [...(local ?? []), ...base]) {
    const id = JSON.stringify(Object.entries(label).sort(([a], [b]) => a.localeCompare(b)))
    unique.set(id, label)
  }
  return Array.from(unique.values())
}

// Each personal definition outranks all system definitions. Within each
// layer, inherit named tasks and measurements independently, by stable key.
export const defaultsForType = perSchema((schema: EffectiveGearSchema, typeKey: string): PartDefaults => {
  const lineage = typeAncestry(componentTypeMap(schema), typeKey).reverse()
  const layers = [
    ...lineage.map(t => t.workshop),
    ...lineage.flatMap(t => [
      schema.personal?.componentTypes?.find(p => p.key === t.key)?.workshop,
      schema.personal?.componentOverrides?.[t.key]?.workshop,
    ]),
  ]
  const result: PartDefaults = { behavior: 'reusable' }
  for (const layer of layers) {
    if (!layer) continue
    const { measurements, tasks, synonyms, ...fields } = layer
    Object.assign(result, Object.fromEntries(Object.entries(fields).filter(([, v]) => v != null && v !== '')))
    if (measurements) result.measurements = inherit(measurements, result.measurements)
    if (tasks) result.tasks = inherit(tasks, result.tasks)
    if (synonyms) result.synonyms = aliases(synonyms, result.synonyms)
  }
  return result
})
