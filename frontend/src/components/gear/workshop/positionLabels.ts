import type { WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { position } from './catalog/model'
import { layoutOf } from './editor/catalog'
import { knownPositionLabel, partPositionLabel } from './partPresentation'

export type PlaceRow = Pick<WorkshopRow, 'target'> & Partial<Pick<WorkshopRow, 'typeKey' | 'definition'>>

/**
 * Names a slot key such as `tire_front` with the label the templates give it: first the templates of the equipment
 * in view, then every catalog template, since a key means the same position across templates.
 * Undefined for a key no template has.
 */
export function knownPositionLabels(
  rows: readonly PlaceRow[],
  schema: EffectiveGearSchema,
  language: SupportedLanguage,
): (key: string) => string | undefined {
  const templates = [
    ...rows.filter(row => row.target.kind === 'gear').map(gear => layoutOf(schema, gear)),
    ...(schema.templates ?? []),
  ]
  const labels = new Map<string, string>()
  for (const template of templates)
    for (const slot of template?.slots ?? []) {
      if (labels.has(slot.key)) continue
      const label = position(slot, schema, language)
      if (label) labels.set(slot.key, label)
    }
  // Positions within an assembly are named by the assembly's layout.
  return key =>
    labels.get(key) ?? templates.map(template => knownPositionLabel(key, template, language, schema)).find(Boolean)
}

/** Names every slot key: the known ones by their label, a typed name as it is, an unknown code by a plain text. */
export function positionLabels(...source: Parameters<typeof knownPositionLabels>): (key: string) => string {
  const known = knownPositionLabels(...source)
  return key => known(key) ?? partPositionLabel(key, undefined, source[2])
}
