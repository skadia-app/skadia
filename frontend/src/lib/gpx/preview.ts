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
