import type { PlannedRoute } from '@/api/routes'
import { PROFILE_ORDER, type ProfileKey } from '@/lib/profileLabels'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'

const ROUTING_PROFILE_STORAGE_KEY = 'skadia-routing-profile'
export const DEFAULT_ROUTING_PROFILE: ProfileKey = 'hiking'

export const isRoutingProfile = (name: string | null | undefined): name is ProfileKey =>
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

/** Built-in profiles that BRouter offers under another name. The others have the same name in both routers. */
const BROUTER_NAMES: Partial<Record<string, string>> = { hiking: 'hiking-mountain', road: 'fastbike' }

/**
 * BRouter profile of a route stored with BRouter. Earlier versions stored the
 * profile chosen for the built-in router instead, which cannot be told apart
 * if both routers have one of that name.
 */
export function brouterProfileForRoute(route: Pick<PlannedRoute, 'profile' | 'routing_engine'>): string | null {
  const stored = route.profile?.trim()
  if (route.routing_engine !== 'brouter' || !stored) return null
  return BROUTER_NAMES[stored] ?? stored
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
