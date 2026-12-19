import type { Gear, GearDefaultSportPredicate } from '@/api/types'
import { getSportDef, normalizeSportTuple, type SportTraits } from '@/lib/sportTaxonomy'

// Activity forms that stand for several disciplines or none (multisport,
// transitions, generic/unknown); their gear is listed without grouping.
const UNGROUPED_FORMS = new Set<SportTraits['activityForm']>(['composite', 'transition', 'system'])
// Families that say nothing about which gear fits.
const NEUTRAL_MOVEMENT_FAMILIES = new Set(['generic'])
const NEUTRAL_EQUIPMENT_FAMILIES = new Set(['generic', 'machine'])

export type GearSportFit = 'matching' | 'unrestricted' | 'other'

interface ActivitySport {
  sportType: string
  form: SportTraits['activityForm']
  traits: SportTraits
}

function resolveActivitySport(sportType: string | null | undefined, subType?: string | null): ActivitySport | null {
  const raw = sportType?.trim() ?? ''
  if (!raw) return null
  const tuple = normalizeSportTuple(raw, subType ?? null)
  const def = getSportDef(tuple.sportType)
  if (!def) return null
  const subDef = tuple.subType ? def.subTypes.find(sub => sub.subType === tuple.subType) : undefined
  return { sportType: tuple.sportType, form: def.traits.activityForm, traits: subDef?.traits ?? def.traits }
}

function sharesFamily(a: string[], b: string[], neutral: Set<string>): boolean {
  return a.some(family => !neutral.has(family) && b.includes(family))
}

function predicateFits(predicate: GearDefaultSportPredicate, activity: ActivitySport): boolean {
  // Same sport type as the backend's predicate matching, but sub-types are
  // ignored: road, gravel and MTB shoes all fit every ride.
  if (predicate.sport_type === activity.sportType) return true
  // Broad fallback sports (e.g. skiing, fitness equipment / indoor bike) have
  // no gear of their own; gear for a sport with the same movement and
  // equipment families fits them.
  if (activity.form !== 'fallback') return false
  const gearSport = getSportDef(predicate.sport_type)
  if (!gearSport) return false
  return (
    sharesFamily(activity.traits.movementFamilies, gearSport.traits.movementFamilies, NEUTRAL_MOVEMENT_FAMILIES) &&
    sharesFamily(activity.traits.equipmentFamilies, gearSport.traits.equipmentFamilies, NEUTRAL_EQUIPMENT_FAMILIES)
  )
}

function sportPredicates(gear: Pick<Gear, 'applicable_sport_predicates' | 'effective_sport_predicates'>) {
  if (gear.effective_sport_predicates?.length) return gear.effective_sport_predicates
  return gear.applicable_sport_predicates ?? []
}

/** Reports whether the picker groups gear for an activity of this sport. */
export function sportGroupsGear(sportType: string | null | undefined, subType?: string | null): boolean {
  const activity = resolveActivitySport(sportType, subType)
  return activity !== null && !UNGROUPED_FORMS.has(activity.form)
}

/**
 * Classifies gear for an activity's sport: `matching` when its effective
 * sport predicates fit the sport, `unrestricted` when it names no sport at
 * all, `other` otherwise. This only orders choices; any gear may still be
 * picked for any activity.
 *
 * Gear whose sports the user cleared on purpose is stored like gear that
 * never had any, so both count for their gear type's default sports here;
 * `unrestricted` only holds gear whose type has no default sports.
 */
export function gearSportFit(
  gear: Pick<Gear, 'applicable_sport_predicates' | 'effective_sport_predicates'>,
  sportType: string | null | undefined,
  subType?: string | null,
): GearSportFit {
  const predicates = sportPredicates(gear)
  if (predicates.length === 0) return 'unrestricted'
  const activity = resolveActivitySport(sportType, subType)
  if (!activity) return 'other'
  return predicates.some(predicate => predicateFits(predicate, activity)) ? 'matching' : 'other'
}

/** Splits gear by sport fit, keeping the input order within each group. */
export function partitionGearBySport<
  T extends Pick<Gear, 'applicable_sport_predicates' | 'effective_sport_predicates'>,
>(gear: T[], sportType: string | null | undefined, subType?: string | null): Record<GearSportFit, T[]> {
  const groups: Record<GearSportFit, T[]> = { matching: [], unrestricted: [], other: [] }
  for (const item of gear) groups[gearSportFit(item, sportType, subType)].push(item)
  return groups
}
