import { expect, it } from 'vitest'
import { createHistory, commit, undo, redo } from '@/lib/editHistory'
import { checkDraft, joinPiece, startPiece } from './courseDraft'
import { smoothDrawnLine } from './drawnLine'
import { courseSlice, measureCourse, type CoursePoint } from './measuredCourse'

const points: CoursePoint[] = [
  [179.994, 10],
  [179.999876543, 10],
  [-179.999, 10.001],
  [-179.998, 10],
  [-179.997, 10],
]
const line = measureCourse(points)
const d = line.distancesM

it.each([
  [0, 3],
  [1, 3],
  [1, 4],
])('redraws between vertices %i and %i without smoothing across either cut', (a, b) => {
  const piece = startPiece(line, [d[a], d[b]], 'redraw')
  const curve = smoothDrawnLine([{ id: 1, corner: false, lng: 180.001, lat: 10.0002 }], piece.fixed)
  const result = joinPiece(line, piece, curve.coords)
  expect(result.slice(0, a + 1)).toEqual(points.slice(0, a + 1))
  expect(result.slice(a + curve.coords.length - 1)).toEqual(points.slice(b))
  expect(result.every(([x]) => Math.abs(x) <= 180)).toBe(true)
  expect(result.slice(a, a + curve.coords.length)).toEqual(curve.coords)
})

it('introduces only real cuts for a straight redraw between vertices', () => {
  const piece = startPiece(line, [(d[0] + d[1]) / 2, (d[2] + d[3]) / 2], 'redraw')
  expect(joinPiece(line, piece, smoothDrawnLine([], piece.fixed).coords)).toEqual([
    points[0],
    piece.fixed.from,
    piece.fixed.to,
    ...points.slice(3),
  ])
  const noChange = startPiece(line, [1, 5], 'redraw')
  expect(joinPiece(line, noChange, smoothDrawnLine([], noChange.fixed).coords)).toBe(points)
})

it('prepends in riding order and appends without a duplicate or a direction guess', () => {
  const start = startPiece(line, [0, 1], 'start')
  const end = startPiece(line, [0, 1], 'end')
  const outward: CoursePoint[] = [
    [179.993, 10],
    [179.992, 10],
  ]
  expect(joinPiece(line, start, [start.fixed.from, ...outward])).toEqual([outward[1], outward[0], ...points])
  const back = joinPiece(line, end, [end.fixed.from, ...outward])
  expect(back).toEqual([...points, ...outward])
  expect(checkDraft(back, points).reason).toBeUndefined()
})

it('undoes and redoes three whole edits in order', () => {
  let h = createHistory<CoursePoint[], string>(() => points, 100)
  const piece = startPiece(line, [0, d[2]], 'redraw')
  const straight = joinPiece(line, piece, smoothDrawnLine([], piece.fixed).coords)
  const cut = courseSlice(measureCourse(straight), [10, 100])
  const longer = joinPiece(measureCourse(cut), startPiece(measureCourse(cut), [0, 90], 'end'), [cut[1], [179.996, 10]])
  const steps = [straight, cut, longer]
  for (const coords of steps) h = commit(h, coords, 'edit')
  for (const coords of [cut, straight, points]) {
    h = undo(h)
    expect(h.present.value).toEqual(coords)
  }
  for (const coords of steps) {
    h = redo(h)
    expect(h.present.value).toEqual(coords)
  }
})

it('checks equality before limits and rejects only an exact reversal for direction', () => {
  const short: CoursePoint[] = [
    [0, 0],
    [0.0001, 0],
  ]
  expect(checkDraft([...short], short)).toEqual({ changed: false })
  expect(checkDraft(short, points).reason).toBe('too_short')
  expect(
    checkDraft(
      [
        [0, 0],
        [0, 0],
      ],
      points,
    ).reason,
  ).toBe('too_few_points')
  expect(
    checkDraft(
      [
        [0, 0],
        [181, 0],
      ],
      points,
    ).reason,
  ).toBe('coordinates')
  expect(checkDraft(Array(100001).fill([0, 0]), points).reason).toBe('too_many_points')
  expect(checkDraft([...points].reverse(), points).reason).toBe('reversed')
  const [a, b, c] = points
  expect(checkDraft([c, a, b, c], [a, b, c, a]).reason).toBeUndefined()
})
