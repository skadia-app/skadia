// Asks the map service (WMS) of an overlay what it says about its layers at the moment.
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { loadMapService } from '@/lib/mapService'
import { requestedLayers } from '@/lib/mapServiceAddress'
import { expandSwitch } from '@/lib/tileTemplate'
import { parseTimes, type TimeStep } from '@/lib/wmsTime'

export interface OverlayService {
  /** The times it can be drawn for, the newest first. */
  times: TimeStep[]
}

/** The address of its images on the first of its servers. */
const serviceOf = (layer: MapLayer | UserMapLayer): string => expandSwitch(layer.url_template ?? '')[0]

/** Throws when the service does not answer. */
export async function loadOverlayService(layer: MapLayer | UserMapLayer, signal: AbortSignal): Promise<OverlayService> {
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
  return { times: listed ? parseTimes(listed, Date.now()) : [] }
}
