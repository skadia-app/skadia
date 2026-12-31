import type { TFunction } from 'i18next'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { shippedOverlay } from '@/lib/shippedOverlays'
import { isOwnMapLayer } from '@/lib/userMapLayer'

type TagLike = {
  name: string
  is_system?: boolean
  system_code?: string | null
  display_key?: string | null
  description?: string | null
  description_key?: string | null
}

const SYSTEM_TAG_CODE_KEYS: Record<string, { label: string; description: string }> = {
  round_trip: {
    label: 'tags.system.round_trip.label',
    description: 'tags.system.round_trip.description',
  },
  is_electric: {
    label: 'tags.system.is_electric.label',
    description: 'tags.system.is_electric.description',
  },
  is_commute: {
    label: 'tags.system.is_commute.label',
    description: 'tags.system.is_commute.description',
  },
  is_indoor: {
    label: 'tags.system.is_indoor.label',
    description: 'tags.system.is_indoor.description',
  },
  is_virtual: {
    label: 'tags.system.is_virtual.label',
    description: 'tags.system.is_virtual.description',
  },
  frost: {
    label: 'tags.system.frost.label',
    description: 'tags.system.frost.description',
  },
  nacht: {
    label: 'tags.system.nacht.label',
    description: 'tags.system.nacht.description',
  },
  lift: {
    label: 'tags.system.lift.label',
    description: 'tags.system.lift.description',
  },
  race: {
    label: 'tags.system.race.label',
    description: 'tags.system.race.description',
  },
  manual_entry: {
    label: 'tags.system.manual_entry.label',
    description: 'tags.system.manual_entry.description',
  },
  exclude_from_heatmap: {
    label: 'tags.system.exclude_from_heatmap.label',
    description: 'tags.system.exclude_from_heatmap.description',
  },
  interval_training: {
    label: 'tags.system.interval_training.label',
    description: 'tags.system.interval_training.description',
  },
  weather_sunny: {
    label: 'tags.system.weather_sunny.label',
    description: 'tags.system.weather_sunny.description',
  },
  weather_cloudy: {
    label: 'tags.system.weather_cloudy.label',
    description: 'tags.system.weather_cloudy.description',
  },
  weather_rain: {
    label: 'tags.system.weather_rain.label',
    description: 'tags.system.weather_rain.description',
  },
  weather_snow: {
    label: 'tags.system.weather_snow.label',
    description: 'tags.system.weather_snow.description',
  },
  weather_fog: {
    label: 'tags.system.weather_fog.label',
    description: 'tags.system.weather_fog.description',
  },
  weather_thunderstorm: {
    label: 'tags.system.weather_thunderstorm.label',
    description: 'tags.system.weather_thunderstorm.description',
  },
}

const SEEDED_SYSTEM_TAG_DESCRIPTIONS = new Set([
  'Automatisch bei Aktivitaeten die als Rundtour erkannt wurden (Sync mit is_round_trip)',
  'Automatisch bei E-Bike-Aktivitäten (Sync mit is_electric)',
  'Automatisch bei Pendel-Aktivitäten (Sync mit is_commute)',
  'Automatisch bei Indoor-Aktivitäten (Sync mit is_indoor)',
  'Automatisch bei virtuellen Aktivitäten (Sync mit is_virtual)',
  'Automatisch bei Temperaturen unter 0 Grad C',
  'Automatisch bei Aktivitaeten die in die astronomische Nacht fallen',
  'Automatisch bei Aktivitäten mit erkannten Liftfahrten',
  'Automatisch bei Wettkampf-Aktivitäten',
  'Manuell erstellte Aktivität',
  'Automatisch erkannt aus Wetterdaten',
])

const SYSTEM_TAG_KEYS: Record<string, string> = {
  Rundtour: 'tags.system.round_trip.label',
  'E-Bike': 'tags.system.is_electric.label',
  Pendeln: 'tags.system.is_commute.label',
  Indoor: 'tags.system.is_indoor.label',
  virtuell: 'tags.system.is_virtual.label',
  Virtuell: 'tags.system.is_virtual.label',
  Frost: 'tags.system.frost.label',
  frost: 'tags.system.frost.label',
  bewölkt: 'tags.system.weather_cloudy.label',
  Bewölkt: 'tags.system.weather_cloudy.label',
  sonnig: 'tags.system.weather_sunny.label',
  Sonnig: 'tags.system.weather_sunny.label',
  Regen: 'tags.system.weather_rain.label',
  regen: 'tags.system.weather_rain.label',
  Schnee: 'tags.system.weather_snow.label',
  schnee: 'tags.system.weather_snow.label',
  Nebel: 'tags.system.weather_fog.label',
  nebel: 'tags.system.weather_fog.label',
  Gewitter: 'tags.system.weather_thunderstorm.label',
  gewitter: 'tags.system.weather_thunderstorm.label',
  Nacht: 'tags.system.nacht.label',
  Lift: 'tags.system.lift.label',
  Wettkampf: 'tags.system.race.label',
  wettkampf: 'tags.system.race.label',
  manuell: 'tags.system.manual_entry.label',
  Manuell: 'tags.system.manual_entry.label',
  Ultramarathon: 'tags.system.ultra_marathon.label',
  Marathon: 'tags.system.marathon.label',
  Halbmarathon: 'tags.system.half_marathon.label',
  Intervalltraining: 'tags.system.interval_training.label',
  'Intervall-Training': 'tags.system.interval_training.label',
  'Mit Einkehr': 'tags.system.food_stop.label',
  Grenzquerung: 'tags.system.border_crossing.label',
  Laufdistanz: 'tags.system.running_distance.label',
}

const SERVICE_INTERVAL_KEYS: Record<string, string> = {
  Tauschen: 'gearPages.service.intervalNames.swap',
  Wechseln: 'gearPages.service.intervalNames.swap',
  Pruefen: 'gearPages.service.intervalNames.check',
  Prüfen: 'gearPages.service.intervalNames.check',
}

function translatedOrNull(t: TFunction, key: string | null | undefined): string | null {
  if (!key) return null
  const value = t(key)
  return value === key ? null : value
}

function translatedOrFallback(t: TFunction, key: string | null | undefined, fallback: string): string {
  return translatedOrNull(t, key) ?? fallback
}

function isVerifiedSystemTag(tag: TagLike): boolean {
  if (tag.is_system === false) return false
  return Boolean(tag.is_system || tag.system_code || tag.display_key)
}

export function displaySystemTagName(name: string, t: TFunction): string {
  return translatedOrFallback(t, SYSTEM_TAG_KEYS[name], name)
}

export function displayTagName(tag: TagLike, t: TFunction): string {
  if (!isVerifiedSystemTag(tag)) return tag.name
  const bySystemCode = tag.system_code ? translatedOrNull(t, SYSTEM_TAG_CODE_KEYS[tag.system_code]?.label) : null
  if (bySystemCode !== null) return bySystemCode
  const byDisplayKey = translatedOrNull(t, tag.display_key)
  if (byDisplayKey !== null) return byDisplayKey
  if (tag.is_system === true) return displaySystemTagName(tag.name, t)
  return tag.name
}

export function displayTagDescription(tag: TagLike, t: TFunction): string {
  const raw = tag.description ?? ''
  if (tag.is_system === false) return raw
  if (!tag.is_system && !tag.system_code && !tag.description_key) return raw
  if (tag.description === '') return ''
  if (tag.description != null && !SEEDED_SYSTEM_TAG_DESCRIPTIONS.has(tag.description)) {
    return tag.description
  }
  const bySystemCode = tag.system_code ? translatedOrNull(t, SYSTEM_TAG_CODE_KEYS[tag.system_code]?.description) : null
  if (bySystemCode !== null) return bySystemCode
  const byDescKey = translatedOrNull(t, tag.description_key)
  if (byDescKey !== null) return byDescKey
  return raw
}

export function displayAutomationRuleName(
  rule: { name: string; is_system?: boolean; system_type?: string | null },
  t: TFunction,
): string {
  if (rule.is_system && rule.system_type) {
    return translatedOrFallback(t, `automation.system_rules.${rule.system_type}.label`, rule.name)
  }
  return displaySystemTagName(rule.name, t)
}

export function displayServiceIntervalName(name: string, t: TFunction): string {
  return translatedOrFallback(t, SERVICE_INTERVAL_KEYS[name], name)
}

/** Names the built-in base maps are installed with (migrations 000333 and 000335). */
const SHIPPED_MAP_LAYER_NAMES: ReadonlyMap<string, string> = new Map([
  ['osm', 'OSM'],
  ['topo', 'Topo'],
  ['cyclosm', 'CyclOSM'],
  ['satellite', 'Satellit'],
  ['dark', 'Dunkel'],
  ['local', 'Lokal'],
  ['offline', 'Offline'],
])

/** Translates the name of a built-in map unless an administrator renamed it. */
export function displayMapLayerName(layer: MapLayer | UserMapLayer, t: TFunction): string {
  if (!('is_system' in layer)) return layer.name
  if (shippedOverlay(layer)?.name === layer.name) {
    return translatedOrFallback(t, `map.shippedOverlays.names.${layer.key}`, layer.name)
  }
  if (!layer.is_system || SHIPPED_MAP_LAYER_NAMES.get(layer.key) !== layer.name) return layer.name
  return translatedOrFallback(t, `map.baseLayers.${layer.key}`, layer.name)
}

/** Plain-text name of a map in a picker; says so when it is the user's own. */
export function mapLayerPickerText(layer: MapLayer, t: TFunction): string {
  const name = displayMapLayerName(layer, t)
  return isOwnMapLayer(layer) ? t('map.ownMapAria', { name }) : name
}
