import { act, fireEvent } from '@testing-library/react'
import { vi } from 'vitest'
import type { Map as MapLibreMap } from '@/lib/maplibre'

export function drawingFixture() {
  const listeners = new Map<string, Set<(e: object) => void>>()
  const container = document.createElement('div')
  const canvas = document.createElement('canvas')
  canvas.tabIndex = 0
  canvas.style.cursor = 'help'
  canvas.getBoundingClientRect = () => new DOMRect(30, 40, 800, 600)
  container.append(canvas)
  document.body.append(container)
  const camera = { lng: 179.9, lat: 10, zoom: 8, pitch: 0, bearing: 0, width: 800 }
  const fitBounds = vi.fn()
  let zoomEnabled = true
  const map = {
    doubleClickZoom: {
      isEnabled: () => zoomEnabled,
      disable: () => {
        zoomEnabled = false
      },
      enable: () => {
        zoomEnabled = true
      },
    },
    getCenter: () => camera,
    getZoom: () => camera.zoom,
    getPitch: () => camera.pitch,
    getRoll: () => 0,
    getBearing: () => camera.bearing,
    getVerticalFieldOfView: () => 36.87,
    getCanvas: () => canvas,
    getCanvasContainer: () => container,
    getContainer: () => ({ clientWidth: camera.width, clientHeight: 600 }),
    project: () => ({ x: camera.width / 2, y: 300 }),
    fitBounds,
    on(name: string, handler: (e: object) => void) {
      if (!listeners.has(name)) listeners.set(name, new Set())
      listeners.get(name)!.add(handler)
    },
    off(name: string, handler: (e: object) => void) {
      listeners.get(name)?.delete(handler)
    },
  } as unknown as MapLibreMap
  const emit = (name: string, x = 0, y = 0, originalEvent: object = {}) => {
    const e = {
      point: { x, y },
      originalEvent: { target: canvas, button: 0, ...originalEvent },
      preventDefault: vi.fn(),
    }
    act(() => listeners.get(name)?.forEach(fn => fn(e)))
    return e.preventDefault
  }
  const down = (x: number, y: number) => emit('mousedown', x, y)
  const move = (x: number, y: number) => fireEvent.mouseMove(window, { buttons: 1, clientX: x + 30, clientY: y + 40 })
  const up = (x: number, y: number) => fireEvent.mouseUp(window, { clientX: x + 30, clientY: y + 40 })
  const tap = (x: number, y: number) => {
    down(x, y)
    up(x, y)
  }
  const finger = (x: number, y: number, identifier = 1) => ({ identifier, clientX: x + 30, clientY: y + 40 })
  const touch = (...touches: object[]) => emit('touchstart', 0, 0, { touches })
  const lift = (f: object) => fireEvent.touchEnd(canvas, { touches: [], changedTouches: [f] })
  const key = (key: string, repeat = false) => fireEvent.keyDown(canvas, { key, repeat })
  return { map, camera, container, canvas, listeners, fitBounds, emit, down, move, up, tap, finger, touch, lift, key }
}
