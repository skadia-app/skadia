import { normalizeLng } from './catmull-rom'
import { MAX_LATITUDE } from './mapLayerArea'

export type MapCoordinates = { lat: number; lng: number }

/** Map events can refer to any visible copy of the world. Keep full precision for writes. */
export function normalizeMapCoordinates({ lat, lng }: MapCoordinates): MapCoordinates | null {
  if (!Number.isFinite(lat) || Math.abs(lat) > MAX_LATITUDE || !Number.isFinite(lng)) return null
  return { lat, lng: normalizeLng(lng) }
}

function decimalDegrees(value: number) {
  const text = value.toFixed(6)
  return text === '-0.000000' ? '0.000000' : text
}

export function formatMapCoordinates({ lat, lng }: MapCoordinates): string {
  return `${decimalDegrees(lat)}, ${decimalDegrees(lng)}`
}
