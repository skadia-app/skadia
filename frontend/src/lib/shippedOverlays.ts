// The overlays every installation starts with (migration map_layers_weather).
import type { TFunction } from 'i18next'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'

interface ShippedOverlay {
  /** Name it is installed with. */
  name: string
  /** What it shows for the past was measured, and for the future it is a forecast. */
  measured?: true
  /** The service has no legend that explains anything. */
  withoutLegend?: true
}

const SHIPPED_OVERLAYS: Readonly<Record<string, ShippedOverlay | undefined>> = {
  dwd_satellite: { name: 'Satellite image', withoutLegend: true },
  dwd_temperature_forecast: { name: 'Temperature forecast' },
  dwd_rain_forecast: { name: 'Rain forecast' },
  dwd_rain_radar: { name: 'Rain radar', measured: true },
  eumetnet_radar: { name: 'European rain radar' },
  dwd_wind_forecast: { name: 'Wind forecast', withoutLegend: true },
}

/** Undefined for all other maps, also for one with the same key that Skadia has not shipped. */
export const shippedOverlay = (layer: MapLayer | UserMapLayer): ShippedOverlay | undefined =>
  'is_system' in layer && layer.is_system ? SHIPPED_OVERLAYS[layer.key] : undefined

/** The key of the text that says what an overlay shows and what it cannot tell, null when there is none. */
export const shippedOverlayNote = (layer: MapLayer | UserMapLayer): string | null =>
  'is_system' in layer && shippedOverlay(layer) ? `map.shippedOverlays.notes.${layer.key}` : null

/** Whether an overlay that shows measurements shows a forecast for the time `at`. */
export const isForecastOf = (layer: MapLayer | UserMapLayer, at: number): boolean =>
  shippedOverlay(layer)?.measured === true && at > Date.now()

/** The processing note also applies when the administrator edits the provider credit. */
export function localiseRadarCredit(layer: MapLayer, t: TFunction): MapLayer {
  if (layer.source_kind !== 'radar_composite') return layer
  const attribution = [layer.attribution?.trim(), t('map.layers.radar.colourised')].filter(Boolean).join(', ')
  return { ...layer, attribution }
}
