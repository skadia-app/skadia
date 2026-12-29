import type { RouteElevationPoint } from '@/api/routes'

export const limits = {
  bytes: 16 * 1024 * 1024,
  points: 50_000,
  waypoints: 1_000,
  parts: 500,
  depth: 64,
  distanceM: 1_000_000_000,
} as const

export type GpxPosition = [lng: number, lat: number]
export interface GpxLine {
  id: number
  kind: 'trk' | 'rte'
  source: number
  part: number
  parts: number
  name: string
  type: string
  coordinates: GpxPosition[]
  profile: RouteElevationPoint[]
  distanceM: number
}

export interface GpxNotice {
  reason: 'coordinate' | 'latitude' | 'empty' | 'distance' | 'elevation'
  kind: 'trk' | 'rte' | 'wpt'
  source: number
  segment?: number
  count: number
}

export interface GpxPreview {
  metadataName: string
  lines: GpxLine[]
  waypoints: { coordinates: GpxPosition; name: string }[]
  notices: GpxNotice[]
}

export type GpxFailure = keyof typeof limits | 'file' | 'encoding' | 'xml' | 'doctype' | 'format' | 'empty' | 'read'
export type GpxResult = { preview: GpxPreview } | { error: GpxFailure; notices?: GpxNotice[] }

export function fileProblem(file: File): GpxFailure | null {
  if (!/\.gpx$/i.test(file.name) || file.webkitRelativePath) return 'file'
  return file.size > limits.bytes ? 'bytes' : null
}

export const GPX_NAME_LIMIT = 200

/** Reserve the part number before shortening a suggestion. Never truncate user input. */
export function gpxLabel(value: string, suffix = '') {
  const text = value.trim()
  const limit = GPX_NAME_LIMIT - Array.from(suffix).length
  const chars: string[] = []
  for (const c of text) {
    if (chars.length === limit) return chars.slice(0, -1).join('') + '…' + suffix
    chars.push(c)
  }
  return text + suffix
}
