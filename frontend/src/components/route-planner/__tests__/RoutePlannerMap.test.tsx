import { createRef } from 'react'
import { act, render } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetAuthSession } from '@/lib/authSession'
import { holdCamera } from '@/lib/mapCamera'
import { beginViewportSession, loadViewport } from '@/lib/mapViewport'
import type { RoutePlannerMapHandle } from '../RoutePlannerMap'

const api = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', () => ({ apiClient: api }))

const maplibreMock = vi.hoisted(() => {
  class LngLatBoundsMock {
    points: [number, number][] = []

    constructor(sw?: [number, number], ne?: [number, number]) {
      if (sw) this.points.push(sw)
      if (ne) this.points.push(ne)
    }

    extend(coord: [number, number]) {
      this.points.push(coord)
      return this
    }

    isEmpty() {
      return this.points.length === 0
    }

    getSouthWest() {
      const lngs = this.points.map(p => p[0])
      const lats = this.points.map(p => p[1])
      return { lng: Math.min(...lngs), lat: Math.min(...lats) }
    }

    getNorthEast() {
      const lngs = this.points.map(p => p[0])
      const lats = this.points.map(p => p[1])
      return { lng: Math.max(...lngs), lat: Math.max(...lats) }
    }
  }

  class MapMock {
    fitBounds = vi.fn()
    addControl = vi.fn()
    on = vi.fn()
    remove = vi.fn()
    resize = vi.fn(() => {
      for (const [event, listener] of this.on.mock.calls) if (event === 'moveend') listener()
    })
    getCenter = vi.fn(() => ({ lng: 11, lat: 47 }))
    getZoom = vi.fn(() => 9)

    constructor(public options: unknown) {
      maplibreMock.maps.push(this)
    }
  }

  class MarkerMock {
    setLngLat = vi.fn(() => this)
    addTo = vi.fn(() => this)
    remove = vi.fn()

    constructor(public options: unknown) {
      maplibreMock.markers.push(this)
    }
  }

  return {
    maps: [] as MapMock[],
    markers: [] as MarkerMock[],
    LngLatBoundsMock,
    MapMock,
    MarkerMock,
    NavigationControlMock: class {},
  }
})

vi.mock('maplibre-gl', () => ({
  default: {
    Map: maplibreMock.MapMock,
    Marker: maplibreMock.MarkerMock,
    LngLatBounds: maplibreMock.LngLatBoundsMock,
    NavigationControl: maplibreMock.NavigationControlMock,
  },
  Map: maplibreMock.MapMock,
  Marker: maplibreMock.MarkerMock,
  LngLatBounds: maplibreMock.LngLatBoundsMock,
  NavigationControl: maplibreMock.NavigationControlMock,
}))

import { RoutePlannerMap } from '../RoutePlannerMap'

function renderRoutePlannerMap(fullRouteCoords: [number, number][] = []) {
  const ref = createRef<RoutePlannerMapHandle>()
  render(
    <RoutePlannerMap
      ref={ref}
      initialStyle={{ version: 8, sources: {}, layers: [] }}
      initialCenter={[11, 47]}
      initialZoom={9}
      onMapReady={() => {}}
      onMapDispose={() => {}}
      onStyleLoad={map => map.resize()}
      onTilesLoadingChange={() => {}}
      fullRouteCoords={fullRouteCoords}
      getViewportSnapshot={() => ({
        center: [11, 47],
        zoom: 9,
        viewMode: 'tracks',
        baseStyle: 'osm',
      })}
    />,
  )
  const map = maplibreMock.maps.at(-1)
  if (!map) throw new Error('map mock was not constructed')
  if (!ref.current) throw new Error('RoutePlannerMapHandle was not attached')
  return { ref, map }
}

describe('RoutePlannerMapHandle', () => {
  beforeEach(() => {
    resetAuthSession()
    api.mockReset().mockResolvedValue(null)
    maplibreMock.maps.length = 0
    maplibreMock.markers.length = 0
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe = vi.fn()
        disconnect = vi.fn()
      },
    )
  })

  afterEach(() => resetAuthSession())

  it.each(['unset', 'stored', 'failed'])(
    'does not save a %s camera on resize/style load but saves a real pan once',
    async state => {
      vi.useFakeTimers()
      try {
        if (state === 'stored')
          api.mockResolvedValueOnce({ center: [11, 47], zoom: 9, viewMode: 'tracks', baseStyle: 'osm' })
        if (state === 'failed') api.mockRejectedValueOnce(new TypeError('offline'))
        await beginViewportSession('account').ready
        const { map } = renderRoutePlannerMap()
        const emit = (event: string) =>
          act(() => {
            for (const [name, listener] of map.on.mock.calls) if (name === event) listener()
          })
        act(() => map.resize())
        emit('style.load')
        emit('zoomend')
        await vi.advanceTimersByTimeAsync(600)
        expect(api.mock.calls.filter(([, options]) => options?.method === 'PUT')).toHaveLength(0)
        map.getCenter.mockReturnValue({ lng: 12, lat: 48 })
        emit('moveend')
        emit('zoomend')
        await vi.advanceTimersByTimeAsync(500)
        const puts = api.mock.calls.filter(([, options]) => options?.method === 'PUT')
        expect(puts).toHaveLength(1)
        expect(puts[0]?.[1]?.body).toMatchObject({ center: [12, 48], zoom: 9 })
      } finally {
        resetAuthSession()
        vi.useRealTimers()
      }
    },
  )

  it('keeps temporary fits, pans and delayed style restores out of the account camera until a fresh gesture', async () => {
    const initial = { center: [11, 47], zoom: 9, viewMode: 'tracks', baseStyle: 'osm' }
    api.mockResolvedValueOnce(initial)
    await beginViewportSession('account').ready
    const { map } = renderRoutePlannerMap()
    const emit = (event: string, originalEvent?: Event) => {
      for (const [name, listener] of map.on.mock.calls) if (name === event) listener({ originalEvent })
    }
    function move(lng: number, gesture = false) {
      emit('movestart', gesture ? new MouseEvent('mousedown') : undefined)
      map.getCenter.mockReturnValue({ lng, lat: 47 })
      emit('moveend')
    }
    const release = holdCamera(map as unknown as import('maplibre-gl').Map)
    move(12)
    move(13, true)
    expect(loadViewport()).toEqual(initial)
    release()
    emit('style.load')
    move(14)
    expect(loadViewport()).toEqual(initial)
    move(15, true)
    expect(loadViewport()?.center).toEqual([15, 47])
  })

  it('RoutePlannerMapHandle.setHoverPoint creates+positions marker', () => {
    const { ref, map } = renderRoutePlannerMap()

    act(() => {
      ref.current!.setHoverPoint({ lat: 47.1, lng: 11.2 })
    })

    expect(maplibreMock.markers).toHaveLength(1)
    expect(maplibreMock.markers[0].setLngLat).toHaveBeenCalledWith([11.2, 47.1])
    expect(maplibreMock.markers[0].addTo).toHaveBeenCalledWith(map)
  })

  it('RoutePlannerMapHandle.setHoverPoint(null) removes marker', () => {
    const { ref } = renderRoutePlannerMap()

    act(() => {
      ref.current!.setHoverPoint({ lat: 47.1, lng: 11.2 })
      ref.current!.setHoverPoint(null)
    })

    expect(maplibreMock.markers[0].remove).toHaveBeenCalledTimes(1)
  })

  it('RoutePlannerMapHandle.fitBoundsToBBox calls map.fitBounds with padding 48', () => {
    const { ref, map } = renderRoutePlannerMap()

    act(() => {
      ref.current!.fitBoundsToBBox([11, 47, 12, 48])
    })

    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.fitBounds).toHaveBeenCalledWith(expect.any(maplibreMock.LngLatBoundsMock), {
      padding: 48,
      animate: undefined,
      maxZoom: undefined,
    })
  })

  it('RoutePlannerMapHandle.fitBoundsToFullRoute uses cached full-route bounds', () => {
    const { ref, map } = renderRoutePlannerMap([
      [11, 47],
      [11.5, 47.5],
      [12, 48],
    ])

    act(() => {
      ref.current!.fitBoundsToFullRoute()
    })

    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.fitBounds).toHaveBeenCalledWith(expect.any(maplibreMock.LngLatBoundsMock), {
      padding: 80,
      maxZoom: expect.any(Number),
    })
  })
})
