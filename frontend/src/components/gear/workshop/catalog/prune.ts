import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import { componentTypeAttributes, gearTypeAttributes } from '@/lib/gearSchemaHelpers'
import type { Attribute } from '@/lib/generatedGearSchema'
import { mergeDraft } from './model'

type Values = Record<string, unknown>

/**
 * Drops the defaults a change of the draft makes meaningless: the type or position no longer has the field, or the
 * field now holds another kind of value. Returns the draft with the keys of those fields.
 */
export function dropLostDefaults(snapshot: EffectiveGearSchema, before: PersonalCatalog, after: PersonalCatalog) {
  const was = mergeDraft(snapshot, before)
  const now = mergeDraft(snapshot, after)
  const dropped = new Set<string>()
  function prune<T extends { attributeDefaults?: Values }>(
    item: T,
    fields: (schema: EffectiveGearSchema) => Attribute[],
  ) {
    const values = item.attributeDefaults
    if (!values || !Object.keys(values).length) return item
    const prior = new Map(fields(was).map(field => [field.key, field.valueType]))
    const next = new Map(fields(now).map(field => [field.key, field.valueType]))
    const lost = Object.keys(values).filter(key => prior.has(key) && prior.get(key) !== next.get(key))
    if (!lost.length) return item
    for (const key of lost) dropped.add(key)
    return {
      ...item,
      attributeDefaults: Object.fromEntries(Object.entries(values).filter(([key]) => !lost.includes(key))),
    }
  }
  const overrides = <T extends { attributeDefaults?: Values }>(
    map: Record<string, T> | undefined,
    fields: typeof componentTypeAttributes,
  ) =>
    map &&
    Object.fromEntries(
      Object.entries(map).map(([key, item]) => [key, prune(item, schema => fields(schema, key, 'all'))]),
    )
  const draft: PersonalCatalog = {
    ...after,
    componentOverrides: overrides(after.componentOverrides, componentTypeAttributes),
    gearOverrides: overrides(after.gearOverrides, gearTypeAttributes),
    templates: after.templates?.map(template => ({
      ...template,
      slots: template.slots?.map(slot =>
        prune(slot, schema => componentTypeAttributes(schema, slot.componentType, 'all')),
      ),
    })),
  }
  return dropped.size ? { draft, dropped: [...dropped] } : { draft: after, dropped: [] }
}
