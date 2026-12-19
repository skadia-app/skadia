import { StrictMode } from 'react'
import { act, render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { LocationPinMiniMap } from './LocationPinMiniMap'

const mapMocks = vi.hoisted(() => {
  const maps: FakeMap[] = []
  const markers: FakeMarker[] = []
  class FakeMap {
    handlers = new Map<string, (...args: any[]) => void>()
    remove = vi.fn()
    setStyle = vi.fn()
    flyTo = vi.fn()
    getBounds = () => ({ contains: () => false })
    constructor() {
      maps.push(this)
    }
    on(event: string, handler: (...args: any[]) => void) {
      this.handlers.set(event, handler)
      return this
    }
    emit(event: string, data?: unknown) {
      this.handlers.get(event)?.(data)
    }
  }
  class FakeMarker {
    position: [number, number] = [0, 0]
    handlers = new Map<string, () => void>()
    addTo = vi.fn(() => this)
    setLngLat = vi.fn((position: [number, number]) => {
      this.position = position
      return this
    })
    getLngLat = () => ({ lng: this.position[0], lat: this.position[1] })
    constructor() {
      markers.push(this)
    }
    on(event: string, handler: () => void) {
      this.handlers.set(event, handler)
      return this
    }
    emit(event: string) {
      this.handlers.get(event)?.()
    }
  }
  return { maps, markers, FakeMap, FakeMarker }
})

// Keep map events under test control; never open a WebGL context or request tiles.
vi.mock('@/lib/maplibre', () => ({ Map: mapMocks.FakeMap, Marker: mapMocks.FakeMarker }))
vi.mock('@/hooks/useBaseMapStyle', () => ({
  useBaseMapStyle: () => ({ style: { version: 8, sources: {}, layers: [] }, styleKey: 'test' }),
}))

describe('LocationPinMiniMap', () => {
  beforeEach(() => {
    mapMocks.maps.length = 0
    mapMocks.markers.length = 0
  })

  it('uses coordinates entered before map load without recreating the map', () => {
    const onCoordinatesChange = vi.fn()
    const { rerender } = render(<LocationPinMiniMap lat={null} lng={null} onCoordinatesChange={onCoordinatesChange} />)
    rerender(<LocationPinMiniMap lat={0} lng={0} onCoordinatesChange={onCoordinatesChange} />)
    act(() => mapMocks.maps[0].emit('load'))

    expect(mapMocks.maps).toHaveLength(1)
    expect(mapMocks.markers[0].setLngLat).toHaveBeenLastCalledWith([0, 0])
    expect(mapMocks.maps[0].flyTo).toHaveBeenCalledWith({ center: [0, 0], zoom: 11 })
    expect(onCoordinatesChange).not.toHaveBeenCalled()
  })

  it('keeps post-load input, click and drag updates working on the same map', () => {
    const onCoordinatesChange = vi.fn()
    const { rerender } = render(<LocationPinMiniMap lat={5} lng={4} onCoordinatesChange={onCoordinatesChange} />)
    act(() => mapMocks.maps[0].emit('load'))
    rerender(<LocationPinMiniMap lat={7} lng={6} onCoordinatesChange={onCoordinatesChange} />)
    expect(mapMocks.markers[0].setLngLat).toHaveBeenLastCalledWith([6, 7])
    expect(mapMocks.maps[0].flyTo).toHaveBeenLastCalledWith({ center: [6, 7], zoom: 11 })

    act(() => mapMocks.maps[0].emit('click', { lngLat: { lng: 8, lat: 9 } }))
    expect(mapMocks.markers[0].setLngLat).toHaveBeenLastCalledWith([8, 9])
    expect(onCoordinatesChange).toHaveBeenLastCalledWith(9, 8)
    mapMocks.markers[0].position = [10, 11]
    act(() => mapMocks.markers[0].emit('dragend'))
    expect(onCoordinatesChange).toHaveBeenLastCalledWith(11, 10)
    expect(mapMocks.maps).toHaveLength(1)
  })

  it('ignores a disposed map load without replacing the live marker', () => {
    const onCoordinatesChange = vi.fn()
    const { rerender } = render(
      <StrictMode>
        <LocationPinMiniMap lat={5} lng={4} onCoordinatesChange={onCoordinatesChange} />
      </StrictMode>,
    )
    const [disposed, live] = mapMocks.maps
    expect(disposed.remove).toHaveBeenCalledOnce()
    act(() => live.emit('load'))
    act(() => disposed.emit('load'))
    rerender(
      <StrictMode>
        <LocationPinMiniMap lat={7} lng={6} onCoordinatesChange={onCoordinatesChange} />
      </StrictMode>,
    )
    expect(mapMocks.markers).toHaveLength(1)
    expect(mapMocks.markers[0].setLngLat).toHaveBeenLastCalledWith([6, 7])
    expect(mapMocks.markers[0].addTo).toHaveBeenCalledWith(live)
  })

  it('ignores queued map and marker events after unmount', () => {
    const onCoordinatesChange = vi.fn()
    const { unmount } = render(<LocationPinMiniMap lat={5} lng={4} onCoordinatesChange={onCoordinatesChange} />)
    const map = mapMocks.maps[0]
    act(() => map.emit('load'))
    const marker = mapMocks.markers[0]
    unmount()
    act(() => {
      map.emit('click', { lngLat: { lng: 8, lat: 9 } })
      marker.emit('dragend')
      map.emit('load')
    })
    expect(onCoordinatesChange).not.toHaveBeenCalled()
    expect(mapMocks.markers).toHaveLength(1)
  })
})
