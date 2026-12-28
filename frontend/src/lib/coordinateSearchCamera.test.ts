import { describe, expect, it } from 'vitest'
import { coordinateSearchCamera } from './coordinateSearchCamera'

function mapAt(zoom: number, height: number, maxZoom = 22) {
  const container = document.createElement('div')
  Object.defineProperty(container, 'clientHeight', { value: height })
  return {
    getZoom: () => zoom,
    getContainer: () => container,
    getMaxZoom: () => maxZoom,
    getPadding: () => ({ top: 0, bottom: 0 }),
  }
}

describe('coordinateSearchCamera', () => {
  it.each([
    { currentZoom: 12, targetZoom: 17 },
    { currentZoom: 19.5, targetZoom: 19.5 },
  ])('moves from zoom $currentZoom to $targetZoom', ({ currentZoom, targetZoom }) => {
    expect(coordinateSearchCamera(mapAt(currentZoom, 1200), { lat: -12, lng: 45 })).toMatchObject({
      zoom: targetZoom,
      center: [45, -12],
    })
  })

  it.each([-85.0511, 85.0511])('centers latitude %s on a tall map when zoom allows it', lat => {
    const camera = coordinateSearchCamera(mapAt(12, 1200), { lat, lng: 45 })
    expect(camera.center).toEqual([45, lat])
    expect(camera.zoom).toBeCloseTo(20.3, 1)
  })

  it.each([-85.0511, 85.0511])('keeps latitude %s as the target when the map cannot fully center it', lat => {
    const camera = coordinateSearchCamera(mapAt(12, 1200, 18), { lat, lng: 45 })
    expect(camera).toMatchObject({ center: [45, lat], zoom: 18, pitch: 0, bearing: 0, roll: 0 })
  })
})
