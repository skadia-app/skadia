import type { TFunction } from 'i18next'
import type { SupportedLanguage } from '@/i18n/languages'
import { localizeString, type LocalizedString } from '@/i18n/localizedString'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { GEAR_CATEGORY_SCOPES, type GearCategoryScope, gearCategoryLabel } from '@/lib/gearSchemaTypes'
import { typeAncestry } from '@/lib/gearSchemaHelpers'

/** Subject groups of the catalog in the order every list shows them. */
const partGroupLabels = {
  chassis: 'workshop.partGroups.chassis',
  wheels: 'workshop.partGroups.wheels',
  drive: 'workshop.partGroups.drive',
  brakes: 'workshop.partGroups.brakes',
  cockpit: 'workshop.partGroups.cockpit',
  seat: 'workshop.partGroups.seat',
  electric: 'workshop.partGroups.electric',
  equipment: 'workshop.partGroups.equipment',
  general: 'workshop.partGroups.general',
} as const
type GroupKey = keyof typeof partGroupLabels
const order = Object.keys(partGroupLabels)

export type PartUsage = NonNullable<ComponentType['usage']>
export const partUsages: readonly PartUsage[] = ['wear', 'consumable']

export interface PartGroup {
  /** Unique across sports. */
  key: string
  sport?: GearCategoryScope
  group?: GroupKey
  /** Names a group that only the layout of an equipment defines. */
  labels?: LocalizedString
}

interface Layout {
  groups?: Record<string, LocalizedString>
  slots?: readonly { key: string; group?: string; componentType: string }[]
}

type Types = ReadonlyMap<string, ComponentType>

/** The sport and subject group the catalog gives a part type, whatever templates place it. */
export function partGroup(types: Types, typeKey: string): PartGroup | undefined {
  const lineage = typeAncestry(types, typeKey)
  const group = lineage.find(type => type.group)?.group
  if (!group || !(group in partGroupLabels)) return undefined
  const scopes = lineage.find(type => type.workshop?.scopes?.length)?.workshop?.scopes ?? []
  const sport = scopes.length === 1 ? (scopes[0] as GearCategoryScope) : 'other'
  return { key: `${sport}:${group}`, sport, group: group as GroupKey }
}

/**
 * The group a part is listed under on an equipment. The catalog decides; the layout only groups types the catalog
 * leaves open, such as own types without a parent.
 */
export function mountedPartGroup(types: Types, typeKey: string, layout?: Layout, position?: string): PartGroup {
  const known = partGroup(types, typeKey)
  if (known) return known
  const group = layout?.slots?.find(slot => slot.key === position)?.group
  if (!group) return { key: 'other' }
  const shared = layout?.slots
    ?.filter(slot => slot.group === group)
    .map(slot => partGroup(types, slot.componentType))
    .find(item => item?.group === group)
  return shared ?? { key: `layout:${group}`, labels: layout?.groups?.[group] }
}

export function partUsage(types: Types, typeKey: string) {
  return typeAncestry(types, typeKey).find(type => type.usage)?.usage
}

export function severalSports(groups: readonly (PartGroup | undefined)[]) {
  return new Set(groups.flatMap(group => group?.sport ?? [])).size > 1
}

export function partGroupLabel(
  group: PartGroup | undefined,
  { t, language, sports, fallback }: { t: TFunction; language: SupportedLanguage; sports: boolean; fallback: string },
): string {
  if (!group?.group) return localizeString(group?.labels, language) || fallback
  const label = t(partGroupLabels[group.group])
  return sports && group.sport
    ? t('workshop.partGroups.inSport', { sport: gearCategoryLabel(group.sport, language), group: label })
    : label
}

/** Names the groups of a list; the sport is added once the list has parts of several. */
export function partGroupNamer(
  groups: readonly (PartGroup | undefined)[],
  names: Omit<Parameters<typeof partGroupLabel>[1], 'sports'>,
) {
  const sports = severalSports(groups)
  return (group?: PartGroup) => partGroupLabel(group, { ...names, sports })
}

/** Sorts by sport, then by group; groups of a layout and parts without a group come last. */
export function comparePartGroups(a: PartGroup | undefined, b: PartGroup | undefined) {
  const rank = (group?: PartGroup) =>
    group?.group
      ? GEAR_CATEGORY_SCOPES.indexOf(group.sport ?? 'other') * order.length + order.indexOf(group.group)
      : Number.MAX_SAFE_INTEGER - (group && group.key !== 'other' ? 1 : 0)
  return rank(a) - rank(b)
}
