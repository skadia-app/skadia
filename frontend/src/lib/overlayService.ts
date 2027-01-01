// Asks the map service (WMS) of an overlay what it says about its layers at the moment.
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { radarTimes } from './radar/images'
import { loadMapService } from '@/lib/mapService'
import { asksForImages, legendAddress, requestedLayers, requestedStyles } from '@/lib/mapServiceAddress'
import type { MapServiceLayer } from '@/lib/serviceCapabilities'
import { shippedOverlay } from '@/lib/shippedOverlays'
import { expandSwitch } from '@/lib/tileTemplate'
import { parseTimes, type TimeStep } from '@/lib/wmsTime'

/** The image that explains the colours of a layer. */
interface Legend {
  /** Of the layers it is for. */
  title: string
  address: string
}

export interface OverlayService {
  /** The times it can be drawn for, the newest first. */
  times: TimeStep[]
  /** Of the layers with one, from top to bottom. */
  legends: Legend[]
}

/** The address of its images on the first of its servers. */
const serviceOf = (layer: MapLayer | UserMapLayer): string => expandSwitch(layer.url_template ?? '')[0]

/** Whether the browser can ask the service of a map. Of one that Skadia loads it may not even know the server. */
export const hasOverlayService = (layer: MapLayer | UserMapLayer): boolean =>
  layer.source_kind === 'raster_tiles' && !layer.proxy_through_backend && asksForImages(serviceOf(layer))

/** Whether its service may have a legend for a map. */
export const hasOverlayLegend = (layer: MapLayer | UserMapLayer): boolean =>
  layer.source_kind === 'radar_composite' || (hasOverlayService(layer) && !shippedOverlay(layer)?.withoutLegend)

/** The legends of the layers a map shows, each once. */
function legendsOf(address: string, layers: MapServiceLayer[], names: string[]): Legend[] {
  const styles = requestedStyles(
    address,
    layers.flatMap(layer => layer.styles.map(({ name }) => name)),
  )
  const titles = new Map<string, string[]>()
  // The service draws the first layer at the bottom.
  for (const [i, name] of [...names.entries()].reverse()) {
    const layer = layers.find(other => other.name === name)
    const style = styles[i]
    const named = style ? layer?.styles.find(other => other.name === style)?.legend : layer?.legend
    const image = named && legendAddress(named, address)
    if (layer && image) titles.set(image, [...(titles.get(image) ?? []), layer.title])
  }
  return [...titles].map(([image, of]) => ({ title: of.join(', '), address: image }))
}

/** Throws when the service does not answer. */
export async function loadOverlayService(layer: MapLayer | UserMapLayer, signal: AbortSignal): Promise<OverlayService> {
  if (layer.source_kind === 'radar_composite') return { times: await radarTimes(signal), legends: [] }
  const address = serviceOf(layer)
  const result = await loadMapService(address, signal)
  if (result === null) throw new DOMException('stopped', 'AbortError')
  if ('problem' in result) throw new Error(`map service: ${result.problem.kind}`)
  const { layers } = result.service
  const names = requestedLayers(
    address,
    layers.flatMap(({ name }) => name ?? []),
  )
  const listed = layers.find(({ name, times }) => times !== null && names.includes(name))?.times
  return {
    times: listed ? parseTimes(listed, Date.now()) : [],
    legends: shippedOverlay(layer)?.withoutLegend ? [] : legendsOf(address, layers, names),
  }
}
