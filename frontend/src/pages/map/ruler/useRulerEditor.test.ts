import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { updateMeasurementAccount } from '@/lib/measurementSession'
import { previewOf } from './editing'
import { distance } from './geometry'
import { formatArea, legRange, rangeBounds, rangePath, totals } from './readings'
import { readMeasurement } from './storage'
import { useRulerEditor } from './useRulerEditor'

const owner = 'example'
const a = { lat: 0, lng: 1 }
const b = { lat: 0, lng: 2 }
const c = { lat: 1, lng: 2 }
const d = { lat: 1, lng: 1 }
function editor() {
  updateMeasurementAccount(owner, false)
  const { result } = renderHook(() => useRulerEditor(owner, false))
  act(() => result.current.fromMenu(a, true))
  act(() => result.current.place(b))
  act(() => result.current.place(c))
  return result
}
afterEach(() => {
  cleanup()
  updateMeasurementAccount(null, true)
})

it('closes on an exact return, inserts on the closing leg and restores the original sequence', () => {
  const r = editor()
  act(() => r.current.place(a))
  act(() => r.current.ring())
  expect(r.current.value).toMatchObject({ points: [a, b, c], closed: true })
  act(() => r.current.correct({ kind: 'leg', index: 2 }))
  act(() => r.current.place(d))
  expect(r.current.value).toMatchObject({ points: [a, b, c, d], closed: true })
  expect(r.current.selection).toEqual({ kind: 'point', index: 3 })
  act(() => r.current.undo())
  act(() => r.current.undo())
  expect(r.current.value).toMatchObject({ points: [a, b, c, a], closed: false })
  act(() => r.current.redo())
  act(() => r.current.remove(0))
  expect(r.current.value).toMatchObject({ points: [b, c], closed: false })
})

it('keeps a ring and history intact on invalid extension and opens it in one step on success', () => {
  const r = editor()
  act(() => r.current.ring())
  act(() => r.current.close())
  act(() => r.current.fromMenu(c, false))
  act(() => r.current.targetChanged(null))
  expect(r.current.problem).toBe('duplicate')
  expect(r.current.value.closed).toBe(true)
  act(() => r.current.fromMenu(d, false))
  expect(r.current.value).toMatchObject({ points: [a, b, c, d], closed: false })
  act(() => r.current.undo())
  expect(r.current.value).toMatchObject({ points: [a, b, c], closed: true })
  act(() => r.current.undo())
  expect(r.current.value.closed).toBe(false)
})

it('preserves a rejected drag across preview cleanup until the next action', () => {
  const r = editor()
  act(() => r.current.dragStart(1))
  act(() => r.current.dragEnd(c))
  act(() => r.current.targetChanged(null))
  expect(r.current.problem).toBe('duplicate')
  expect(r.current.value.points).toEqual([a, b, c])
  act(() => r.current.undo())
  expect(r.current.problem).toBeNull()
  expect(r.current.value.points).toEqual([a, b])
})

it('cancels a move before undoing, then keeps elevation preferences local to each measurement', () => {
  const r = editor()
  act(() => r.current.dragStart(1))
  const preview = previewOf(r.current.value, r.current.placement!, d)
  expect(preview.reading?.total).toBeCloseTo(distance(a, d) + distance(d, c))
  act(() => r.current.undo())
  act(() => r.current.dragEnd(d))
  expect(r.current.value.points).toEqual([a, b, c])
  act(() => r.current.elevation(true))
  act(() => r.current.fromMenu(d, true))
  expect(r.current.value.elevation).toBe(false)
  act(() => r.current.elevation(true))
  act(() => r.current.elevation(false))
  act(() => r.current.undo())
  expect(r.current.value).toMatchObject({ points: [a, b, c], elevation: true })
  act(() => r.current.close())
  act(() => r.current.clear())
  expect(r.current.active).toBe(false)
  expect(readMeasurement(owner)).toBeNull()
  act(() => r.current.open())
  act(() => r.current.undo())
  expect(readMeasurement(owner)).toMatchObject({ points: [a, b, c], elevation: true })
  act(() => r.current.clear())
  expect(r.current.active).toBe(true)
  expect(r.current.value.elevation).toBe(false)
})

it('keeps bends in a selected range across the dateline and withholds totals for incomplete legs', () => {
  const start = { lat: 1, lng: 179 }
  const bend = { lat: 2, lng: -180 }
  const end = { lat: 1, lng: -179 }
  const path = [start, bend, end]
  const length = distance(start, bend) + distance(bend, end)
  const leg = { path, length, approaches: [] }
  const samples = [
    { point: start, distance: 0, height: null },
    { point: end, distance: length, height: null },
  ]
  const range = legRange([leg], samples, 0)
  expect(range).toEqual([0, 1])
  expect(rangePath([leg], samples, range)).toEqual(path)
  expect(rangeBounds(path, 180)).toEqual([179, 1, 181, 2])
  expect(totals([leg, { ...leg, pending: true }], true)).toMatchObject({ length: null, region: null, pending: true })
})

it('opens a ring reduced to two distinct locations by a move in the preview and in one edit', () => {
  const r = editor()
  act(() => r.current.place(b))
  act(() => r.current.ring())
  act(() => r.current.correct({ kind: 'point', index: 2 }))
  const preview = previewOf(r.current.value, r.current.placement!, a)
  expect(preview.reading?.closed).toBe(false)
  expect(preview.reading?.total).toBeCloseTo(3 * distance(a, b))
  act(() => r.current.place(a))
  expect(r.current.value).toMatchObject({ closed: false, points: [a, b, a, b] })
  act(() => r.current.undo())
  expect(r.current.value).toMatchObject({ closed: true, points: [a, b, c, b] })
})

it.each([
  [4046.8564224, 'ft²', 'ac'],
  [2589988.110336, 'ac', 'mi²'],
] as const)('uses the larger area unit at %s m²', (m2, smaller, larger) => {
  const opts = { locale: 'en', units: 'imperial' } as const
  expect(formatArea(m2 - 0.001, opts).endsWith(' ' + smaller)).toBe(true)
  expect(formatArea(m2, opts)).toBe('1 ' + larger)
  expect(formatArea(m2 + 0.001, opts).endsWith(' ' + larger)).toBe(true)
})
