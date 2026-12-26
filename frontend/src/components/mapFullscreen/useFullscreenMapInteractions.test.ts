import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Map as LibreMap } from '@/lib/maplibre'
import type { StreamPoint } from '@/api/types'
import type { TFunction } from 'i18next'
import { useFullscreenMapState, useFullscreenMapLifecycle } from './useFullscreenMap'
import { useFullscreenMapInteractions } from './useFullscreenMapInteractions'

const mocks = vi.hoisted(() => {
  type Movement = { originalEvent?: Event }

  // URL requests leave the outgoing style ready while their response is pending.
  // A successful replacement must run the real app's style-load/restore listener.
  class FakeLifecycleMap {
    ready = true
    width = 800
    height = 600
    padding = { top: 0, bottom: 0, left: 0, right: 0 }
    center = { lng: 10, lat: 20 }
    zoom = 5
    bearing = 0
    pitch = 0
    roll = 0
    replacementCamera = { center: { lng: 8, lat: 7 }, zoom: 6, bearing: 90, pitch: 35, roll: 12 }
    deferAnimations = false
    cameraModified = false
    pendingCamera: unknown = null
    camera: unknown = { center: [10, 20], zoom: 5 }
    sources = new Set<string>()
    handlers = new Map<string, Set<(movement: Movement) => void>>()
    setStyle = vi.fn((_style: unknown) => this)
    isStyleLoaded = () => this.ready
    getCenter = () => this.center
    getZoom = () => this.zoom
    getBearing = () => this.bearing
    getPitch = () => this.pitch
    getRoll = () => this.roll
    getCanvas = () => ({ clientWidth: this.width, clientHeight: this.height })
    getPadding = () => this.padding
    addControl = vi.fn()
    resize = vi.fn()
    addLayer = vi.fn()
    getLayer = vi.fn()
    addSource = (id: string) => this.sources.add(id)
    getSource = (id: string) => this.sources.has(id)
    cameraForBounds = vi.fn((bounds: { coordinates: [number, number][] }, { padding }: { padding: number }) => {
      const availableWidth = this.width - this.padding.left - this.padding.right - 2 * padding
      const availableHeight = this.height - this.padding.top - this.padding.bottom - 2 * padding
      if (availableWidth < 0 || availableHeight < 0) return undefined
      if (availableWidth === 0 || availableHeight === 0) throw new Error('Invalid LngLat object: (NaN, NaN)')
      const lngs = bounds.coordinates.map(([lng]) => lng)
      const lats = bounds.coordinates.map(([, lat]) => lat)
      return {
        center: { lng: (Math.min(...lngs) + Math.max(...lngs)) / 2, lat: (Math.min(...lats) + Math.max(...lats)) / 2 },
        zoom: 10,
        bearing: 0,
      }
    })
    fitBounds = vi.fn(
      (bounds: { coordinates: [number, number][] }, options: { padding: number; duration?: number }) => {
        const camera = this.cameraForBounds(bounds, options)
        if (!camera) return
        if (this.deferAnimations && options.duration !== 0) {
          this.pendingCamera = bounds.coordinates
          return
        }
        this.camera = bounds.coordinates
        this.cameraModified ||=
          camera.center.lng !== this.center.lng ||
          camera.center.lat !== this.center.lat ||
          camera.zoom !== this.zoom ||
          camera.bearing !== this.bearing
        this.center = camera.center
        this.zoom = camera.zoom
        this.bearing = camera.bearing
        this.emit('move')
      },
    )
    jumpTo = vi.fn(
      (camera: {
        center: { lng: number; lat: number }
        zoom: number
        bearing?: number
        pitch?: number
        roll?: number
      }) => {
        this.pendingCamera = null
        this.camera = camera
        const { center, zoom, bearing = this.bearing, pitch = this.pitch, roll = this.roll } = camera
        this.cameraModified ||=
          center.lng !== this.center.lng ||
          center.lat !== this.center.lat ||
          zoom !== this.zoom ||
          bearing !== this.bearing ||
          pitch !== this.pitch ||
          roll !== this.roll
        this.center = center
        this.zoom = zoom
        this.bearing = bearing
        this.pitch = pitch
        this.roll = roll
        this.emit('move')
      },
    )
    on = (
      event: string,
      handler: string | ((movement: Movement) => void),
      layerHandler?: (movement: Movement) => void,
    ) => {
      const callback = typeof handler === 'string' ? layerHandler! : handler
      if (!this.handlers.has(event)) this.handlers.set(event, new Set())
      this.handlers.get(event)!.add(callback)
      return this
    }
    off = (event: string, handler: (movement: Movement) => void) => {
      this.handlers.get(event)?.delete(handler)
      return this
    }
    emit(event: string, movement: Movement = {}) {
      for (const handler of [...(this.handlers.get(event) ?? [])]) handler(movement)
    }
    rotateFromInput(bearing: number) {
      this.bearing = bearing
      this.cameraModified = true
      this.emit('move', { originalEvent: new MouseEvent('mousemove') })
    }
    remove = vi.fn(() => this.emit('remove'))
    finishStyle() {
      // A native style default can interrupt a fit before its first rendered frame.
      if (this.deferAnimations && !this.cameraModified) this.jumpTo(this.replacementCamera)
      this.sources.clear()
      this.emit('style.load')
    }
  }

  return {
    FakeLifecycleMap,
    maps: [] as FakeLifecycleMap[],
    markers: [] as { setLngLat: ReturnType<typeof vi.fn>; remove: ReturnType<typeof vi.fn> }[],
  }
})
vi.mock('@/lib/summitMarkers', () => ({ registerSummitMarkerImages: () => () => {} }))
vi.mock('@/lib/maplibre', () => ({
  Map: class extends mocks.FakeLifecycleMap {
    constructor() {
      super()
      mocks.maps.push(this)
    }
  },
  NavigationControl: class {},
  Popup: class {
    remove = vi.fn()
  },
  Marker: class {
    constructor() {
      mocks.markers.push(this)
    }
    setLngLat = vi.fn(() => this)
    addTo = vi.fn(() => this)
    remove = vi.fn()
  },
  LngLatBounds: class {
    coordinates: [number, number][] = []
    extend = vi.fn((coordinate: [number, number]) => {
      this.coordinates.push(coordinate)
      return this
    })
  },
}))

const streams: StreamPoint[] = [
  { time: '2026-01-01T00:00:00Z', lat: 20, lng: 30, distance_m: 0 },
  { time: '2026-01-01T00:01:00Z', lat: 21, lng: 31, distance_m: 100 },
  { time: '2026-01-01T00:02:00Z', lat: null, lng: null, distance_m: 200 },
  { time: '2026-01-01T00:03:00Z', lat: 22, lng: 32, distance_m: 300 },
]
function setup(loaded = true) {
  const listeners = new Map<string, Set<() => void>>()
  const onceListeners = new Map<string, Set<() => void>>()
  const map = {
    isStyleLoaded: vi.fn(() => loaded),
    fitBounds: vi.fn(),
    cameraForBounds: vi.fn(() => ({ center: [30, 20], zoom: 10 })),
    getCanvas: () => ({ clientWidth: 800, clientHeight: 600 }),
    getPadding: () => ({ top: 0, bottom: 0, left: 0, right: 0 }),
    on: vi.fn((event: string, handler: () => void) => {
      if (!listeners.has(event)) listeners.set(event, new Set())
      listeners.get(event)!.add(handler)
    }),
    once: vi.fn((event: string, handler: () => void) => {
      if (!onceListeners.has(event)) onceListeners.set(event, new Set())
      onceListeners.get(event)!.add(handler)
    }),
    off: vi.fn((event: string, handler: () => void) => {
      listeners.get(event)?.delete(handler)
      onceListeners.get(event)?.delete(handler)
    }),
    listenerCount: () =>
      [...listeners.values(), ...onceListeners.values()].reduce((count, handlers) => count + handlers.size, 0),
    emit: (event: string) => {
      const handlers = [...(listeners.get(event) ?? [])]
      const onceHandlers = [...(onceListeners.get(event) ?? [])]
      for (const handler of handlers) handler()
      for (const handler of onceHandlers) {
        onceListeners.get(event)?.delete(handler)
        handler()
      }
    },
  }
  const mapRef = { current: map as unknown as LibreMap | null }
  const result = renderHook(() =>
    useFullscreenMapInteractions(
      mapRef,
      streams,
      [
        [30, 20],
        [31, 21],
        [32, 22],
      ],
      (_map, runFit) => runFit(600),
    ),
  )
  return { map, mapRef, ...result }
}

describe('fullscreen map interactions', () => {
  it('reuses the hover marker and removes it for samples without coordinates', () => {
    const { result } = setup()
    result.current.moveMarker(0)
    const marker = mocks.markers.at(-1)!
    expect(marker.setLngLat).toHaveBeenLastCalledWith([30, 20])
    result.current.moveMarker(1)
    expect(mocks.markers.at(-1)).toBe(marker)
    expect(marker.setLngLat).toHaveBeenLastCalledWith([31, 21])
    result.current.moveMarker(2)
    expect(marker.remove).toHaveBeenCalledTimes(1)
    result.current.moveMarker(null)
    expect(marker.remove).toHaveBeenCalledTimes(1)
  })

  it('fits a selected segment only when enough positions exist', () => {
    const { map, result } = setup()
    result.current.highlightMapSegment(1, 2)
    expect(map.fitBounds).not.toHaveBeenCalled()
    result.current.highlightMapSegment(0, 1)
    expect(map.fitBounds).toHaveBeenCalledWith(expect.anything(), { padding: 50, maxZoom: 18, duration: 600 })
    result.current.clearMapHighlight()
    expect(map.fitBounds).toHaveBeenLastCalledWith(expect.anything(), { padding: 60, maxZoom: 15, duration: 600 })
  })

  it('fits after a later style load without needing another initial map load', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    expect(map.fitBounds).not.toHaveBeenCalled()
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('style.load')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [30, 20],
          [31, 21],
        ],
      }),
      { padding: 50, maxZoom: 18, duration: 600 },
    )
    map.emit('load')
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('only applies the newest requested fit when styles finish loading', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    result.current.clearMapHighlight()
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('style.load')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [30, 20],
          [31, 21],
          [32, 22],
        ],
      }),
      { padding: 60, maxZoom: 15, duration: 600 },
    )
  })

  it('removes pending camera work when the interaction owner unmounts', () => {
    const { map, result, unmount } = setup(false)
    result.current.highlightMapSegment(0, 1)
    expect(map.listenerCount()).toBeGreaterThan(0)
    unmount()
    expect(map.listenerCount()).toBe(0)
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('style.load')
    map.emit('load')
    expect(map.fitBounds).not.toHaveBeenCalled()
  })

  it('does not move the camera on style changes without a pending fit', () => {
    const { map, result } = setup(false)
    result.current.moveMarker(0)
    map.emit('style.load')
    map.emit('load')
    expect(map.fitBounds).not.toHaveBeenCalled()
  })

  it('ignores a pending fit when its map is no longer current', () => {
    const { map, mapRef, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    mapRef.current = null
    map.emit('style.load')
    map.emit('load')
    expect(map.fitBounds).not.toHaveBeenCalled()
  })

  it('cancels a delayed selection when a newer fit can run immediately', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    map.isStyleLoaded.mockReturnValue(true)
    result.current.clearMapHighlight()
    map.emit('style.load')
    map.emit('load')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [30, 20],
          [31, 21],
          [32, 22],
        ],
      }),
      { padding: 60, maxZoom: 15, duration: 600 },
    )
  })

  it('fits a selection after the initial style event when the map finishes loading', () => {
    const { map, result } = setup(false)
    map.emit('style.load')
    result.current.highlightMapSegment(0, 1)
    map.emit('render')
    expect(map.fitBounds).not.toHaveBeenCalled()
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('load')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [30, 20],
          [31, 21],
        ],
      }),
      { padding: 50, maxZoom: 18, duration: 600 },
    )
    expect(map.listenerCount()).toBe(0)
  })

  it('fits after transient tile loading without another style or initial load event', () => {
    const { map, result } = setup()
    map.emit('style.load')
    map.emit('load')
    map.isStyleLoaded.mockReturnValue(false)
    result.current.clearMapHighlight()
    map.emit('render')
    expect(map.fitBounds).not.toHaveBeenCalled()
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('render')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [30, 20],
          [31, 21],
          [32, 22],
        ],
      }),
      { padding: 60, maxZoom: 15, duration: 600 },
    )
    expect(map.listenerCount()).toBe(0)
    map.emit('style.load')
    map.emit('render')
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('keeps waiting when a style event precedes source readiness', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    map.emit('style.load')
    expect(map.fitBounds).not.toHaveBeenCalled()
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('render')
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.listenerCount()).toBe(0)
  })

  it('cleans up every pending handler when the map is removed', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    map.emit('remove')
    expect(map.listenerCount()).toBe(0)
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('render')
    map.emit('style.load')
    expect(map.fitBounds).not.toHaveBeenCalled()
  })

  it('cleans up handlers when a render observes a replaced map', () => {
    const { map, mapRef, result, rerender } = setup(false)
    result.current.highlightMapSegment(0, 1)
    mapRef.current = null
    rerender()
    expect(map.listenerCount()).toBe(0)
    map.isStyleLoaded.mockReturnValue(true)
    map.emit('render')
    map.emit('style.load')
    expect(map.fitBounds).not.toHaveBeenCalled()
  })

  it('ignores callbacks already captured before a newer selection canceled them', () => {
    const { map, result } = setup(false)
    result.current.highlightMapSegment(0, 1)
    const stale = [...map.on.mock.calls, ...map.once.mock.calls].find(([event]) => event === 'style.load')![1]
    result.current.highlightMapSegment(1, 3)
    map.isStyleLoaded.mockReturnValue(true)
    stale()
    expect(map.fitBounds).not.toHaveBeenCalled()
    map.emit('render')
    map.emit('style.load')
    expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        coordinates: [
          [31, 21],
          [32, 22],
        ],
      }),
      { padding: 50, maxZoom: 18, duration: 600 },
    )
    expect(map.listenerCount()).toBe(0)
  })
})

function setupLifecycle({ height = 600, deferAnimations = false, points = streams } = {}) {
  const container = document.createElement('div')
  Object.defineProperties(container, { clientWidth: { value: 800 }, clientHeight: { value: 600 } })
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
  const coordinates = points
    .filter((point): point is StreamPoint & { lng: number; lat: number } => point.lng != null && point.lat != null)
    .map(({ lng, lat }) => [lng, lat] as [number, number])
  const hook = renderHook(
    ({ styleKey }) => {
      const state = useFullscreenMapState()
      state.mapContainerRef.current = container
      const applyCameraFit = useFullscreenMapLifecycle(state, {
        streams: points,
        coordinates,
        sportColor: '#f97316',
        resolvedStyle: `https://maps.example.test/${styleKey}.json`,
        resolvedStyleKey: styleKey,
        t: ((key: string) => key) as TFunction,
        formatElevation: String,
      })
      return useFullscreenMapInteractions(state.mapRef, points, coordinates, applyCameraFit)
    },
    { initialProps: { styleKey: 'initial' } },
  )
  const map = mocks.maps.at(-1)!
  map.height = height
  map.deferAnimations = deferAnimations
  act(() => {
    map.emit('style.load')
    map.emit('load')
  })
  map.center = { lng: 10, lat: 20 }
  map.zoom = 5
  map.fitBounds.mockClear()
  map.jumpTo.mockClear()
  return { ...hook, map }
}

describe('fullscreen camera intent during URL style switches', () => {
  afterEach(() => vi.unstubAllGlobals())

  it.each(['selection', 'full track'] as const)(
    'keeps the newest %s fit after the delayed style restoration',
    intent => {
      const { map, result, rerender } = setupLifecycle()
      rerender({ styleKey: 'replacement' })
      expect(map.setStyle).toHaveBeenLastCalledWith('https://maps.example.test/replacement.json')
      act(() => {
        result.current.highlightMapSegment(0, 1)
        if (intent === 'full track') result.current.clearMapHighlight()
        else result.current.highlightMapSegment(1, 3)
        map.emit('render') // Still the outgoing ready style, not the requested style.
      })
      const expected =
        intent === 'full track'
          ? [
              [30, 20],
              [31, 21],
              [32, 22],
            ]
          : [
              [31, 21],
              [32, 22],
            ]
      expect(map.camera).toEqual(expected)
      const fits = map.fitBounds.mock.calls.length
      act(() => map.finishStyle())
      expect(map.camera).toEqual(expected)
      expect(map.jumpTo).not.toHaveBeenCalled()
      expect(map.fitBounds).toHaveBeenCalledTimes(fits)
    },
  )

  it.each(['selection', 'full track'] as const)('retains the snapshot when the viewport cannot fit the %s', intent => {
    const { map, result, rerender } = setupLifecycle()
    map.height = 90
    rerender({ styleKey: 'replacement' })
    const previousCamera = map.camera
    act(() => {
      if (intent === 'selection') result.current.highlightMapSegment(0, 1)
      else result.current.clearMapHighlight()
    })
    expect(map.camera).toEqual(previousCamera)
    act(() => map.finishStyle())
    expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
    expect(map.camera).toEqual({ center: { lng: 10, lat: 20 }, zoom: 5 })
  })

  it.each([
    { intent: 'selection', width: 800, height: 100, bottom: 0 },
    { intent: 'full track', width: 800, height: 120, bottom: 0 },
    { intent: 'selection', width: 100, height: 600, bottom: 0 },
    { intent: 'full track', width: 800, height: 127, bottom: 7 },
  ])(
    'retains the snapshot at a zero-sized $intent fit ($width × $height with $bottom inset)',
    ({ intent, width, height, bottom }) => {
      const { map, result, rerender } = setupLifecycle()
      map.width = width
      map.height = height
      map.padding.bottom = bottom
      rerender({ styleKey: 'replacement' })
      act(() => {
        if (intent === 'selection') result.current.highlightMapSegment(0, 1)
        else result.current.clearMapHighlight()
        map.finishStyle()
      })
      expect(map.fitBounds).not.toHaveBeenCalled()
      expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
    },
  )

  it('keeps the snapshot if native fit rejects a viewport before the CSS size catches up', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    map.cameraForBounds.mockImplementationOnce(() => {
      throw new Error('Invalid LngLat object: (NaN, NaN)')
    })
    act(() => {
      result.current.highlightMapSegment(0, 1)
      map.finishStyle()
    })
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
  })

  it('restores the latest fit target rather than an older snapshot when no movement is needed', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    const center = { lng: 30.5, lat: 20.5 }
    map.center = center
    map.zoom = 10
    map.cameraModified = true
    act(() => {
      result.current.highlightMapSegment(0, 1)
      map.finishStyle()
    })
    expect(map.jumpTo).toHaveBeenCalledTimes(1)
    expect(map.getCenter()).toEqual(center)
    expect(map.getZoom()).toBe(10)
  })

  it.each(['selection', 'full track'] as const)(
    'restores the full camera of a feasible %s that left the native camera unmodified',
    intent => {
      const points = [
        { ...streams[0], lng: -67.5, lat: 0 },
        { ...streams[1], lng: 67.5, lat: 0 },
      ]
      const { map, result, rerender } = setupLifecycle({ height: 90, deferAnimations: true, points })
      const center = { lng: 0, lat: 0 }
      map.center = center
      map.zoom = 0
      map.width = intent === 'selection' ? 292 : 312
      map.height = intent === 'selection' ? 110 : 130
      map.cameraForBounds.mockReturnValue({ center, zoom: 0, bearing: 0 })
      rerender({ styleKey: 'replacement' })
      act(() => {
        if (intent === 'selection') result.current.highlightMapSegment(0, 1)
        else result.current.clearMapHighlight()
        expect(map.cameraModified).toBe(false)
        map.emit('move', { originalEvent: new MouseEvent('click') }) // An input that did not move the camera.
        map.finishStyle()
      })
      expect(map.jumpTo).toHaveBeenNthCalledWith(1, map.replacementCamera)
      expect(map.getCenter()).toEqual(center)
      expect(map.getZoom()).toBe(0)
      expect([map.getBearing(), map.getPitch(), map.getRoll()]).toEqual([0, 0, 0])
    },
  )

  it.each(['selection', 'full track'] as const)(
    'keeps user rotation made after a no-op %s while the incoming style loads',
    intent => {
      const { map, result, rerender } = setupLifecycle()
      const center = intent === 'selection' ? { lng: 30.5, lat: 20.5 } : { lng: 31, lat: 21 }
      map.center = center
      map.zoom = 10
      rerender({ styleKey: 'replacement' })
      act(() => {
        if (intent === 'selection') result.current.highlightMapSegment(0, 1)
        else result.current.clearMapHighlight()
        map.rotateFromInput(45)
        map.finishStyle()
      })
      expect(map.getBearing()).toBe(45)
      expect(map.jumpTo).not.toHaveBeenCalled()
    },
  )

  it('treats a rotation-only fit as camera movement', () => {
    const { map, result, rerender } = setupLifecycle()
    map.center = { lng: 30.5, lat: 20.5 }
    map.zoom = 10
    map.rotateFromInput(45)
    rerender({ styleKey: 'replacement' })
    act(() => {
      result.current.highlightMapSegment(0, 1)
      map.finishStyle()
    })
    expect(map.getBearing()).toBe(0)
    expect(map.jumpTo).not.toHaveBeenCalled()
  })

  it('does not discard the ordinary snapshot on manual movement without an explicit fit', () => {
    const { map, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    act(() => {
      map.center = { lng: 38, lat: 42 }
      map.rotateFromInput(45)
      map.finishStyle()
    })
    expect(map.getCenter()).toEqual({ lng: 10, lat: 20 })
    expect(map.getBearing()).toBe(45)
  })

  it('keeps the incoming style angles if there was no explicit camera intent', () => {
    const { map, rerender } = setupLifecycle({ height: 90, deferAnimations: true })
    rerender({ styleKey: 'replacement' })
    act(() => map.finishStyle())
    expect(map.getCenter()).toEqual({ lng: 10, lat: 20 })
    expect(map.getZoom()).toBe(5)
    expect([map.getBearing(), map.getPitch(), map.getRoll()]).toEqual([90, 35, 12])
  })

  it.each(['selection', 'full track'] as const)(
    'applies a feasible %s before style defaults can interrupt its first animation frame',
    intent => {
      const { map, result, rerender } = setupLifecycle({ height: 90, deferAnimations: true })
      // The initial automatic fit was too large; a smaller fit or a resize now permits one.
      map.height = intent === 'selection' ? 110 : 130
      rerender({ styleKey: 'replacement' })
      act(() => {
        if (intent === 'selection') result.current.highlightMapSegment(0, 1)
        else result.current.clearMapHighlight()
        map.finishStyle()
      })
      expect(map.camera).toEqual(
        intent === 'selection'
          ? [
              [30, 20],
              [31, 21],
            ]
          : [
              [30, 20],
              [31, 21],
              [32, 22],
            ],
      )
      expect(map.pendingCamera).toBeNull()
      expect(map.jumpTo).not.toHaveBeenCalled()
      expect(map.fitBounds).toHaveBeenCalledExactlyOnceWith(expect.anything(), expect.objectContaining({ duration: 0 }))
    },
  )

  it('keeps the newest queued fit when the outgoing style becomes ready before replacement', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    map.ready = false
    act(() => {
      result.current.highlightMapSegment(0, 1)
      result.current.clearMapHighlight()
      map.ready = true
      map.emit('render')
    })
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    act(() => map.finishStyle())
    expect(map.camera).toEqual([
      [30, 20],
      [31, 21],
      [32, 22],
    ])
    expect(map.jumpTo).not.toHaveBeenCalled()
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it('restores the snapshot before a pending fit whose tiles are not ready yet', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    map.ready = false
    act(() => {
      result.current.highlightMapSegment(0, 1)
      map.finishStyle()
    })
    expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
    expect(map.fitBounds).not.toHaveBeenCalled()
    act(() => {
      map.ready = true
      map.emit('render')
    })
    expect(map.camera).toEqual([
      [30, 20],
      [31, 21],
    ])
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
  })

  it.each(['no intent', 'invalid selection'] as const)(
    'retains the snapshot with %s and does not add a fit',
    intent => {
      const { map, result, rerender } = setupLifecycle()
      rerender({ styleKey: 'replacement' })
      act(() => {
        if (intent === 'invalid selection') result.current.highlightMapSegment(1, 2)
        map.emit('render')
        map.finishStyle()
      })
      expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
      expect(map.fitBounds).not.toHaveBeenCalled()
    },
  )

  it('does not strand explicit fits when a URL request fails or has no style changes', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'failed' })
    act(() => {
      map.emit('error')
      result.current.highlightMapSegment(0, 1)
    })
    expect(map.camera).toEqual([
      [30, 20],
      [31, 21],
    ])
    rerender({ styleKey: 'unchanged' }) // A no-op diff need not emit style.load.
    act(() => result.current.clearMapHighlight())
    expect(map.camera).toEqual([
      [30, 20],
      [31, 21],
      [32, 22],
    ])
    expect(map.fitBounds).toHaveBeenCalledTimes(2)
    expect(map.handlers.get('render')?.size ?? 0).toBe(0)
  })
  it('only applies the newest fit across superseded style requests', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'superseded' })
    map.ready = false
    act(() => result.current.highlightMapSegment(0, 1))
    rerender({ styleKey: 'replacement' })
    act(() => {
      result.current.highlightMapSegment(1, 3)
      map.ready = true
      map.emit('render')
      map.finishStyle()
    })
    expect(map.camera).toEqual([
      [31, 21],
      [32, 22],
    ])
    expect(map.fitBounds).toHaveBeenCalledTimes(1)
    expect(map.jumpTo).not.toHaveBeenCalled()
  })

  it('does not discard the snapshot for a queued fit superseded by an invalid selection', () => {
    const { map, result, rerender } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    map.ready = false
    act(() => {
      result.current.highlightMapSegment(0, 1)
      result.current.highlightMapSegment(1, 2)
      map.ready = true
      map.emit('render')
      map.finishStyle()
    })
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(map.jumpTo).toHaveBeenCalledExactlyOnceWith({ center: { lng: 10, lat: 20 }, zoom: 5 })
  })

  it('cancels the queued fit and restore when the lifecycle unmounts', () => {
    const { map, result, rerender, unmount } = setupLifecycle()
    rerender({ styleKey: 'replacement' })
    map.ready = false
    act(() => result.current.highlightMapSegment(0, 1))
    unmount()
    expect(map.remove).toHaveBeenCalledTimes(1)
    expect(map.handlers.get('render')?.size ?? 0).toBe(0)
    // Even callbacks captured before removal must not restore or fit later.
    act(() => {
      map.ready = true
      map.emit('render')
      map.finishStyle()
    })
    expect(map.fitBounds).not.toHaveBeenCalled()
    expect(map.jumpTo).not.toHaveBeenCalled()
  })
})
