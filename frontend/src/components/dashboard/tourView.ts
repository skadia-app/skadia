import type { TourPoint } from '@/api/activities'
import { MAX_LATITUDE, MAX_LONGITUDE } from '@/lib/mapLayerArea'
import { latToWorldY, lngToWorldX, worldXToLng, worldYToLat } from '@/lib/webMercator'

// Positions of the track over a terrain picture and a map, in the projection of the maps.
// The world has the size it has at zoom 0.

const METERS_PER_WORLD_UNIT = 40_075_017 / (lngToWorldX(180, 0) - lngToWorldX(-180, 0))
/** The view changes in steps of this width, so that the browser can use a picture again. */
const WIDTH_STEP = 40
const PADDING = 24
/** On a narrow picture the sources stand above the middle of the track. */
const NARROW = { width: 640, top: 46 }
/** The track stays above the profile, which is cut out of the lower edge. */
const TRACK_SHARE = 0.78
const PROFILE_SHARE = 0.22
const PROFILE_BOTTOM = 12
/** Cover the highest profile marker, including its stroke. */
const PROFILE_MARK_MARGIN = 6
/** A round of the block would show only a few posts of the elevation model. */
const MIN_WIDTH_M = 2000
/** Limits of the server. */
const MAX_SPAN_DEGREES = 3
const MAX_PICTURE = { width: 2000, height: 1000 }
/** Flat tours keep a flat profile. */
const MIN_PROFILE_RANGE_M = 300
/** Up to the first difference in elevation there is no terrain to see, from the second on it is shown in full. */
const TERRAIN_FROM_M = 80
const TERRAIN_FULL_M = 400

export interface Size {
  width: number
  height: number
}

export interface PictureArea {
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
  area: PictureArea | null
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
  const padTop = width < NARROW.width ? NARROW.top : PADDING
  const room = Math.max(height * TRACK_SHARE - padTop - PADDING, 1)
  const scale = Math.min(
    Math.max(fitted - 2 * PADDING, 1) / (east - west),
    room / (south - north),
    (fitted * metersPerUnit) / MIN_WIDTH_M,
  )
  const middle = padTop + room / 2
  const toX = (x: number) => width / 2 + (x - centerX) * scale
  const toY = (y: number) => middle + (y - centerY) * scale
  const project = (lng: number, lat: number): [number, number] => [
    toX(lngToWorldX(unwrap(lng, first[0]), 0)),
    toY(latToWorldY(lat, 0)),
  ]

  const outward = (value: number, round: (value: number) => number) => round(value * 1e4) / 1e4
  const bbox: PictureArea['bbox'] = [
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
  if (!drawable) return { project, area: null }

  const left = toX(lngToWorldX(bbox[0], 0))
  const top = toY(latToWorldY(bbox[3], 0))
  return {
    project,
    area: {
      bbox,
      left,
      top,
      width: toX(lngToWorldX(bbox[2], 0)) - left,
      height: toY(latToWorldY(bbox[1], 0)) - top,
    },
  }
}

function areaParams(area: PictureArea, density: number): URLSearchParams {
  const possible = Math.min(density, MAX_PICTURE.width / area.width, MAX_PICTURE.height / area.height)
  return new URLSearchParams({
    bbox: area.bbox.join(','),
    width: String(Math.floor(area.width * possible)),
    height: String(Math.floor(area.height * possible)),
  })
}

/** The address of the terrain picture for an area, with the aspect ratio of the area. */
export function reliefPath(area: PictureArea, theme: 'light' | 'dark', pixelRatio: number): string {
  // More than two pixels per point do not show in a shaded picture.
  const params = areaParams(area, pixelRatio > 1 ? 2 : 1)
  params.set('theme', theme)
  return `/elevation/relief?${params}`
}

/** What to ask the map of an area for. Its forms are sharp at any pixel ratio. */
export function areaMapQuery(area: PictureArea): string {
  return areaParams(area, 1).toString()
}

/** The difference between the highest and the lowest point, 0 without elevations. */
export function elevationRange(lines: readonly (readonly TourPoint[])[]): number {
  let lowest = Infinity
  let highest = -Infinity
  for (const [, , , elevation] of lines.flat()) {
    if (elevation === null) continue
    lowest = Math.min(lowest, elevation)
    highest = Math.max(highest, elevation)
  }
  return highest > lowest ? highest - lowest : 0
}

/** Whether a tour counts as flat. */
export function isFlat(rangeM: number): boolean {
  return rangeM <= TERRAIN_FROM_M
}

/** How strong the terrain is shown for a tour, from 0 to 1. */
export function terrainStrength(rangeM: number): number {
  return Math.min(1, Math.max(0, (rangeM - TERRAIN_FROM_M) / (TERRAIN_FULL_M - TERRAIN_FROM_M)))
}

const pathOf = (points: readonly (readonly [number, number])[]) =>
  points.map(([x, y], index) => `${index ? 'L' : 'M'}${x.toFixed(1)} ${y.toFixed(1)}`).join('')

/** The track as an SVG path, without a line between two legs. */
export function trackPath(lines: readonly (readonly TourPoint[])[], view: TourView): string {
  return lines.map(line => pathOf(line.map(([lng, lat]) => view.project(lng, lat)))).join('')
}

export interface TourProfile {
  /** The area below, closed along the bottom of the view. */
  ground: string
  /** Height of the interactive area measured from the bottom. */
  hitHeight: number
  x: (distanceM: number) => number
  y: (elevationM: number) => number
  /** The upper edge between two places of the view. */
  top: (from: number, to: number) => number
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

  const known = points.flatMap(([, , distanceM, elevationM]): [number, number][] =>
    elevationM === null ? [] : [[x(distanceM), y(elevationM)]],
  )
  return {
    ground: `${pathOf([[0, height], [0, known[0][1]], ...known, [width + 1, known[known.length - 1][1]], [width + 1, height]])}Z`,
    hitHeight: height * PROFILE_SHARE + PROFILE_BOTTOM + PROFILE_MARK_MARGIN,
    x,
    y,
    top: (from, to) => {
      // The points next to the stretch as well, as the edge is a line between them.
      const first = Math.max(0, known.findIndex(([at]) => at >= from) - 1)
      const last = known.findIndex(([at]) => at >= to)
      return Math.min(...known.slice(first, last < 0 ? undefined : last + 1).map(([, edge]) => edge))
    },
  }
}
