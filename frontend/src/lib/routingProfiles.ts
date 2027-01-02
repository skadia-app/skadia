import { isRecord } from '@/lib/isRecord'
import { modifierKeysForCapability } from '@/lib/sportModifiers'
import type { ProfileDefaultsResponse } from '@/api/routes'
import type { ModifierFilters, SportPredicate } from '@/lib/sportPredicates'

// ─── Profile Config Types ──────────────────────────────────────────────────

export const SURFACE_OPTIONS = [
  { value: 'trails', labelKey: 'routePlanner.suggestion.surface.trails' },
  { value: 'forest_roads', labelKey: 'routePlanner.suggestion.surface.forestRoads' },
  { value: 'mixed', labelKey: 'routePlanner.suggestion.surface.mixed' },
  { value: 'paved', labelKey: 'routePlanner.suggestion.surface.paved' },
] as const
export type SurfaceTendency = (typeof SURFACE_OPTIONS)[number]['value']

export interface ProfileConfig {
  profile: string
  /** Selection only. Calculations always use the accompanying values. */
  profile_id?: string
  surface_tendency?: SurfaceTendency
  sport_types?: string[]
  predicates?: SportPredicate[]
  modifier_filters?: ModifierFilters
  uphill_cost?: number
  downhill_cost?: number
  uphill_cutoff_pct?: number
  downhill_cutoff_pct?: number
  elev_penalty_buffer_m?: number
  elev_max_buffer_m?: number
  elev_buffer_reduce?: number
  max_sac_scale?: number
  sac_preferred?: number
  max_mtb_scale?: number
  max_via_ferrata?: number
  allow_unscaled_via_ferrata?: boolean
  max_trail_visibility?: number // NEW
  trail_visibility_penalty?: number // NEW
  allow_steps?: boolean
  allow_ferries?: boolean
  forest_bonus?: number
  noise_penalty?: number
  traffic_penalty?: number
  protected_bonus?: number
  cycleroute_boost?: number
  hikeroute_boost?: number
  wet_weather?: boolean
  path_preference?: number
  turn_cost?: number
  pass0_coefficient?: number
  // Offroad / snap
  snap_threshold_m?: number
  // Highway cost overrides (null from API = blocked type)
  path_cost?: number
  track_cost?: number
  track_grade1_cost?: number
  track_grade2_cost?: number
  track_grade3_cost?: number
  track_grade4_cost?: number
  track_grade5_cost?: number
  footway_cost?: number
  cycleway_cost?: number
  bridleway_cost?: number
  pedestrian_cost?: number
  residential_cost?: number
  service_cost?: number
  unclassified_cost?: number
  tertiary_cost?: number
  secondary_cost?: number
  primary_cost?: number
}

// ─── Field Metadata ────────────────────────────────────────────────────────

export type FieldSection = 'elevation' | 'difficulty' | 'environment' | 'paths' | 'behavior'

export interface FieldMeta {
  key: keyof ProfileConfig
  labelKey: `routePlanner.profileEditor.fields.${string}.label`
  type: 'number' | 'boolean' | 'int'
  min?: number
  max?: number
  step?: number
  unit?: string
  section: FieldSection
  hint?: true
}

// Typed way costs can go beyond the range of the slider.
export const WAY_COST_LIMITS = { min: 0.5, max: 50 }
export const SNAP_DISTANCE_LIMITS = { min: 10, max: 500 }

export const FIELD_METADATA: FieldMeta[] = [
  // Elevation
  {
    key: 'uphill_cost',
    labelKey: `routePlanner.profileEditor.fields.uphill_cost.label`,
    type: 'number',
    min: 0.0,
    max: 200,
    step: 1.0,
    section: 'elevation',
    hint: true,
  },
  {
    key: 'downhill_cost',
    labelKey: `routePlanner.profileEditor.fields.downhill_cost.label`,
    type: 'number',
    min: 0.0,
    max: 200,
    step: 1.0,
    section: 'elevation',
    hint: true,
  },
  {
    key: 'uphill_cutoff_pct',
    labelKey: `routePlanner.profileEditor.fields.uphill_cutoff_pct.label`,
    type: 'number',
    min: 0,
    max: 30,
    step: 0.5,
    unit: '%',
    section: 'elevation',
    hint: true,
  },
  {
    key: 'downhill_cutoff_pct',
    labelKey: `routePlanner.profileEditor.fields.downhill_cutoff_pct.label`,
    type: 'number',
    min: 0,
    max: 30,
    step: 0.5,
    unit: '%',
    section: 'elevation',
    hint: true,
  },
  {
    key: 'elev_penalty_buffer_m',
    labelKey: `routePlanner.profileEditor.fields.elev_penalty_buffer_m.label`,
    type: 'number',
    min: 0,
    max: 50,
    step: 5,
    unit: 'm',
    section: 'elevation',
    hint: true,
  },
  {
    key: 'elev_max_buffer_m',
    labelKey: `routePlanner.profileEditor.fields.elev_max_buffer_m.label`,
    type: 'number',
    min: 0,
    max: 100,
    step: 5,
    unit: 'm',
    section: 'elevation',
  },
  {
    key: 'elev_buffer_reduce',
    labelKey: `routePlanner.profileEditor.fields.elev_buffer_reduce.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'elevation',
    hint: true,
  },

  // Difficulty
  {
    key: 'max_sac_scale',
    labelKey: `routePlanner.profileEditor.fields.max_sac_scale.label`,
    type: 'int',
    min: 0,
    max: 6,
    step: 1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'sac_preferred',
    labelKey: `routePlanner.profileEditor.fields.sac_preferred.label`,
    type: 'int',
    min: 0,
    max: 6,
    step: 1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'max_mtb_scale',
    labelKey: `routePlanner.profileEditor.fields.max_mtb_scale.label`,
    type: 'int',
    min: 0,
    max: 5,
    step: 1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'max_via_ferrata',
    labelKey: `routePlanner.profileEditor.fields.max_via_ferrata.label`,
    type: 'int',
    min: 0,
    max: 6,
    step: 1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'max_trail_visibility',
    labelKey: `routePlanner.profileEditor.fields.max_trail_visibility.label`,
    type: 'int',
    min: 0,
    max: 6,
    step: 1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'trail_visibility_penalty',
    labelKey: `routePlanner.profileEditor.fields.trail_visibility_penalty.label`,
    type: 'number',
    min: 0,
    max: 2,
    step: 0.1,
    section: 'difficulty',
    hint: true,
  },
  {
    key: 'allow_steps',
    hint: true,
    labelKey: `routePlanner.profileEditor.fields.allow_steps.label`,
    type: 'boolean',
    section: 'difficulty',
  },
  {
    key: 'allow_ferries',
    hint: true,
    labelKey: `routePlanner.profileEditor.fields.allow_ferries.label`,
    type: 'boolean',
    section: 'difficulty',
  },

  // Environment
  {
    key: 'forest_bonus',
    labelKey: `routePlanner.profileEditor.fields.forest_bonus.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'environment',
    hint: true,
  },
  {
    key: 'noise_penalty',
    labelKey: `routePlanner.profileEditor.fields.noise_penalty.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'environment',
    hint: true,
  },
  {
    key: 'traffic_penalty',
    labelKey: `routePlanner.profileEditor.fields.traffic_penalty.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'environment',
    hint: true,
  },
  {
    key: 'protected_bonus',
    labelKey: `routePlanner.profileEditor.fields.protected_bonus.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'environment',
    hint: true,
  },

  // Paths
  {
    key: 'cycleroute_boost',
    labelKey: `routePlanner.profileEditor.fields.cycleroute_boost.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'paths',
    hint: true,
  },
  {
    key: 'hikeroute_boost',
    labelKey: `routePlanner.profileEditor.fields.hikeroute_boost.label`,
    type: 'number',
    min: 0.0,
    max: 1.0,
    step: 0.05,
    section: 'paths',
    hint: true,
  },
  {
    key: 'path_preference',
    labelKey: `routePlanner.profileEditor.fields.path_preference.label`,
    type: 'number',
    min: 0.0,
    max: 30,
    step: 0.5,
    section: 'paths',
    hint: true,
  },

  // Behavior
  {
    key: 'wet_weather',
    labelKey: `routePlanner.profileEditor.fields.wet_weather.label`,
    type: 'boolean',
    section: 'behavior',
    hint: true,
  },
  {
    key: 'turn_cost',
    labelKey: `routePlanner.profileEditor.fields.turn_cost.label`,
    type: 'number',
    min: 0.0,
    max: 150,
    step: 5,
    section: 'behavior',
    hint: true,
  },
  {
    key: 'pass0_coefficient',
    labelKey: `routePlanner.profileEditor.fields.pass0_coefficient.label`,
    type: 'number',
    min: 1.0,
    max: 5.0,
    step: 0.1,
    section: 'behavior',
    hint: true,
  },
]

// ─── Profile Defaults ─────────────────────────────────────────────────────

const numericKeys: (keyof ProfileDefaultsResponse & keyof ProfileConfig)[] = [
  'uphill_cost',
  'downhill_cost',
  'uphill_cutoff_pct',
  'downhill_cutoff_pct',
  'elev_penalty_buffer_m',
  'elev_max_buffer_m',
  'elev_buffer_reduce',
  'max_sac_scale',
  'sac_preferred',
  'max_mtb_scale',
  'max_via_ferrata',
  'max_trail_visibility',
  'trail_visibility_penalty',
  'forest_bonus',
  'noise_penalty',
  'traffic_penalty',
  'protected_bonus',
  'cycleroute_boost',
  'hikeroute_boost',
  'path_preference',
  'turn_cost',
  'pass0_coefficient',
  'snap_threshold_m',
  'path_cost',
  'track_cost',
  'track_grade1_cost',
  'track_grade2_cost',
  'track_grade3_cost',
  'track_grade4_cost',
  'track_grade5_cost',
  'footway_cost',
  'cycleway_cost',
  'bridleway_cost',
  'pedestrian_cost',
  'residential_cost',
  'service_cost',
  'unclassified_cost',
  'tertiary_cost',
  'secondary_cost',
  'primary_cost',
]
const boolKeys: (keyof ProfileDefaultsResponse & keyof ProfileConfig)[] = [
  'allow_steps',
  'allow_ferries',
  'wet_weather',
  'allow_unscaled_via_ferrata',
]

const scalarKeys = [...numericKeys, ...boolKeys]

/** Validate the type of a stored override, including options without editor sliders. */
function validProfileScalar(key: string, value: unknown) {
  if (key === 'surface_tendency') return SURFACE_OPTIONS.some(o => o.value === value)
  if (boolKeys.some(k => k === key)) return typeof value === 'boolean'
  if (!numericKeys.some(k => k === key)) return false
  // Manual profile edits can exceed slider maxima. Preserve the actual request.
  return FIELD_METADATA.find(field => field.key === key)?.type === 'int'
    ? Number.isInteger(value)
    : Number.isFinite(value)
}

const modifiers = new Set<string>(modifierKeysForCapability('modifier_filter'))

function named(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

function validPredicate(value: unknown): boolean {
  return (
    isRecord(value) &&
    named(value.sport) &&
    (value.sub_type === undefined || typeof value.sub_type === 'string') &&
    Object.keys(value).every(key => key === 'sport' || key === 'sub_type')
  )
}

function validOption(key: string, value: unknown): boolean {
  // Full profiles may include the imported name. Unset editor fields are omitted in JSON.
  if (value === undefined) return true
  if (key === 'profile' || key === 'name' || key === 'profile_id') return named(value)
  if (key === 'sport_types') return Array.isArray(value) && value.every(named)
  if (key === 'predicates') return Array.isArray(value) && value.every(validPredicate)
  if (key === 'modifier_filters')
    return isRecord(value) && Object.entries(value).every(([k, v]) => modifiers.has(k) && typeof v === 'boolean')
  return validProfileScalar(key, value)
}

export function validProfileConfig(config: unknown): config is ProfileConfig {
  return (
    isRecord(config) &&
    named(config.profile) &&
    Object.entries(config).every(([key, option]) => validOption(key, option))
  )
}

/** Other versions may store more options. Keep their raw copy on the line and
 * send only the individual settings this client knows how to use. */
export function readProfileConfig(raw: unknown, profile: string): ProfileConfig | undefined {
  if (!isRecord(raw) || raw.profile !== profile) return undefined
  const { modifier_filters, ...rest } = raw
  const options = Object.entries(rest).filter(([key, value]) => key !== 'name' && validOption(key, value))
  if (isRecord(modifier_filters)) {
    const known = Object.entries(modifier_filters).filter(
      ([key, value]) => modifiers.has(key) && typeof value === 'boolean',
    )
    if (known.length) options.push(['modifier_filters', Object.fromEntries(known)])
  }
  return { ...Object.fromEntries(options), profile }
}

/** The router takes the values, never a catalogue reference or display name. */
export function routingValues(config: ProfileConfig & { name?: string }): ProfileConfig {
  const { profile_id: _id, name: _name, ...values } = config
  return { ...Object.fromEntries(Object.entries(values).filter(([, value]) => value != null)), profile: config.profile }
}

/** A plain built-in profile needs only its key. Keep the selection alongside any overrides. */
export function profileSnapshot(config: ProfileConfig): ProfileConfig | undefined {
  const values = routingValues(config)
  if (config.profile_id) return { ...values, profile_id: config.profile_id }
  return Object.keys(values).length > 1 ? values : undefined
}

/** Convert a server ProfileDefaultsResponse into a ProfileConfig. */
function serverResponseToConfig(resp: ProfileDefaultsResponse): ProfileConfig {
  const cfg: ProfileConfig = {
    profile: resp.profile,
    ...(resp.surface_tendency && { surface_tendency: resp.surface_tendency }),
  }

  // null means a blocked way type or a field the profile does not set.
  for (const k of scalarKeys) {
    const val = resp[k]
    if (val !== null && val !== undefined) {
      ;(cfg as unknown as Record<string, unknown>)[k] = val
    }
  }

  return cfg
}

/** Snap distance shown until the server has named that of the profile. */
const DEFAULT_SNAP_THRESHOLD_M = 100

/** Comparable form of a profile value. The router reads an unset value as 0 or off. */
function comparable(value: unknown): string {
  const empty = !value || (typeof value === 'object' && Object.keys(value).length === 0)
  if (isRecord(value) && !empty) return JSON.stringify(value, Object.keys(value).sort())
  return JSON.stringify(empty ? null : value)
}

/** All values of a profile: the user's own over the defaults, as far as these have been loaded. */
export function effectiveProfile(config: ProfileConfig, defaults: ProfileDefaultsResponse | undefined): ProfileConfig {
  const set = Object.entries(config).filter(([, value]) => value != null)
  return {
    snap_threshold_m: DEFAULT_SNAP_THRESHOLD_M,
    ...(defaults && serverResponseToConfig(defaults)),
    ...(Object.fromEntries(set) as unknown as ProfileConfig),
  }
}

/** Whether two profiles have the same values, no matter which of them are defaults. */
export function sameProfile(
  a: ProfileConfig,
  b: ProfileConfig,
  defaults: ProfileDefaultsResponse | undefined,
): boolean {
  if (a.profile !== b.profile) return false
  const [first, second] = [effectiveProfile(a, defaults), effectiveProfile(b, defaults)]
  const keys = Object.keys({ ...first, ...second }) as (keyof ProfileConfig)[]
  return keys.every(key => {
    if (key === 'surface_tendency') return (first[key] ?? 'mixed') === (second[key] ?? 'mixed')
    if (key === 'max_mtb_scale' || key === 'max_sac_scale') return (first[key] ?? -1) === (second[key] ?? -1)
    return comparable(first[key]) === comparable(second[key])
  })
}

export function withoutProfileValues(config: ProfileConfig, keys: readonly (keyof ProfileConfig)[]): ProfileConfig {
  const next = { ...config }
  for (const key of keys) delete next[key]
  return next
}

/** Sets a value. A profile holds only values that differ from its defaults. */
export function withProfileValue<K extends keyof ProfileConfig>(
  config: ProfileConfig,
  key: K,
  value: ProfileConfig[K],
  defaults: ProfileDefaultsResponse | undefined,
): ProfileConfig {
  const withValue = { ...config, [key]: value }
  const reset = withoutProfileValues(config, [key])
  return defaults && sameProfile(withValue, reset, defaults) ? reset : withValue
}

export const SECTION_LABEL_KEYS: Record<FieldSection, `routePlanner.profileEditor.sections.${FieldSection}`> = {
  elevation: 'routePlanner.profileEditor.sections.elevation',
  difficulty: 'routePlanner.profileEditor.sections.difficulty',
  environment: 'routePlanner.profileEditor.sections.environment',
  paths: 'routePlanner.profileEditor.sections.paths',
  behavior: 'routePlanner.profileEditor.sections.behavior',
}
