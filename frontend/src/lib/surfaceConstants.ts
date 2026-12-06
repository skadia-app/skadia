// Surface grouping: merge similar OSM surface types into display groups
import { i18n } from '@/i18n/i18n'

// Raw OSM surface type -> stable display-group key. Group keys double as the
// `surfaceConstants.surfaces.*` locale keys; labels are resolved on access.
export const SURFACE_GROUP_KEYS: Record<string, string> = {
  asphalt: 'asphalt',
  chipseal: 'asphalt',
  concrete: 'concrete',
  concrete_lanes: 'concrete',
  concrete_plates: 'concrete',
  paved: 'paved',
  paving_stones: 'pavingStones',
  sett: 'pavingStones',
  cobblestone: 'pavingStones',
  unhewn_cobblestone: 'pavingStones',
  bricks: 'pavingStones',
  brick: 'pavingStones',
  compacted: 'fineGravel',
  fine_gravel: 'coarseGravel',
  gravel: 'coarseGravel',
  pebblestone: 'coarseGravel',
  ground: 'natural',
  earth: 'natural',
  dirt: 'natural',
  mud: 'natural',
  clay: 'natural',
  stepping_stones: 'natural',
  sand: 'sand',
  shells: 'sand',
  grass: 'grass',
  grass_paver: 'grass',
  wood: 'wood',
  woodchips: 'wood',
  rock: 'rock',
  stone: 'rock',
  metal: 'metal',
  metal_grid: 'metal',
  snow: 'snow',
  ice: 'snow',
  tartan: 'sportSurface',
  artificial_turf: 'sportSurface',
  rubber: 'sportSurface',
  decoturf: 'sportSurface',
  carpet: 'sportSurface',
  acrylic: 'sportSurface',
  unpaved: 'unpaved',
  unknown: 'unknown',
  offroad: 'offroad',
}

// Keyed by the stable group key (see SURFACE_GROUP_KEYS), never by the translated label.
export const SURFACE_COLORS: Record<string, string> = {
  asphalt: '#5b5b5b',
  concrete: '#7a7a7a',
  paved: '#8b8680',
  pavingStones: '#6b6558',
  gravel: '#998b6a', // legacy fallback — keep during migration window
  fineGravel: '#a8a07e',
  coarseGravel: '#8e8670',
  natural: '#8a6b3e',
  naturalFirm: '#a0784a',
  naturalSoft: '#6b5430',
  sand: '#d4b886',
  grass: '#6b8b3e',
  wood: '#8b6b3e',
  rock: '#6b6b6b',
  metal: '#9ba0a8',
  snow: '#d8e8f0',
  sportSurface: '#c44532',
  unpaved: '#8b7a5a',
  unknown: '#888888',
  offroad: '#6b5a3e',
  mixed: '#b59b5c',
}

export const HIGHWAY_COLORS: Record<string, string> = {
  // Paved roads — gray shades from dark to light by importance.
  motorway: '#1f2937', // fast schwarz
  trunk: '#374151', // sehr dunkel
  primary: '#c4a30a', // muted yellow
  secondary: '#6b7280', // mittelgrau
  tertiary: '#9ca3af', // hellgrau
  unclassified: '#9ca3af',
  residential: '#d1d5db', // sehr hell
  living_street: '#d1d5db',
  service: '#9ca3af',
  motorway_link: '#1f2937',
  trunk_link: '#374151',
  primary_link: '#c4a30a',
  secondary_link: '#6b7280',
  tertiary_link: '#9ca3af',
  // Unpaved ways — earth tones
  track: '#c2956a', // sandy beige (field track)
  path: '#92400e', // brown (hiking path)
  bridleway: '#854d0e', // dark brown (bridleway)
  // Bike and pedestrian ways — blue tones
  footway: '#1d4ed8', // dark blue
  cycleway: '#2563eb', // blue (cycleway sign)
  pedestrian: '#3b82f6', // lighter blue
  // Other
  steps: '#78716c', // stone gray
  via_ferrata: '#a21caf', // purple (via ferrata)
  offroad: '#b91c1c', // red
  unknown: '#d1d5db',
}

const HIGHWAY_LABEL_KEYS: Record<string, string> = {
  primary: 'primary',
  secondary: 'secondary',
  tertiary: 'tertiary',
  unclassified: 'unclassified',
  residential: 'residential',
  living_street: 'livingStreet',
  service: 'service',
  track: 'track',
  path: 'path',
  footway: 'footway',
  cycleway: 'cycleway',
  bridleway: 'bridleway',
  steps: 'steps',
  pedestrian: 'pedestrian',
  motorway: 'fastRoad',
  trunk: 'fastRoad',
  offroad: 'offroad',
  motorway_link: 'fastRoad',
  trunk_link: 'fastRoad',
  primary_link: 'primary',
  secondary_link: 'secondary',
  tertiary_link: 'tertiary',
  via_ferrata: 'viaFerrata',
  unknown: 'unknown',
}

export function surfaceGroupKey(rawType: string): string {
  return SURFACE_GROUP_KEYS[rawType] ?? rawType
}

/** Localized label of a display group; unknown keys are returned unchanged. */
export function surfaceGroupLabel(groupKey: string): string {
  const key = `surfaceConstants.surfaces.${groupKey}`
  return i18n.exists(key) ? i18n.t(key) : groupKey
}

/** Localized labels of all known surface display groups, keyed by group key. */
export function surfaceGroupLabels(): Record<string, string> {
  return Object.fromEntries(Object.keys(SURFACE_COLORS).map(key => [key, surfaceGroupLabel(key)]))
}

/** Localized label of a raw OSM highway type; unknown types are returned unchanged. */
export function highwayLabel(rawType: string): string {
  const labelKey = HIGHWAY_LABEL_KEYS[rawType]
  return labelKey ? i18n.t(`surfaceConstants.highways.${labelKey}`) : rawType
}

/** Localized labels of all known highway types, keyed by raw OSM type. */
export function highwayLabels(): Record<string, string> {
  return Object.fromEntries(Object.keys(HIGHWAY_LABEL_KEYS).map(raw => [raw, highwayLabel(raw)]))
}

export interface AggregatedSurface {
  surface_type: string
  length_m: number
  percentage: number
  /** Raw OSM types that were merged into this display group (only set for '__other__' bucket). */
  overflowRawTypes?: string[]
}

// Always show at least MIN_SHOWN surface types before collapsing to the other bucket,
// regardless of their percentage. This prevents routes that are 98% asphalt
// from hiding all other surfaces (gravel, compacted, etc.) in a single
// small other bucket.
export const MAX_DISPLAYED = 7
export const MIN_SHOWN = 5

export function aggregateSurfaces(raw: { surface_type: string; length_m: number }[]): AggregatedSurface[] {
  // Group by display group (merging similar OSM surface types)
  const map = new Map<string, number>()
  for (const s of raw) {
    const group = surfaceGroupKey(s.surface_type)
    map.set(group, (map.get(group) ?? 0) + s.length_m)
  }

  const totalLength = Array.from(map.values()).reduce((a, b) => a + b, 0)
  if (totalLength === 0) return []

  // Build sorted list (descending by length)
  const sorted: AggregatedSurface[] = Array.from(map.entries())
    .map(([surface_type, length_m]) => ({
      surface_type,
      length_m,
      percentage: (length_m / totalLength) * 100,
    }))
    .sort((a, b) => b.length_m - a.length_m)

  // Show at least MIN_SHOWN entries, up to MAX_DISPLAYED; the remainder goes into the other bucket.
  const showCount = Math.min(Math.max(sorted.length, MIN_SHOWN), MAX_DISPLAYED)
  let displayed = sorted.slice(0, showCount)
  const overflow = sorted.slice(showCount)

  const otherLength = overflow.reduce((a, s) => a + s.length_m, 0)
  if (otherLength > 0) {
    // Collect the raw OSM types that contributed to this display group so that
    // callers can union their ranges for the other-bucket hover highlight.
    displayed = [
      ...displayed,
      {
        surface_type: '__other__',
        length_m: otherLength,
        percentage: (otherLength / totalLength) * 100,
        overflowRawTypes: overflow.map(s => s.surface_type),
      },
    ]
  }

  return displayed
}

export function aggregateHighways(raw: { path_type: string; length_m: number }[]): AggregatedSurface[] {
  // Group by path_type, summing length_m
  const map = new Map<string, number>()
  for (const s of raw) {
    map.set(s.path_type, (map.get(s.path_type) ?? 0) + s.length_m)
  }

  const totalLength = Array.from(map.values()).reduce((a, b) => a + b, 0)
  if (totalLength === 0) return []

  const sorted: AggregatedSurface[] = Array.from(map.entries())
    .map(([surface_type, length_m]) => ({
      surface_type,
      length_m,
      percentage: (length_m / totalLength) * 100,
    }))
    .sort((a, b) => b.length_m - a.length_m)

  const showCount = Math.min(Math.max(sorted.length, MIN_SHOWN), MAX_DISPLAYED)
  let displayed = sorted.slice(0, showCount)
  const overflow = sorted.slice(showCount)

  const otherLength = overflow.reduce((a, s) => a + s.length_m, 0)
  if (otherLength > 0) {
    displayed = [
      ...displayed,
      {
        surface_type: '__other__',
        length_m: otherLength,
        percentage: (otherLength / totalLength) * 100,
        // For highways, overflow types are exact OSM highway keys (not display groups),
        // so they can be looked up directly in highway_ranges.
        overflowRawTypes: overflow.map(s => s.surface_type),
      },
    ]
  }

  return displayed
}

export function formatLength(m: number): string {
  return m >= 1000 ? `${(m / 1000).toFixed(1)} km` : `${Math.round(m)} m`
}
