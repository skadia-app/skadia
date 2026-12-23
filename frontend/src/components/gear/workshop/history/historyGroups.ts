import type { TFunction } from 'i18next'
import type { WorkshopInterval, WorkshopRow } from '@/api/workshop'
import type { SupportedLanguage } from '@/i18n/languages'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { layoutOf } from '../editor/catalog'
import { mountedPartGroup, partGroup, partGroupNamer } from '../partGroups'
import type { TimelineGroup } from '../Timeline'
import { componentTypeMap } from '@/lib/gearSchemaHelpers'

/** Assigns each mounting interval to the group the parts list uses. */
export function intervalGroups(
  rows: readonly WorkshopRow[],
  schema: EffectiveGearSchema,
  language: SupportedLanguage,
  t: TFunction,
): (interval: WorkshopInterval) => TimelineGroup {
  const types = componentTypeMap(schema)
  const gears = new Map(rows.filter(row => row.target.kind === 'gear').map(row => [row.target.id, row]))
  const parts = new Map(rows.filter(row => row.target.kind === 'part').map(row => [row.target.id, row]))
  const templates = new Map<string, ReturnType<typeof layoutOf>>()
  // With parts of several sports the label names the sport, or equal groups of a bike and a shoe look the same.
  const label = partGroupNamer(
    [...parts.values()].map(row => partGroup(types, row.typeKey)),
    { t, language, fallback: t('workshop.parts.otherGroup') },
  )
  return interval => {
    let template = templates.get(interval.gearId)
    if (!templates.has(interval.gearId)) {
      const gear = gears.get(interval.gearId)
      template = gear && layoutOf(schema, gear)
      templates.set(interval.gearId, template)
    }
    const typeKey = parts.get(interval.partId)?.typeKey ?? ''
    const group = mountedPartGroup(types, typeKey, template, interval.position)
    return { key: group.key, label: label(group) }
  }
}
