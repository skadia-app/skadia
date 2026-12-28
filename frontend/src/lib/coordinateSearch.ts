import { MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { type MapCoordinates, normalizeMapCoordinates } from '@/lib/mapCoordinates'

export type CoordinateSearchError = 'coordinateFormat' | 'coordinateRange'

type CoordinateSearchInput = { kind: 'coordinate'; point: MapCoordinates } | { kind: CoordinateSearchError }

const COORDINATE_CHARACTERS = /^[\d\s.,+°-]+$/
const DIGITS_ONLY = /^\d+$/
const COORDINATE_PAIR = /^([+-]?\d+(?:\.\d+)?)\s*,\s*([+-]?\d+(?:\.\d+)?)$/

/** Returns null for queries handled by the place search, including possible postcodes. */
export function parseCoordinateSearch(query: string): CoordinateSearchInput | null {
  const text = query.trim()
  if (!COORDINATE_CHARACTERS.test(text) || DIGITS_ONLY.test(text)) return null

  const pair = COORDINATE_PAIR.exec(text)
  if (!pair) return { kind: 'coordinateFormat' }

  const lat = Number(pair[1])
  const lng = Number(pair[2])
  // Typed longitudes must already be in range, even if they name another copy of the world.
  const point = Math.abs(lng) <= MAX_LONGITUDE ? normalizeMapCoordinates({ lat, lng }) : null
  return point ? { kind: 'coordinate', point } : { kind: 'coordinateRange' }
}
