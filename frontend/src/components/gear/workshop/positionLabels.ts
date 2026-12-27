import type { WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { layoutOf } from './editor/catalog'
import { knownPositionLabel, partPositionLabel } from './partPresentation'

export type PlaceRow = Pick<WorkshopRow, 'target'> & Partial<Pick<WorkshopRow, 'typeKey' | 'definition'>>

/**
 * Names a slot key such as `tire_front` with the label the templates give it: first the templates of the equipment
 * in view, then every catalog template, since a key means the same position across templates.
 * Stored bike positions without a slot use the corresponding part name.
 */
export function knownPositionLabels(
  rows: readonly PlaceRow[],
  schema: EffectiveGearSchema,
  language: SupportedLanguage,
): (key: string) => string | undefined {
  const templates = rows
    .filter(row => row.target.kind === 'gear')
    .map(gear => layoutOf(schema, gear))
    .filter(item => item !== undefined)
  const labels = new Map<string, string | undefined>()
  return key => {
    if (!labels.has(key)) labels.set(key, knownPositionLabel(key, templates, language, schema))
    return labels.get(key)
  }
}

/** Names every slot key: the known ones by their label, a typed name as it is, an unknown code by a plain text. */
export function positionLabels(...source: Parameters<typeof knownPositionLabels>): (key: string) => string {
  const known = knownPositionLabels(...source)
  return key => known(key) ?? partPositionLabel(key, undefined, source[2])
}
