import { Point } from 'maplibre-gl'
import { describe, expect, it } from 'vitest'
import type * as maplibregl from '@/lib/maplibre'
import { clickedTrackPoint } from './trackClicks'

const track = [
  { lng: 12, lat: 47 },
  { lng: 12.01, lat: 47 },
]

/** A map on which one degree has the given number of pixels. */
function clickAt(pxPerDegree: number, lng: number, lat: number) {
  const project = ([x, y]: [number, number]) => new Point(x * pxPerDegree, -y * pxPerDegree)
  const map = { project } as unknown as maplibregl.Map
  const click = { lngLat: { lng, lat }, point: project([lng, lat]) } as unknown as maplibregl.MapMouseEvent
  return clickedTrackPoint(map, track, click)
}

describe('clickedTrackPoint', () => {
  it('takes the closest point of the track', () => {
    expect(clickAt(100_000, 12.0001, 47.0005)).toBe(0)
    expect(clickAt(100_000, 12.0098, 47.0005)).toBe(1)
  })

  it('ignores a click far away in meters and on the screen', () => {
    expect(clickAt(100_000, 12, 47.01)).toBeNull()
  })

  it('accepts a click close on the screen while the map shows a large area', () => {
    expect(clickAt(1000, 12, 47.01)).toBe(0)
  })

  it('finds nothing without a track', () => {
    expect(clickedTrackPoint({} as maplibregl.Map, [], {} as maplibregl.MapMouseEvent)).toBeNull()
  })
})
