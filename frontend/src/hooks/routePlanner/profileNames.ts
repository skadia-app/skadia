import type { PlannedRoute } from '@/api/routes'
import { PROFILE_ORDER, type ProfileKey } from '@/lib/profileLabels'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'

const ROUTING_PROFILE_STORAGE_KEY = 'skadia-routing-profile'
export const DEFAULT_ROUTING_PROFILE: ProfileKey = 'hiking'

const isRoutingProfile = (name: string | null | undefined): name is ProfileKey =>
  PROFILE_ORDER.some(profile => profile === name)

/**
 * Routing profile of a stored route. Routes can carry a name the built-in
 * router does not know, e.g. from the other router or an older version. Their
 * sport then selects the profile.
 */
export function profileNameForRoute(route: Pick<PlannedRoute, 'profile' | 'sport_type' | 'sub_type'>): ProfileKey {
  const stored = route.profile?.trim()
  if (isRoutingProfile(stored)) return stored

  const { sportType, subType } = normalizeSportTuple(route.sport_type ?? '', route.sub_type ?? null)
  if (sportType !== 'cycling') return DEFAULT_ROUTING_PROFILE
  if (subType === 'mountain' || subType === 'mountain_biking') return 'mtb'
  if (subType === 'gravel_cycling') return 'gravel'
  if (subType === 'road' || subType === 'road_cycling') return 'road'
  return 'trekking'
}

/** The profile last used in this browser. */
export function readStoredProfile(): ProfileKey {
  try {
    const stored = localStorage.getItem(ROUTING_PROFILE_STORAGE_KEY)
    if (isRoutingProfile(stored)) return stored
  } catch {
    // localStorage unavailable (private mode / quota).
  }
  return DEFAULT_ROUTING_PROFILE
}

export function writeStoredProfile(name: string): void {
  try {
    localStorage.setItem(ROUTING_PROFILE_STORAGE_KEY, name)
  } catch {
    // Ignore: remembering the profile is a convenience.
  }
}
