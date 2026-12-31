import { lngNear, normalizeLng } from '@/lib/catmull-rom'
import { drawingBounds, EARTH_RADIUS_M } from '@/lib/geoUtils'
import type { MapArea } from '@/lib/mapLayerArea'
import { distance } from '../ruler/geometry'
import {
  corners,
  drawingView,
  footprint,
  ground,
  position,
  project,
  rad,
  unproject,
  type Position,
  type View,
  type XY,
} from './projection'

type PolygonArea = { kind: 'polygon'; points: Position[] }
export type CircleArea = { kind: 'circle'; center: Position; radiusM: number }
export type Rectangle = { kind: 'rectangle'; area: PolygonArea; view: View; bounds: [XY, XY] }
export type Circle = { kind: 'circle'; area: CircleArea; bearing: number }
export type Selection = { kind: 'viewport'; area: PolygonArea } | Rectangle | Circle
export type DrawingMode = 'circle' | 'rectangle'
export type Handle = 'center' | 'radius' | 0 | 1 | 2 | 3

export function captureViewport(map: Parameters<typeof drawingView>[0]): Selection | null {
  const points = footprint(drawingView(map))
  return points && { kind: 'viewport', area: { kind: 'polygon', points } }
}

function rectangle(view: View, bounds: [XY, XY]): Rectangle | null {
  const points = footprint(view, bounds)
  return points && { kind: 'rectangle', view, bounds, area: { kind: 'polygon', points } }
}

export function circleCenter(point: XY): Position | null {
  if (point.y < 0 || point.y > 1) return null
  const [lng, lat] = position(point)
  return [normalizeLng(lng), lat]
}

function circle(center: Position | null, edge: XY): Circle | null {
  if (!center || edge.y < 0 || edge.y > 1) return null
  const [lng, lat] = center
  const [east, north] = position(edge)
  const delta = normalizeLng(east - lng)
  const radiusM = distance({ lng: 0, lat }, { lng: delta, lat: north })
  // Ignore sub-micrometre noise from the projection round trip.
  if (!(radiusM > 1e-6 && radiusM < Math.PI * EARTH_RADIUS_M)) return null
  const bearing = Math.atan2(
    Math.sin(delta * rad) * Math.cos(north * rad),
    Math.sin((north - lat) * rad) + 2 * Math.sin(lat * rad) * Math.cos(north * rad) * Math.sin((delta * rad) / 2) ** 2,
  )
  return { kind: 'circle', area: { kind: 'circle', center, radiusM }, bearing }
}

// Rotate the center by the angular distance in its local north/east frame.
export function circlePoint({ center: [lng, lat], radiusM }: CircleArea, bearing: number): Position {
  const angle = radiusM / EARTH_RADIUS_M
  const north = Math.sin(angle) * Math.cos(bearing)
  const east = Math.sin(angle) * Math.sin(bearing)
  const forward = Math.cos(angle)
  const x = forward * Math.cos(lat * rad) - north * Math.sin(lat * rad)
  const z = forward * Math.sin(lat * rad) + north * Math.cos(lat * rad)
  return [lng + Math.atan2(east, x) / rad, Math.atan2(z, Math.hypot(x, east)) / rad]
}

export function draw(mode: DrawingMode, view: View, start: XY, target: XY) {
  const origin = unproject(view, start)
  if (!origin) return null
  if (mode === 'circle') return circle(circleCenter(origin), target)
  const end = project(view, target)
  return end && rectangle(view, [start, end])
}

function rectangleCenter({ view, bounds: [a, b] }: Rectangle) {
  return unproject(view, { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 })!
}

function rectangleCorners({ view, bounds: [a, b] }: Rectangle) {
  return corners(a, b).map(p => unproject(view, p)!)
}

export function handles(selection: Selection): { id: Handle; point: XY }[] {
  if (selection.kind === 'viewport') return []
  if (selection.kind === 'circle') {
    const { area, bearing } = selection
    const center = ground(area.center)
    let edge = ground(circlePoint(area, bearing))
    // After translation the old azimuth can leave the map. A meridian
    // towards the equator still reaches the rim inside the displayable band.
    if (!(edge.y >= 0 && edge.y <= 1)) edge = ground(circlePoint(area, area.center[1] > 0 ? Math.PI : 0))
    return [
      { id: 'center', point: center },
      { id: 'radius', point: edge },
    ]
  }
  return [
    { id: 'center', point: rectangleCenter(selection) },
    ...rectangleCorners(selection).map((point, i) => ({ id: i as Handle, point })),
  ]
}

export function adjust(selection: Circle, handle: Handle, target: XY): Circle | null
export function adjust(selection: Selection, handle: Handle, target: XY): Circle | Rectangle | null
export function adjust(selection: Selection, handle: Handle, target: XY) {
  if (selection.kind === 'viewport') return null
  if (selection.kind === 'circle') {
    if (handle === 'radius') return circle(selection.area.center, target)
    const center = handle === 'center' ? circleCenter(target) : null
    return center && { ...selection, area: { ...selection.area, center } }
  }
  const { view, bounds } = selection
  if (handle === 'center') {
    const center = rectangleCenter(selection)
    const origin = { x: view.origin.x + (target.x - center.x), y: view.origin.y + (target.y - center.y) }
    return rectangle({ ...view, origin }, bounds)
  }
  if (handle === 'radius') return null
  return resizeCorner(selection, handle, target)
}

function resizeCorner({ view, bounds }: Rectangle, handle: number, target: XY) {
  const p = project(view, target)
  if (!p) return null
  const [a, b] = bounds
  const left = handle === 0 || handle === 3
  const top = handle === 0 || handle === 1
  return rectangle(view, [
    { x: left ? p.x : a.x, y: top ? p.y : a.y },
    { x: left ? b.x : p.x, y: top ? b.y : p.y },
  ])
}

// A straight segment in the projected plane follows a rhumb line on the sphere.
// Preserve long spans (including whole worlds) instead of taking the shorter arc.
function sideLength(a: XY, b: XY) {
  const delta = (position(b)[1] - position(a)[1]) * rad
  const scale =
    Math.abs(b.y - a.y) > 1e-9 ? Math.abs(delta / (b.y - a.y)) : 2 * Math.PI * Math.cos(position(a)[1] * rad)
  return EARTH_RADIUS_M * scale * Math.hypot(b.x - a.x, b.y - a.y)
}

export function sideLengths(selection: Rectangle) {
  const points = rectangleCorners(selection)
  return points.map((p, i) => sideLength(p, points[(i + 1) % 4]))
}

export function boundsNear([west, south, east, north]: MapArea, near: number): MapArea {
  const center = (west + east) / 2
  const offset = lngNear(center, near) - center
  return [west + offset, south, east + offset, north]
}

// Fit the same geographic selection in the world nearest the current camera.
// A spherical cap reaching either pole covers every longitude.
export function selectionBounds({ area }: Selection, near: number): MapArea {
  if (area.kind === 'circle') {
    const [lng, lat] = area.center
    const center = lngNear(lng, near)
    const angle = area.radiusM / EARTH_RADIUS_M
    const span = Math.abs(lat) + angle / rad >= 90 ? 180 : Math.asin(Math.sin(angle) / Math.cos(lat * rad)) / rad
    const limit = position({ x: 0, y: 0 })[1]
    return [center - span, Math.max(-limit, lat - angle / rad), center + span, Math.min(limit, lat + angle / rad)]
  }
  return boundsNear(drawingBounds(area.points) ?? [Infinity, Infinity, -Infinity, -Infinity], near)
}
