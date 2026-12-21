import fs from 'node:fs'
import { expect, it } from 'vitest'
import { segmentDistanceSquared as distance } from '../src/lib/segmentDistanceSquared'
import { replaceDistance } from './mapDistance'

it('covers coincident endpoints and nearest points outside the segment', () => {
  const a = Object.freeze({ x: 1, y: 2 }),
    b = Object.freeze({ x: 4, y: 6 })
  expect(distance(a, b, b)).toBe(25)
  expect(distance(b, a, b)).toBe(0)
  expect(distance({ x: -2, y: -2 }, a, b)).toBe(25)
  expect(distance({ x: 7, y: 10 }, a, b)).toBe(25)
  expect(distance({ x: 2.5, y: 4 }, a, b)).toBe(0)
})
it('agrees with known normal offsets across orientations and endpoint order', () => {
  for (let angle = 0; angle < 360; angle++) {
    const x = Math.cos((angle * Math.PI) / 180),
      y = Math.sin((angle * Math.PI) / 180)
    const a = { x: -12.25, y: 17.5 },
      b = { x: a.x + 32 * x, y: a.y + 32 * y }
    for (const along of [-4, 0, 3.5, 31, 32, 49]) {
      const point = { x: a.x + along * x - 7 * y, y: a.y + along * y + 7 * x }
      const expected = 49 + Math.max(0, -along, along - 32) ** 2
      expect(distance(point, a, b)).toBeCloseTo(expected, 9)
      expect(distance(point, b, a)).toBeCloseTo(expected, 9)
    }
  }
})
for (const name of ['maplibre-gl.mjs', 'maplibre-gl-worker.mjs'] as const) {
  it('replaces only the reviewed distance declaration in ' + name, () => {
    const source = fs.readFileSync('node_modules/maplibre-gl/dist/' + name, 'utf8')
    const call = /\.distSqr\(\w\.sub\(\w\)\._mult\(\w\)\._add\(\w\)\)/
    expect(source).toMatch(call)
    const result = replaceDistance(name, source)
    expect(result).not.toMatch(call)
    expect(result).toContain('import {segmentDistanceSquared as ')
    expect(() => replaceDistance(name, source + ' ')).toThrow(/changed/)
  })
}
