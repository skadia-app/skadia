import type { SportRef } from './sportColors'
import { SPORT_DEFS, type SportDef } from './sportTaxonomy'

export type SportColor = (sport: SportRef, fallback?: string) => string

// Several matching rules or subtypes can describe the same sport. Consider
// the whole group, even when only one member appears in the current data.
export function singleSportColor(
  members: readonly { sportType: string }[],
  getSportColor: SportColor,
  fallback: string,
): string {
  const sport = members[0]?.sportType
  return sport && members.every(member => member.sportType === sport)
    ? getSportColor({ sport_type: sport }, fallback)
    : fallback
}

const segmentGroups = new Map<string, SportDef[]>()
for (const sport of SPORT_DEFS) {
  const group = segmentGroups.get(sport.segmentGroup)
  if (group) group.push(sport)
  else segmentGroups.set(sport.segmentGroup, [sport])
}

export function segmentGroupColor(group: string, getSportColor: SportColor, fallback: string): string {
  return singleSportColor(segmentGroups.get(group) ?? [], getSportColor, fallback)
}
