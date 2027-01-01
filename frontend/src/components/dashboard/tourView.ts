import type { TourPoint } from '@/api/activities'
import { MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'

// Positions of the track over a terrain picture, in the projection of the maps.
// The world has the size it has at zoom 0.

const METERS_PER_WORLD_UNIT = 40_075_017 / (lngToWorldX(180, 0) - lngToWorldX(-180, 0))
/** The view changes in steps of this width, so that the browser can use a picture again. */
const WIDTH_STEP = 40
const PADDING = 24
/** Below are the profile and, above its highest point, the label of the shown point. */
const TRACK_SHARE = 0.66
const PROFILE_SHARE = 0.24
const PROFILE_BOTTOM = 10
/** Cover the highest profile marker, including its stroke. */
const PROFILE_MARK_MARGIN = 6
/** A round of the block would show only a few posts of the elevation model. */
const MIN_WIDTH_M = 2000
/** Limits of the server. */
const MAX_SPAN_DEGREES = 3
const MAX_PICTURE = { width: 2000, height: 1000 }
/** Flat tours keep a flat profile. */
const MIN_PROFILE_RANGE_M = 50

export interface Size {
  width: number
  height: number
}

export interface ReliefArea {
  /** West, south, east, north. */
  bbox: [number, number, number, number]
  /** Where the picture lies over the view. */
  left: number
  top: number
  width: number
  height: number
}

export interface TourView {
  project: (lng: number, lat: number) => [x: number, y: number]
  /** Null if the area is larger than the server draws or crosses the 180th meridian. */
  relief: ReliefArea | null
}

/** Longitudes beyond 180 degrees for a track that crosses the meridian, so that it stays in one piece. */
function unwrap(lng: number, origin: number): number {
  return lng - 360 * Math.round((lng - origin) / 360)
}

/** Places the track in a view of the given size. Null without a point. */
export function tourView(lines: readonly (readonly TourPoint[])[], { width, height }: Size): TourView | null {
  const first = lines.find(line => line.length > 0)?.[0]
  if (!first || width <= 0 || height <= 0) return null

  let west = Infinity
  let east = -Infinity
  let north = Infinity
  let south = -Infinity
  for (const line of lines) {
    for (const [lng, lat] of line) {
      const x = lngToWorldX(unwrap(lng, first[0]), 0)
      const y = latToWorldY(lat, 0)
      west = Math.min(west, x)
      east = Math.max(east, x)
      north = Math.min(north, y)
      south = Math.max(south, y)
    }
  }

  // The track fits into the smallest width of the step and the picture covers the largest.
  const fitted = Math.max(WIDTH_STEP, Math.floor(width / WIDTH_STEP) * WIDTH_STEP)
  const covered = fitted + WIDTH_STEP
  const centerX = (west + east) / 2
  const centerY = (north + south) / 2
  const metersPerUnit = METERS_PER_WORLD_UNIT * Math.cos((worldYToLat(centerY, 0) * Math.PI) / 180)
  const scale = Math.min(
    Math.max(fitted - 2 * PADDING, 1) / (east - west),
    Math.max(height * TRACK_SHARE - 2 * PADDING, 1) / (south - north),
    (fitted * metersPerUnit) / MIN_WIDTH_M,
  )
  const middle = (height * TRACK_SHARE) / 2
  const toX = (x: number) => width / 2 + (x - centerX) * scale
  const toY = (y: number) => middle + (y - centerY) * scale
  const project = (lng: number, lat: number): [number, number] => [
    toX(lngToWorldX(unwrap(lng, first[0]), 0)),
    toY(latToWorldY(lat, 0)),
  ]

  const outward = (value: number, round: (value: number) => number) => round(value * 1e4) / 1e4
  const bbox: ReliefArea['bbox'] = [
    outward(worldXToLng(centerX - covered / 2 / scale, 0), Math.floor),
    outward(worldYToLat(centerY + (height - middle) / scale, 0), Math.floor),
    outward(worldXToLng(centerX + covered / 2 / scale, 0), Math.ceil),
    outward(worldYToLat(centerY - middle / scale, 0), Math.ceil),
  ]
  const drawable =
    bbox[0] >= -MAX_LONGITUDE &&
    bbox[2] <= MAX_LONGITUDE &&
    bbox[1] >= -MAX_LATITUDE &&
    bbox[3] <= MAX_LATITUDE &&
    bbox[2] - bbox[0] <= MAX_SPAN_DEGREES &&
    bbox[3] - bbox[1] <= MAX_SPAN_DEGREES
  if (!drawable) return { project, relief: null }

  const left = toX(lngToWorldX(bbox[0], 0))
  const top = toY(latToWorldY(bbox[3], 0))
  return {
    project,
    relief: {
      bbox,
      left,
      top,
      width: toX(lngToWorldX(bbox[2], 0)) - left,
      height: toY(latToWorldY(bbox[1], 0)) - top,
    },
  }
}

/** The address of the terrain picture for an area, with the aspect ratio of the area. */
export function reliefPath(area: ReliefArea, theme: 'light' | 'dark', pixelRatio: number): string {
  // More than two pixels per point do not show in a shaded picture.
  const density = Math.min(pixelRatio > 1 ? 2 : 1, MAX_PICTURE.width / area.width, MAX_PICTURE.height / area.height)
  const params = new URLSearchParams({
    bbox: area.bbox.join(','),
    width: String(Math.floor(area.width * density)),
    height: String(Math.floor(area.height * density)),
    theme,
  })
  return `/elevation/relief?${params}`
}

const pathOf = (points: readonly (readonly [number, number])[]) =>
  points.map(([x, y], index) => `${index ? 'L' : 'M'}${x.toFixed(1)} ${y.toFixed(1)}`).join('')

/** The track as an SVG path, without a line between two legs. */
export function trackPath(lines: readonly (readonly TourPoint[])[], view: TourView): string {
  return lines.map(line => pathOf(line.map(([lng, lat]) => view.project(lng, lat)))).join('')
}

export interface TourProfile {
  /** The elevations, without a line where they are missing and between two legs. */
  line: string
  /** The area below, closed along the bottom of the view. */
  ground: string
  /** Height of the interactive area measured from the bottom. */
  hitHeight: number
  x: (distanceM: number) => number
  y: (elevationM: number) => number
}

/** The elevation profile along the bottom of the view. Null without elevations. */
export function tourProfile(lines: readonly (readonly TourPoint[])[], { width, height }: Size): TourProfile | null {
  const points = lines.flat()
  const elevations = points.flatMap(point => (point[3] === null ? [] : [point[3]]))
  const total = points.at(-1)?.[2] ?? 0
  if (elevations.length < 2 || total <= 0) return null

  const lowest = Math.min(...elevations)
  const range = Math.max(Math.max(...elevations) - lowest, MIN_PROFILE_RANGE_M)
  const x = (distanceM: number) => (distanceM / total) * width
  const y = (elevationM: number) => height - PROFILE_BOTTOM - ((elevationM - lowest) / range) * height * PROFILE_SHARE

  const parts: [number, number][][] = []
  for (const line of lines) {
    let part: [number, number][] | null = null
    for (const [, , distanceM, elevationM] of line) {
      if (elevationM === null) {
        part = null
        continue
      }
      if (!part) {
        part = []
        parts.push(part)
      }
      part.push([x(distanceM), y(elevationM)])
    }
  }
  const known = parts.flat()
  return {
    line: parts.map(pathOf).join(''),
    ground: `${pathOf([[0, height], [0, known[0][1]], ...known, [width, known[known.length - 1][1]], [width, height]])}Z`,
    hitHeight: height * PROFILE_SHARE + PROFILE_BOTTOM + PROFILE_MARK_MARGIN,
    x,
    y,
  }
}

/** The point closest to a distance; the points are in the order of their distance. */
export function pointAt(points: readonly TourPoint[], distanceM: number): TourPoint | undefined {
  let low = 0
  let high = points.length - 1
  while (low < high) {
    const middle = (low + high) >> 1
    if (points[middle][2] < distanceM) low = middle + 1
    else high = middle
  }
  const before = points[low - 1]
  return before && distanceM - before[2] < points[low][2] - distanceM ? before : points[low]
}
