import { expect, it } from 'vitest'
import {
  tappedMetres,
  type CoursePoint,
  courseSlice,
  followMark,
  measureCourse,
  moveMark,
  pointAtMetres,
  projectOnEdge,
} from './measuredCourse'

it('cuts only the boundaries and preserves unrounded vertices, including stops', () => {
  const line = measureCourse([
    [0, 0],
    [0.00123456789, 0],
    [0.00123456789, 0],
    [0.003, 0],
    [0.004, 0],
  ])
  const [a, b, c, d, e] = line.distancesM
  expect(courseSlice(line, [a, e])).toEqual(line.coords)
  expect(courseSlice(line, [b, d])).toEqual(line.coords.slice(1, 4))
  const cut = courseSlice(line, [b / 2, (d + e) / 2])
  expect(cut.slice(1, -1)).toEqual(line.coords.slice(1, 4))
  expect(cut[0][0]).toBeCloseTo(0.00123456789 / 2, 12)
  expect(cut.at(-1)![0]).toBeCloseTo(0.0035, 12)
  expect(moveMark([a, b], 'start', e, e)).toEqual([b, c])
  expect(moveMark([d, e], 'end', -1, e)).toEqual([d, d])
})

it('projects in metres and cuts across the date line on the original world', () => {
  const line = measureCourse([
    [179.999, 0],
    [-179.999, 0],
  ])
  expect(line.lengthM).toBeCloseTo(222.39, 1)
  expect(line.mapCoords[1][0]).toBeCloseTo(180.001)
  expect(pointAtMetres(line, line.lengthM * 0.75)[0]).toBeCloseTo(-179.9995)
  expect(followMark(line, 0, [-179.9995, 0])).toBeCloseTo(line.lengthM * 0.75)
  expect(projectOnEdge([0, 60], [0.001, 60.001], [0.001, 60]).t).toBeCloseTo(0.2)
})

it('stays on this pass even when a return, crossing or loop is closer', () => {
  const out = measureCourse([
    [0, 0],
    [0.002, 0],
    [0.002, 0.00001],
    [0, 0.00001],
  ])
  const target: [number, number] = [0.00055, 0.00001]
  expect(followMark(out, 55, target)).toBeCloseTo(61.16, 1)
  expect(followMark(out, out.lengthM - 55, target)).toBeCloseTo(out.lengthM - 61.16, 1)
  const crossing = measureCourse([
    [-0.001, 0],
    [0.001, 0],
    [0, 0.001],
    [0, -0.001],
  ])
  expect(followMark(crossing, 105, [0, 0.00001])).toBeCloseTo(111.195, 2)
  const loop = measureCourse([
    [0, 0],
    [0.001, 0],
    [0, 0.001],
    [0, 0],
  ])
  expect(followMark(loop, loop.lengthM - 10, [0.00001, 0])).toBeCloseTo(loop.lengthM)
  expect(followMark(loop, 10, [0, 0.00001])).toBeCloseTo(0)
})

it('follows coarse pointer jumps around successive hairpins without going backwards', () => {
  const scale = 1 / 111195
  const line = measureCourse(
    [
      [0, 0],
      [200, 0],
      [200, 20],
      [0, 20],
      [0, 40],
      [200, 40],
      [200, 60],
      [0, 60],
    ].map(([x, y]) => [x * scale, y * scale]),
  )
  let mark = 0
  for (const m of [80, 150, 270, 350, 380, 480, 570, 600, 700, 780, line.lengthM]) {
    const next = followMark(line, mark, pointAtMetres(line, m))
    expect(next).toBeGreaterThan(mark)
    mark = next
  }
  expect(mark).toBe(line.lengthM)
})

it('returns exact vertex distances at either end of a projected edge', () => {
  // Decimal measurements where a + (b - a) rounds down.
  const line = {
    ...measureCourse([
      [0, 0],
      [0.000002, 0],
      [0.000008, 0],
    ]),
    distancesM: [0, 0.2, 0.9],
    lengthM: 0.9,
  }
  for (const [index, from] of [
    [2, 0.5],
    [1, 0],
    [0, 0.2],
  ]) {
    expect(followMark(line, from, line.coords[index])).toBe(line.distancesM[index])
  }
})

it('picks the nearest pass under a tap and ignores misses even on a winding course', () => {
  const project = ([x, y]: CoursePoint): CoursePoint => [x * 10000, y * 10000]
  const hairpin = measureCourse([
    [0, 0],
    [0.02, 0],
    [0.02, 0.002],
    [0, 0.002],
  ])
  expect(tappedMetres(hairpin, 0, project, [0, 20], 12)).toBe(hairpin.lengthM)
  expect(tappedMetres(hairpin, 0, project, [0, 33], 12)).toBeNull()
  const back = measureCourse([
    [0, 0],
    [0.02, 0],
    [0, 0],
  ])
  expect(tappedMetres(back, back.lengthM, project, [100, 0], 12)).toBeCloseTo(back.lengthM * 0.75)
  const crossing = measureCourse([
    [-0.01, 0],
    [0.01, 0],
    [0, 0.01],
    [0, -0.01],
  ])
  expect(tappedMetres(crossing, 0, project, [0, 1], 12)).toBeCloseTo(crossing.distancesM[1] / 2)
  expect(tappedMetres(crossing, crossing.lengthM, project, [0, 0], 12)).toBeCloseTo(
    (crossing.distancesM[2] + crossing.lengthM) / 2,
  )
})
