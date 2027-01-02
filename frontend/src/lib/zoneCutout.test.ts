import { describe, expect, it, vi } from 'vitest'
import type { CustomLayerInterface, Map as MaplibreMap } from '@/lib/maplibre'
import { clipPositions, createZoneCutout, cutoutTriangles } from './zoneCutout'

type Point = [number, number]

function coveredArea(corners: number[]) {
  let sum = 0
  for (let i = 0; i < corners.length; i += 6) {
    const [ax, ay, bx, by, cx, cy] = corners.slice(i, i + 6) as [number, number, number, number, number, number]
    sum += Math.abs((bx - ax) * (cy - ay) - (cx - ax) * (by - ay)) / 2
  }
  return sum * 360 * 360
}

const square: Point[] = [
  [20, 0],
  [21, 0],
  [21, 1],
  [20, 1],
]

describe('cutoutTriangles', () => {
  it('fills an open and a closed ring once', () => {
    expect(coveredArea(cutoutTriangles([square]))).toBeCloseTo(1, 3)
    expect(coveredArea(cutoutTriangles([[...square, square[0]!]]))).toBeCloseTo(1, 3)
  })

  it('leaves the notch of an L shape open', () => {
    const shape: Point[] = [
      [0, 0],
      [2, 0],
      [2, 1],
      [1, 1],
      [1, 2],
      [0, 2],
    ]
    expect(coveredArea(cutoutTriangles([shape]))).toBeCloseTo(3, 2)
  })

  it('puts several zones into one list, and nothing for none', () => {
    expect(cutoutTriangles([square, square])).toHaveLength(24)
    expect(cutoutTriangles([])).toEqual([])
  })
})

describe('clipPositions', () => {
  it('projects with full precision and leaves out the depth', () => {
    // Close up, neighbouring corners differ only in digits a single-precision matrix would lose.
    const scale = 2 ** 28
    const x = 0.5123456789
    const matrix = [scale, 0, 0, 0, 0, scale, 0, 0, 0, 0, 9, 0, -scale * x, -scale * x, 7, 1]
    const [px, py, pz, pw] = clipPositions([x + 1 / scale, x + 2 / scale], matrix)
    expect(px).toBeCloseTo(1, 5)
    expect(py).toBeCloseTo(2, 5)
    expect([pz, pw]).toEqual([0, 1])
  })

  it('keeps the sign for corners behind a tilted camera, so the graphics card can clip them', () => {
    const matrix = [1, 0, 0, 0, 0, 1, 0, -2, 0, 0, 1, 0, 0, 0, 0, 1]
    expect(clipPositions([0, 1], matrix)[3]).toBe(-1)
  })
})

describe('createZoneCutout', () => {
  it('frees what the graphics card holds when a replaced style adds the layers again', () => {
    const calls: Record<string, ReturnType<typeof vi.fn>> = {}
    const gl = new Proxy({}, { get: (_, name: string) => (calls[name] ??= vi.fn(() => ({}))) })
    const layers: CustomLayerInterface[] = []
    const map = { getLayer: () => undefined, addLayer: (layer: CustomLayerInterface) => layers.push(layer) }
    createZoneCutout().addTo(map as unknown as MaplibreMap, { lines: 'lines', above: 'above' })
    const addAll = () => {
      for (const layer of layers) layer.onAdd?.(map as unknown as MaplibreMap, gl as WebGL2RenderingContext)
    }
    addAll()
    expect(calls.deleteTexture).toBeUndefined()
    addAll()
    for (const name of ['deleteTexture', 'deleteProgram', 'deleteVertexArray', 'deleteBuffer']) {
      expect(calls[name]).toHaveBeenCalledOnce()
    }
  })
})
