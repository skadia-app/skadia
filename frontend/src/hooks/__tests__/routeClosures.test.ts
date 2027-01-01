import { validateStyleMin, type StyleSpecification } from '@maplibre/maplibre-gl-style-spec'
import { expect, it } from 'vitest'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { closureMarkLayers, ROUTE_CLOSURE_LAYERS, ROUTE_CLOSURES } from '@/lib/routeClosures'
import { makeRouteClosure, makeRouteClosures } from '@/test-utils/closureFixtures'
import { closureMarks, closuresOnRoute } from '../routePlanner/routeClosures'

const NOW = Date.parse('2030-01-10T12:00:00Z') / 1000
const coords = [
  [11, 47],
  [11, 47.01],
  [11, 47.02],
]
const [, half, whole] = cumulativeDistancesM(coords)

it('measures the stretches like the elevation chart', () => {
  // The second half of the way is longer on the chart.
  const parts = [
    { coords, distancesM: [0, 1000, 3000] },
    { coords, distancesM: [3000, 4000, 6000] },
  ]
  const stretch = { path: [[11, 47] as [number, number]] }
  const closure = makeRouteClosure({
    stretches: [
      { ...stretch, line: 0, from_m: half / 2, to_m: (half + whole) / 2 },
      { ...stretch, line: 1, from_m: half, to_m: whole + 5 },
    ],
  })
  const [found] = closuresOnRoute(makeRouteClosures([closure]), parts, NOW)
  expect(found.stretches.map(({ fromM, toM }) => [Math.round(fromM), Math.round(toM)])).toEqual([
    [500, 2000],
    [4000, 6000],
  ])
})

it('keeps the distance at repeated coordinates and clamps the ends of the route', () => {
  const parts = [{ coords: [coords[0], coords[1], coords[1], coords[2]], distancesM: [0, 1000, 1500, 3000] }]
  const stretch = { line: 0, path: [[11, 47] as [number, number]] }
  const closure = makeRouteClosure({
    stretches: [
      { ...stretch, from_m: 0, to_m: half },
      { ...stretch, from_m: (half + whole) / 2, to_m: whole + 5 },
    ],
  })
  const [found] = closuresOnRoute(makeRouteClosures([closure]), parts, NOW)
  expect(found.stretches.map(({ fromM, toM }) => [Math.round(fromM), Math.round(toM)])).toEqual([
    [0, 1000],
    [2250, 3000],
  ])
})

it('keeps the closures that apply now or soon', () => {
  const closures = [
    makeRouteClosure({ id: 1 }),
    makeRouteClosure({ id: 2, from: '2030-01-20T00:00:00Z' }),
    makeRouteClosure({ id: 3, from: '2030-01-30T00:00:00Z' }),
    makeRouteClosure({ id: 4, until: '2030-01-10T00:00:00Z' }),
    makeRouteClosure({ id: 5, until: '2030-01-10T00:00:00Z', end_provisional: true }),
  ]
  const parts = [{ coords, distancesM: [0, 1, 2] }]
  const idsAt = (now: number) =>
    closuresOnRoute(makeRouteClosures(closures), parts, now).map(({ closure, soon }) => [closure.id, soon])
  expect(idsAt(NOW)).toEqual([
    [1, false],
    [2, true],
    [5, false],
  ])
  expect(idsAt(NOW + 10 * 86400)).toContainEqual([3, true])
})

it('marks lines and places in a way the map accepts', () => {
  const closure = makeRouteClosure()
  const marks = closureMarks([
    { closure, soon: false, stretches: [{ fromM: 0, toM: 2, path: coords }] },
    { closure, soon: true, stretches: [{ fromM: 0, toM: 0, path: [[11, 47]] }] },
  ])
  const shapes = marks.features.map(({ geometry, properties }) => [geometry.type, properties?.soon])
  expect(shapes).toEqual([
    ['LineString', false],
    ['Point', false],
    ['Point', true],
  ])
  expect((marks.features[1].geometry as GeoJSON.Point).coordinates[1]).toBeCloseTo(47.01, 6)
  expect((marks.features[2].geometry as GeoJSON.Point).coordinates).toEqual([11, 47])
  const layers = closureMarkLayers()
  expect(layers.map(({ id }) => id)).toEqual([...ROUTE_CLOSURE_LAYERS])
  const style = { version: 8, sources: { [ROUTE_CLOSURES]: { type: 'geojson', data: marks } }, layers }
  expect(validateStyleMin(style as StyleSpecification)).toEqual([])
})
