import { expect, it } from 'vitest'
import type { ScreenPoint } from './drawnLine'
import { linePasses } from './linePasses'

const ends = (line: ScreenPoint[], centre: ScreenPoint, radius = 10) =>
  linePasses(line, centre, radius).map(({ first, last }) => [first.at, last.at].map(at => at.map(Math.round)))

it('finds the part of a straight line within the circle and its closest place', () => {
  const [pass, ...others] = linePasses(
    [
      [0, 0],
      [100, 0],
    ],
    [50, 6],
    10,
  )
  expect(others).toEqual([])
  expect(pass.closest).toEqual({ edge: 0, t: 0.5, at: [50, 0] })
  expect(pass.first.t).toBeCloseTo(0.42)
  expect(pass.last.t).toBeCloseTo(0.58)
})

it('counts a part with points inside of the circle once, and the sides of a hairpin bend on their own', () => {
  const bend: ScreenPoint[] = [
    [0, 0],
    [50, 0],
    [55, 5],
    [55, 50],
  ]
  expect(ends(bend, [50, 0])).toHaveLength(1)
  const hairpin: ScreenPoint[] = [
    [0, 0],
    [100, 0],
    [100, 8],
    [0, 8],
  ]
  expect(ends(hairpin, [50, 4])).toHaveLength(2)
  // At the turning point, the line does not leave the circle.
  expect(ends(hairpin, [98, 4])).toHaveLength(1)
})

it('finds nothing beside the line, and begins and ends with the line', () => {
  expect(
    linePasses(
      [
        [0, 0],
        [100, 0],
      ],
      [50, 11],
      10,
    ),
  ).toEqual([])
  expect(linePasses([[0, 0]], [0, 0], 10)).toEqual([])
  expect(
    ends(
      [
        [0, 0],
        [100, 0],
      ],
      [3, 0],
    ),
  ).toEqual([
    [
      [0, 0],
      [13, 0],
    ],
  ])
  expect(
    ends(
      [
        [0, 0],
        [0, 0],
        [100, 0],
      ],
      [98, 0],
    ),
  ).toEqual([
    [
      [88, 0],
      [100, 0],
    ],
  ])
})

it('takes the first of two places at the same distance', () => {
  const back = linePasses(
    [
      [0, 0],
      [20, 0],
      [0, 0],
    ],
    [15, 0],
    10,
  )
  expect(back).toHaveLength(1)
  expect(back[0].closest).toMatchObject({ edge: 0, t: 0.75 })
})
